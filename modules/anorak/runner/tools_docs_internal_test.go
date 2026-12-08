// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDocsTools: only a lease that says the server reads the Drive gets them; they pass the model's input on, head what
// they answer as reference, say why a read has no text, and turn failures into sentences without the server's details.
func TestDocsTools(t *testing.T) {
	assert.Nil(t, docsTools(&agent.Lease{}, driveCalls{}))
	var got []any
	var fail error
	read := &agent.DriveText{Path: "a.png", Text: "no_text", Parts: []agent.DriveTextPart{}}
	tools := docsTools(&agent.Lease{DocsTools: true}, driveCalls{
		list: func(_ context.Context, _ bool, _, _ int64, folder, after string) (*agent.DriveList, error) {
			got = []any{folder, after}
			return &agent.DriveList{Folder: folder}, fail
		},
		read: func(_ context.Context, _ bool, task, _, _ int64, path, pages, next string) (*agent.DriveText, error) {
			got = []any{task, path, pages, next}
			return read, fail
		},
		search: func(_ context.Context, _ bool, _ int64, _, query string, after int) (*agent.DriveSearch, error) {
			got = []any{query, after}
			return &agent.DriveSearch{Next: after + 20}, fail
		},
	})
	require.Len(t, tools, 3)
	call := func(i int, input string) (string, error) { return tools[i].Call(t.Context(), json.Value(input)) }

	out, err := call(0, `{"folder":"specs","after":"fa.md"}`)
	require.NoError(t, err)
	assert.Equal(t, []any{"specs", "fa.md"}, got)
	assert.Equal(t, driveReference+`{"folder":"specs","folders":null,"files":null}`, out)
	out, err = call(1, `{"path":"a.png","pages":"2-3","next":"1.2.3"}`)
	require.NoError(t, err)
	assert.Equal(t, []any{int64(0), "a.png", "2-3", "1.2.3"}, got)
	assert.NotContains(t, string(tools[1].InputSchema), `"task"`, "no task before the server answers artifacts")
	assert.True(t, strings.HasPrefix(out, driveReference+driveNotes["no_text"]+"{"))
	read.Changed, read.Text = true, "text"
	out, err = call(1, `{"path":"a.png"}`)
	require.NoError(t, err)
	assert.Contains(t, out, "changed since your last read")
	out, err = call(2, `{"query":"rollback","after":20}`)
	require.NoError(t, err)
	assert.Equal(t, []any{"rollback", 20}, got)
	assert.Contains(t, out, `"next":40`)

	for _, bad := range []struct {
		i     int
		input string
	}{{0, `[]`}, {1, `{}`}, {1, `{"path":"a","task":3}`}, {2, `{"query":""}`}, {2, `{"query":"x","after":-1}`}} {
		_, err := call(bad.i, bad.input)
		assert.Error(t, err, bad.input)
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}, "can't read the repository's Drive"},
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "not_found", Message: "no such file in the repository's Drive"}}, "no such file"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced", Message: "x"}}, "lease has ended"},
		{&APIError{Status: http.StatusServiceUnavailable, ProtocolError: agent.ProtocolError{Code: "search_not_ready", Message: "Drive search is getting ready"}}, "getting ready"},
		{&APIError{Status: http.StatusBadGateway, ProtocolError: agent.ProtocolError{Code: agent.DriveSourceUnavailable, Message: "Wiki didn't answer: no answer within 15s"}}, "Wiki didn't answer"},
		{&APIError{Status: http.StatusInternalServerError, ProtocolError: agent.ProtocolError{Code: "internal", Message: "at 10.0.0.1"}}, "can't be reached now"},
		{errors.New("dial tcp 10.0.0.1:3000"), "can't be reached now"},
	} {
		fail = c.err
		for i := range tools {
			_, err := call(i, map[int]string{0: `{}`, 1: `{"path":"a"}`, 2: `{"query":"a"}`}[i])
			require.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			assert.NotContains(t, err.Error(), "10.0.0.1")
		}
	}
}

