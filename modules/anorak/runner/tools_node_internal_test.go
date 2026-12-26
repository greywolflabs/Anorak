// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWorkspaceTools: a node turn reads, lists and searches the folder, never outside it, through a link or in .git.
func TestWorkspaceTools(t *testing.T) {
	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("token\n"), 0o600))
	root := t.TempDir()
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(content), 0o600))
	}
	write("a.go", "package a\n\nfunc A() {}\n")
	write("docs/b.md", "# B\nfunc in docs\n")
	write("bin", "x\x00y")
	write(".git/config", "[remote] url = https://token@host\n")
	write("sub/.git/config", "[remote] url = https://token@host\n")
	write("mod/.git", "gitdir: ../.git/modules/mod\n")
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(root, "link")))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "linkdir")))
	require.NoError(t, os.Symlink("a.go", filepath.Join(root, "inside")))

	tools := map[string]Tool{}
	for _, tool := range workspaceTools(root) {
		tools[tool.Name] = tool
	}
	call := func(name, input string) (string, error) {
		return tools[name].Call(t.Context(), json.Value(input))
	}

	out, err := call("read_file", `{"path":"a.go"}`)
	require.NoError(t, err)
	assert.Equal(t, "package a\n\nfunc A() {}\n", out)
	out, err = call("read_file", `{"path":"a.go","start_line":3}`)
	require.NoError(t, err)
	assert.Equal(t, "func A() {}\n", out)
	out, err = call("read_file", `{"path":"inside"}`)
	require.NoError(t, err, "a link inside the folder reads")
	assert.Contains(t, out, "package a")
	_, err = call("read_file", `{"path":"`+filepath.Join(root, "a.go")+`"}`)
	require.NoError(t, err, "an absolute path in the folder reads")
	for _, p := range []string{"../secret", filepath.Join(outside, "secret"), "link", "linkdir/secret", ".git/config", "docs/../.git/config", "sub/.git/config", "mod/.git"} {
		_, err = call("read_file", `{"path":"`+p+`"}`)
		require.ErrorIs(t, err, errOutside, p)
	}
	_, err = call("read_file", `{"path":"bin"}`)
	assert.ErrorContains(t, err, "not a text file")
	_, err = call("read_file", `{"path":"docs"}`)
	assert.ErrorContains(t, err, "not a file")

	out, err = call("list_files", `{}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"a.go", "bin", "docs/", "inside", "link", "linkdir", "mod/", "sub/"}, strings.Split(out, "\n"), "no .git, links not followed")
	out, err = call("list_files", `{"recursive":true}`)
	require.NoError(t, err)
	assert.Contains(t, out, "docs/b.md")
	assert.NotContains(t, out, "secret")
	_, err = call("list_files", `{"path":"linkdir"}`)
	require.ErrorIs(t, err, errOutside)

	out, err = call("search_files", `{"pattern":"func"}`)
	require.NoError(t, err)
	assert.Equal(t, "a.go:3: func A() {}\ndocs/b.md:2: func in docs\n", out, "links, binaries and .git left out")
	out, err = call("search_files", `{"pattern":"func","glob":"*.md"}`)
	require.NoError(t, err)
	assert.Equal(t, "docs/b.md:2: func in docs\n", out)
	out, err = call("search_files", `{"pattern":"token|gitdir"}`)
	require.NoError(t, err)
	assert.Equal(t, "[no matches]", out, "no .git searched, also a nested one")
	_, err = call("search_files", `{"pattern":"token","path":"sub/.git"}`)
	require.ErrorIs(t, err, errOutside)
	out, err = call("list_files", `{"recursive":true}`)
	require.NoError(t, err)
	assert.NotContains(t, out, ".git")
	_, err = call("search_files", `{"pattern":"("}`)
	assert.Error(t, err)
}

// TestNodeTools: a node turn gets the workspace's reads, the Anorak reads its node lists and nothing else, and
// submit_outputs, which takes the declared outputs once.
func TestNodeTools(t *testing.T) {
	node := &agent.NodeTurn{Tools: []string{"read_pipeline", "update_pipeline"}, Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}}, MaxTurns: 3}
	anorak := []Tool{{Name: "read_pipeline"}, {Name: "list_pipelines"}, {Name: "update_pipeline", Asks: true}, {Name: "close_task"}}
	var got []agent.NodeCompleted
	tools, err := nodeTools(node, t.TempDir(), anorak, nil, nil, nil, false, func(c agent.NodeCompleted) bool { got = append(got, c); return true })
	require.NoError(t, err)
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_pipeline", "submit_outputs"}, names)

	submit := tools[len(tools)-1]
	_, err = submit.Call(t.Context(), json.Value(`{"verdict":1}`))
	require.Error(t, err)
	_, err = submit.Call(t.Context(), json.Value(`{"verdict":"pass"}`))
	require.NoError(t, err)
	_, err = submit.Call(t.Context(), json.Value(`{"verdict":"fail"}`))
	require.ErrorIs(t, err, errOutputsGiven)
	assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"verdict": json.Value(`"pass"`)}}}, got)

	tools, _ = nodeTools(node, t.TempDir(), nil, nil, nil, nil, true, func(agent.NodeCompleted) bool { t.Fatal("answered twice"); return true })
	_, err = tools[len(tools)-1].Call(t.Context(), json.Value(`{"verdict":"pass"}`))
	require.ErrorIs(t, err, errOutputsGiven, "an earlier attempt answered")

	tools, _ = nodeTools(node, t.TempDir(), nil, nil, nil, nil, false, func(agent.NodeCompleted) bool { return false })
	_, err = tools[len(tools)-1].Call(t.Context(), json.Value(`{"verdict":"pass"}`))
	require.ErrorIs(t, err, errTurnsSpent, "a turn that already ended takes no outputs")
}

// TestSharedNodeTools: a listed tool of the set comes from the lease, or fails the turn; a write keeps its key through
// the server's failures and for the same call again after it gave up, and a refusal is the tool's error.
func TestSharedNodeTools(t *testing.T) {
	defer test.MockVariableValue(&nodeToolRetryFor, 1500*time.Millisecond)()
	node := &agent.NodeTurn{Tools: []string{"read_issue", "comment_on_issue"}, Outputs: []agent.NodeOutput{{Name: "done", Type: agent.OutputBoolean}}, MaxTurns: 3}
	_, err := nodeTools(node, t.TempDir(), nil, []agent.NodeToolSpec{{Name: "read_issue"}}, nil, nil, false, nil)
	require.ErrorContains(t, err, "comment_on_issue")

	var keys []string
	answers := []error{&APIError{Status: http.StatusBadGateway}, nil}
	call := func(_ context.Context, name string, c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
		keys = append(keys, c.Key)
		if len(answers) == 0 {
			return &agent.NodeToolAnswer{Refused: "alex can't comment on issues in acme/app"}, nil
		}
		err := answers[0]
		answers = answers[1:]
		return &agent.NodeToolAnswer{Outputs: map[string]string{"id": "7"}}, err
	}
	specs := []agent.NodeToolSpec{{Name: "read_issue"}, {Name: "comment_on_issue", Write: true}}
	tools, err := nodeTools(node, t.TempDir(), nil, specs, call, nil, false, nil)
	require.NoError(t, err)
	comment := tools[len(tools)-2]
	require.Equal(t, "comment_on_issue", comment.Name)

	out, err := comment.Call(t.Context(), json.Value(`{"number":3,"body":"hi"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"7"}`, out)
	require.Len(t, keys, 2)
	assert.NotEmpty(t, keys[0])
	assert.Equal(t, keys[0], keys[1], "a retry is the same call")

	answers = []error{&APIError{Status: http.StatusServiceUnavailable}, &APIError{Status: http.StatusServiceUnavailable}, &APIError{Status: http.StatusServiceUnavailable}, &APIError{Status: http.StatusServiceUnavailable}}
	keys = nil
	_, err = comment.Call(t.Context(), json.Value(`{"body":"again","number":3}`))
	require.ErrorContains(t, err, "call it again with the same fields")
	answers = nil
	_, err = comment.Call(t.Context(), json.Value(`{"number":3,"body":"again"}`))
	require.EqualError(t, err, "alex can't comment on issues in acme/app")
	assert.Equal(t, keys[0], keys[len(keys)-1], "the same call again after giving up keeps its key")

	_, err = comment.Call(t.Context(), json.Value(`{"number":3,"body":"again"}`))
	require.Error(t, err)
	assert.NotEqual(t, keys[0], keys[len(keys)-1], "an answered call's key is spent")

	node.Tools = []string{"comment_on_issue", "post_later_tool", "update_pipeline"}
	tools, err = nodeTools(node, t.TempDir(), nil, append(specs, agent.NodeToolSpec{Name: "post_later_tool", Write: true}), call, nil, false, nil)
	require.NoError(t, err)
	assert.Equal(t, "post_later_tool", tools[len(tools)-2].Name, "a tool of the set this build doesn't know is offered as the lease describes it")

	answers = []error{&APIError{Status: http.StatusForbidden, Code: "refused", Message: "alex can't sign in"}, nil}
	keys = nil
	_, err = comment.Call(t.Context(), json.Value(`{"number":4,"body":"x"}`))
	require.EqualError(t, err, "alex can't sign in")
	_, err = comment.Call(t.Context(), json.Value(`{"number":4,"body":"x"}`))
	require.NoError(t, err)
	assert.Equal(t, keys[0], keys[1], "a refusal before the server answered keeps the key")

	// calls with the same fields at once are separate writes, and one ending leaves the other's key alone
	var mu sync.Mutex
	inFlight, release := make(chan string, 2), make(chan struct{})
	lost := map[string]bool{}
	slow := func(_ context.Context, _ string, c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
		mu.Lock()
		first := len(lost) == 0
		lost[c.Key] = first
		mu.Unlock()
		inFlight <- c.Key
		<-release
		if first { // its answer is lost
			return nil, &APIError{Status: http.StatusBadGateway}
		}
		return &agent.NodeToolAnswer{Outputs: map[string]string{"id": c.Key}}, nil
	}
	tools, err = nodeTools(node, t.TempDir(), nil, specs, slow, nil, false, nil)
	require.NoError(t, err)
	comment = tools[len(tools)-2]
	defer test.MockVariableValue(&nodeToolRetryFor, time.Millisecond)()
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := comment.Call(t.Context(), json.Value(`{"number":3,"body":"same"}`))
			done <- err
		}()
	}
	a, b := <-inFlight, <-inFlight
	assert.NotEqual(t, a, b, "each call its own key")
	close(release)
	<-done
	<-done
	var lostKey string
	for k, l := range lost {
		if l {
			lostKey = k
		}
	}
	out, err = comment.Call(t.Context(), json.Value(`{"number":3,"body":"same"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"`+lostKey+`"}`, out, "the same call again finishes the one whose answer was lost")
}

type fakeDiff struct{ asked []DiffRequest }

func (f *fakeDiff) Diff(_ context.Context, req DiffRequest) (*DiffAnswer, error) {
	f.asked = append(f.asked, req)
	return &DiffAnswer{Diff: "+x", Files: []string{"a.go"}, Truncated: true}, nil
}

// TestPullTools: a pull request turn has the workspace's reads, read_diff and its answer's tool, nothing else, and
// read_diff asks the sandbox for the lease's range only, with a clean file.
func TestPullTools(t *testing.T) {
	diff := &fakeDiff{}
	rng := &agent.ReviewRange{BaseSHA: "aaa", HeadSHA: "bbb", Pull: &agent.PullReview{Number: 7, Full: true}}
	names := func(tools []Tool) []string {
		var out []string
		for _, tool := range tools {
			out = append(out, tool.Name)
		}
		return out
	}
	tools := pullTools(t.TempDir(), diff, rng, false, nil, nil)
	assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_diff", "submit_review"}, names(tools))
	reply := *rng
	reply.Pull = &agent.PullReview{Number: 7, Reply: &agent.PullReply{CommentID: 3}}
	assert.Equal(t, []string{"read_file", "list_files", "search_files", "read_diff", "submit_reply"}, names(pullTools(t.TempDir(), diff, &reply, false, nil, nil)))

	read := tools[3]
	for _, bad := range []string{`{"file":"../x"}`, `{"file":".git/config"}`, `{"file":"/etc/passwd"}`, `{"file":"a/../b"}`, `{"file":"-p"}`} {
		_, err := read.Call(t.Context(), json.Value(bad))
		assert.Error(t, err, bad)
	}
	out, err := read.Call(t.Context(), json.Value(`{"file":"src/a.go"}`))
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(out, nodeToolReference), "others' words")
	assert.Contains(t, out, `"truncated":true`)
	_, err = read.Call(t.Context(), json.Value(`{}`))
	require.NoError(t, err)
	assert.Equal(t, []DiffRequest{{Base: "aaa", Head: "bbb", Full: true, File: "src/a.go"}, {Base: "aaa", Head: "bbb", Full: true}}, diff.asked)
}