// TestDocsToolsMine: scope comes only with a lease that says the server answers a person's own Drive, passes mine on,
// heads the answer so the server hides it, and never goes with task; an older server's lease offers no scope at all.
func TestDocsToolsMine(t *testing.T) {
	var got []any
	calls := driveCalls{
		list: func(_ context.Context, mine bool, _, _ int64, folder, _ string) (*agent.DriveList, error) {
			got = []any{mine, folder}
			return &agent.DriveList{Folder: folder}, nil
		},
		read: func(_ context.Context, mine bool, task, _, _ int64, path, _, _ string) (*agent.DriveText, error) {
			got = []any{mine, task, path}
			return &agent.DriveText{Path: path, Text: "none", Parts: []agent.DriveTextPart{}}, nil
		},
		search: func(_ context.Context, mine bool, _ int64, _, query string, _ int) (*agent.DriveSearch, error) {
			got = []any{mine, query}
			return &agent.DriveSearch{}, nil
		},
		fetch: func(context.Context, int64, string) (string, *agent.DriveFileMeta, error) {
			return "", nil, errors.New("unused")
		},
	}
	for _, tool := range docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true}, calls) {
		assert.NotContains(t, string(tool.InputSchema), `"scope"`, tool.Name)
		if tool.Name != "docs_fetch" {
			_, err := tool.Call(t.Context(), json.Value(`{"scope":"mine","folder":"a","path":"a","query":"a"}`))
			assert.Error(t, err, "%s: mine without the lease's DocsMine", tool.Name)
		}
	}
	tools := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true, DocsMine: true}, calls)
	require.Len(t, tools, 4)
	for _, i := range []int{0, 1, 2} {
		assert.Contains(t, string(tools[i].InputSchema), `"scope"`)
	}
	assert.NotContains(t, string(tools[3].InputSchema), `"scope"`, "a person's own files are never fetched")
	out, err := tools[0].Call(t.Context(), json.Value(`{"scope":"mine","folder":"notes"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{true, "notes"}, got)
	assert.True(t, strings.HasPrefix(out, agent.DriveMineReference))
	out, err = tools[1].Call(t.Context(), json.Value(`{"scope":"mine","path":"scan.pdf"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{true, int64(0), "scan.pdf"}, got)
	assert.NotContains(t, out, "docs_fetch", "no fetch offer for a person's own file")
	_, err = tools[1].Call(t.Context(), json.Value(`{"scope":"mine","task":3,"path":"a"}`))
	assert.Error(t, err)
	out, err = tools[2].Call(t.Context(), json.Value(`{"scope":"repo","query":"x"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, "x"}, got)
	assert.True(t, strings.HasPrefix(out, driveReference))
	_, err = tools[2].Call(t.Context(), json.Value(`{"scope":"theirs","query":"x"}`))
	assert.Error(t, err)
}

// TestDocsToolsSources: source comes only with a lease whose server answers outside sources and that has some to read;
// the descriptions name the repo's linked sources, never a person's own; source is passed on, never with task, and a
// source page's read offers no fetch.
func TestDocsToolsSources(t *testing.T) {
	var got []any
	calls := driveCalls{
		list: func(_ context.Context, mine bool, _, source int64, folder, _ string) (*agent.DriveList, error) {
			got = []any{mine, source, folder}
			return &agent.DriveList{Source: source}, nil
		},
		read: func(_ context.Context, mine bool, task, source, _ int64, path, _, _ string) (*agent.DriveText, error) {
			got = []any{mine, task, source, path}
			return &agent.DriveText{Path: path, Source: source, Text: "none", Parts: []agent.DriveTextPart{}}, nil
		},
		search: func(_ context.Context, mine bool, source int64, _, query string, _ int) (*agent.DriveSearch, error) {
			got = []any{mine, source, query}
			return &agent.DriveSearch{}, nil
		},
		fetch: func(context.Context, int64, string) (string, *agent.DriveFileMeta, error) {
			return "", nil, errors.New("unused")
		},
	}
	linked := []agent.DriveSourceRef{{ID: 3, Name: "Kube docs", Kind: "website"}}
	for _, lease := range []*agent.Lease{
		{DocsTools: true, DocsArtifacts: true, DocsSourceList: linked}, // an older server's lease never says DocsSources
		{DocsTools: true, DocsArtifacts: true, DocsSources: true},      // nothing to read
	} {
		assert.False(t, driveSourcesOffered(lease))
		for _, tool := range docsTools(lease, calls)[:3] {
			assert.NotContains(t, string(tool.InputSchema), `"source"`, tool.Name)
			assert.NotContains(t, tool.Description, "Kube docs", tool.Name)
			_, err := tool.Call(t.Context(), json.Value(`{"source":3,"path":"/a","query":"a"}`))
			assert.Error(t, err, tool.Name)
		}
	}

	lease := &agent.Lease{DocsTools: true, DocsArtifacts: true, DocsSources: true, DocsSourceList: linked}
	tools := docsTools(lease, calls)
	require.Len(t, tools, 4)
	for _, tool := range tools[:3] {
		assert.Contains(t, string(tool.InputSchema), `"source"`, tool.Name)
		assert.Contains(t, tool.Description, `3 "Kube docs" (website)`, tool.Name)
		assert.NotContains(t, tool.Description, "scope mine", tool.Name)
		assert.NotContains(t, tool.Description, "kind kiwix", tool.Name)
	}
	library := &agent.Lease{DocsTools: true, DocsSources: true, DocsSourceList: append(linked, agent.DriveSourceRef{ID: 4, Name: "TJ wiki", Kind: "kiwix"})}
	for _, tool := range docsTools(library, calls)[:3] {
		assert.Contains(t, tool.Description, `4 "TJ wiki" (kiwix)`, tool.Name)
		assert.Contains(t, tool.Description, "A source of kind kiwix is a library searched live", tool.Name)
		assert.NotContains(t, tool.Description, "kind git", tool.Name)
	}
	repo := &agent.Lease{DocsTools: true, DocsSources: true, DocsSourceList: append(linked, agent.DriveSourceRef{ID: 5, Name: "ansible docs", Kind: "git"})}
	for _, tool := range docsTools(repo, calls)[:3] {
		assert.Contains(t, tool.Description, `5 "ansible docs" (git)`, tool.Name)
		assert.Contains(t, tool.Description, "A source of kind git is a repository's text files", tool.Name)
	}
	assert.NotContains(t, string(tools[3].InputSchema), `"source"`, "a source page is never fetched")

	out, err := tools[2].Call(t.Context(), json.Value(`{"source":3,"query":"ingress"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, int64(3), "ingress"}, got)
	assert.True(t, strings.HasPrefix(out, driveReference))
	out, err = tools[1].Call(t.Context(), json.Value(`{"source":3,"path":"/docs/a.html"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, int64(0), int64(3), "/docs/a.html"}, got)
	assert.NotContains(t, out, "docs_fetch")
	_, err = tools[0].Call(t.Context(), json.Value(`{"source":3}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, int64(3), ""}, got)
	for i, bad := range []string{`{"source":3,"folder":"a"}`, `{"source":3,"task":2,"path":"a"}`, `{"source":-1,"query":"a"}`} {
		_, err := tools[i].Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}

	mine := &agent.Lease{DocsTools: true, DocsSources: true, DocsMine: true}
	assert.True(t, driveSourcesOffered(mine), "the person's own sources, found with docs_list scope mine")
	tools = docsTools(mine, calls)
	assert.Contains(t, tools[0].Description, "scope mine")
	_, err = tools[1].Call(t.Context(), json.Value(`{"scope":"mine","source":9,"path":"/p"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{true, int64(0), int64(9), "/p"}, got)
}

// TestDocsToolsArtifacts: a lease that says the server answers tasks' artifacts gets task on docs_read and docs_fetch,
// passed on as given, and searches say artifacts come with their task.
func TestDocsToolsArtifacts(t *testing.T) {
	var got []any
	tools := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true}, driveCalls{
		read: func(_ context.Context, _ bool, task, _, _ int64, path, _, _ string) (*agent.DriveText, error) {
			got = []any{task, path}
			return &agent.DriveText{Path: path, Task: task, Text: "text", Parts: []agent.DriveTextPart{}}, nil
		},
		fetch: func(_ context.Context, task int64, path string) (string, *agent.DriveFileMeta, error) {
			got = []any{task, path}
			return "/d/" + driveLocalPath(task, path), &agent.DriveFileMeta{Path: driveLocalPath(task, path), MediaType: "text/html", Revision: 3, Size: 5}, nil
		},
	})
	require.Len(t, tools, 4)
	assert.Contains(t, tools[2].Description, "task_title")
	for _, i := range []int{1, 3} {
		assert.Contains(t, string(tools[i].InputSchema), `"task"`)
	}
	out, err := tools[1].Call(t.Context(), json.Value(`{"task":12,"path":"report.md"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{int64(12), "report.md"}, got)
	assert.Contains(t, out, `"task":12`)
	out, err = tools[3].Call(t.Context(), json.Value(`{"task":12,"path":"page.html"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{int64(12), "page.html"}, got)
	assert.Contains(t, out, "Fetched artifacts/12/page.html")
	_, err = tools[1].Call(t.Context(), json.Value(`{"task":-1,"path":"a"}`))
	assert.Error(t, err)
}

// TestDocsToolsHistory: under docs_history, docs_search takes in and docs_read reads a task's conversation (a task
// without a path) or an issue; without the flag neither is offered.
func TestDocsToolsHistory(t *testing.T) {
	var got []any
	calls := driveCalls{
		read: func(_ context.Context, mine bool, task, source, issue int64, path, pages, _ string) (*agent.DriveText, error) {
			got = []any{mine, task, source, issue, path, pages}
			return &agent.DriveText{Kind: agent.HitTask, Task: task, Issue: issue, Path: path, Text: "text", Parts: []agent.DriveTextPart{}}, nil
		},
		search: func(_ context.Context, _ bool, source int64, in, query string, _ int) (*agent.DriveSearch, error) {
			got = []any{source, in, query}
			return &agent.DriveSearch{Files: []agent.DriveSearchFile{{Kind: agent.HitIssue, Issue: 7, Title: "Walrus"}}}, nil
		},
	}
	old := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true}, calls)
	assert.NotContains(t, string(old[2].InputSchema), `"in"`)
	assert.NotContains(t, string(old[1].InputSchema), `"issue"`)
	_, err := old[2].Call(t.Context(), json.Value(`{"query":"x","in":"tasks"}`))
	assert.Error(t, err, "no in without the flag")
	_, err = old[1].Call(t.Context(), json.Value(`{"task":3}`))
	assert.Error(t, err, "a task's conversation needs the flag")

	tools := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true, DocsHistory: true, DocsMine: true}, calls)
	assert.Contains(t, string(tools[2].InputSchema), `"in"`)
	assert.Contains(t, tools[2].Description, "kind task")
	assert.NotContains(t, string(tools[1].InputSchema), `"required"`, "path is not required: a task or an issue reads past work")
	out, err := tools[2].Call(t.Context(), json.Value(`{"query":"walrus","in":"issues"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{int64(0), "issues", "walrus"}, got)
	assert.Contains(t, out, `"kind":"issue"`)
	for _, bad := range []string{`{"query":"x","in":"wiki"}`, `{"query":"x","in":"tasks","source":2}`} {
		_, err = tools[2].Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
	_, err = tools[1].Call(t.Context(), json.Value(`{"task":3,"pages":"2"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, int64(3), int64(0), int64(0), "", "2"}, got)
	_, err = tools[1].Call(t.Context(), json.Value(`{"issue":7}`))
	require.NoError(t, err)
	assert.Equal(t, []any{false, int64(0), int64(0), int64(7), "", ""}, got)
	for _, bad := range []string{`{}`, `{"issue":7,"task":3}`, `{"issue":7,"path":"a.md"}`, `{"issue":7,"scope":"mine"}`, `{"issue":7,"source":2}`} {
		_, err = tools[1].Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
}

// TestDocsFetchTool: docs_fetch comes only with a fetch call, answers where the file is, counts an attempt's fetches but
// not failed ones, says to fetch when a read has no text, and never passes a host's paths or output on in an error.
// TestDocsToolsHistoryRepos: under docs_history_repos, docs_search and docs_read take scope repos and repo, a repo
// alone meaning scope repos, and answer under the head the journal hides; without the flag neither is offered.
func TestDocsToolsHistoryRepos(t *testing.T) {
	var got []any
	calls := driveCalls{
		read: func(context.Context, bool, int64, int64, int64, string, string, string) (*agent.DriveText, error) {
			return nil, errors.New("not this repo")
		},
		search: func(context.Context, bool, int64, string, string, int) (*agent.DriveSearch, error) {
			return nil, errors.New("not this repo")
		},
		searchRepos: func(_ context.Context, repo, in, query string, _ int) (*agent.DriveSearch, error) {
			got = []any{repo, in, query}
			return &agent.DriveSearch{Files: []agent.DriveSearchFile{{Kind: agent.HitTask, Repo: "alice/other", Task: 3}}, Repos: 1}, nil
		},
		readRepos: func(_ context.Context, repo string, task int64, pages, _ string) (*agent.DriveText, error) {
			got = []any{repo, task, pages}
			return &agent.DriveText{Kind: agent.HitTask, Repo: repo, Task: task, Text: "text", Parts: []agent.DriveTextPart{}}, nil
		},
	}
	old := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true, DocsHistory: true}, calls)
	assert.NotContains(t, string(old[2].InputSchema), `"repo"`)
	for _, in := range []string{`{"query":"x","scope":"repos"}`, `{"query":"x","repo":"alice/other"}`} {
		_, err := old[2].Call(t.Context(), json.Value(in))
		assert.Error(t, err, in)
	}
	_, err := old[1].Call(t.Context(), json.Value(`{"repo":"alice/other","task":3}`))
	assert.Error(t, err)

	tools := docsTools(&agent.Lease{DocsTools: true, DocsArtifacts: true, DocsHistory: true, DocsHistoryRepos: true}, calls)
	assert.Contains(t, string(tools[2].InputSchema), `"repos"`)
	assert.Contains(t, string(tools[1].InputSchema), `"repo"`)
	assert.Contains(t, tools[2].Description, "scope repos")
	out, err := tools[2].Call(t.Context(), json.Value(`{"query":"narwhal","scope":"repos"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{"", "", "narwhal"}, got)
	assert.True(t, strings.HasPrefix(out, agent.HistoryReposReference))
	assert.Contains(t, out, `"repo":"alice/other"`)
	_, err = tools[2].Call(t.Context(), json.Value(`{"query":"narwhal","repo":"alice/other","in":"tasks"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{"alice/other", "tasks", "narwhal"}, got)
	for _, bad := range []string{`{"query":"x","scope":"repos","in":"issues"}`, `{"query":"x","scope":"repos","source":2}`} {
		_, err = tools[2].Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
	out, err = tools[1].Call(t.Context(), json.Value(`{"repo":"alice/other","task":3,"pages":"2"}`))
	require.NoError(t, err)
	assert.Equal(t, []any{"alice/other", int64(3), "2"}, got)
	assert.True(t, strings.HasPrefix(out, agent.HistoryReposReference))
	for _, bad := range []string{`{"scope":"repos","task":3}`, `{"repo":"alice/other"}`, `{"repo":"alice/other","task":3,"path":"a.md"}`, `{"repo":"alice/other","issue":7}`} {
		_, err = tools[1].Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
}

func TestDocsFetchTool(t *testing.T) {
	lease := &agent.Lease{DocsTools: true}
	assert.Len(t, docsTools(lease, driveCalls{}), 3, "no fetch without the call")
	var fail error
	tools := docsTools(lease, driveCalls{
		read: func(context.Context, bool, int64, int64, int64, string, string, string) (*agent.DriveText, error) {
			return &agent.DriveText{Text: "none", Parts: []agent.DriveTextPart{}}, nil
		},
		fetch: func(_ context.Context, _ int64, path string) (string, *agent.DriveFileMeta, error) {
			if fail != nil {
				return "", nil, fail
			}
			return "/home/u/.anorak/drive/1/2/" + path, &agent.DriveFileMeta{Path: path, MediaType: "application/pdf", Revision: 9, Size: 42}, nil
		},
	})
	require.Len(t, tools, 4)
	assert.Equal(t, "docs_fetch", tools[3].Name)
	call := func(i int, input string) (string, error) { return tools[i].Call(t.Context(), json.Value(input)) }

	out, err := call(1, `{"path":"scan.pdf"}`)
	require.NoError(t, err)
	assert.Contains(t, out, "fetch it with docs_fetch")
	out, err = call(3, `{"path":"specs/a.pdf"}`)
	require.NoError(t, err)
	assert.Contains(t, out, "Fetched specs/a.pdf (revision 9, 42 bytes, application/pdf) to:\n/home/u/.anorak/drive/1/2/specs/a.pdf\n")
	_, err = call(3, `{}`)
	assert.Error(t, err)

	for _, c := range []struct {
		err  error
		want string
	}{
		{&APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "not_found", Message: "no such file in the repository's Drive"}}, "no such file"},
		{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "fenced"}}, "lease has ended"},
		{fmt.Errorf("%w: cut", ErrUnexpectedAnswer), "didn't arrive whole"},
		{errors.New("sandbox drive-put: exit status 1: /home/u/.anorak/drive is not a directory"), "couldn't be put beside your workspace"},
	} {
		fail = c.err
		_, err := call(3, `{"path":"a.pdf"}`)
		require.Error(t, err)
		assert.Contains(t, err.Error(), c.want)
		assert.NotContains(t, err.Error(), "/home/u")
	}
	fail = nil
	for range driveFetchesMax - 1 { // one fetched above; failed ones didn't count
		_, err := call(3, `{"path":"a.pdf"}`)
		require.NoError(t, err)
	}
	_, err = call(3, `{"path":"a.pdf"}`)
	assert.ErrorContains(t, err, "at most 10")
}
