// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/lfs"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/translation"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilesOf(t *testing.T) {
	task := &anorak_model.AgentTask{Branch: "task/1-x"}
	pushed := time.Unix(1700000000, 0)
	assert.Equal(t, &api.AgentGitFiles{Of: "branch", Name: "task/1-x", SHA: "head", PushedAt: &pushed}, filesOf(task, taskRange{state: "ok", head: "head", pushed: pushed}))
	for _, state := range []string{"merged", "closed", "deleted", "missing"} { // what git still holds of it, as Changes shows
		assert.Equal(t, &api.AgentGitFiles{Of: "branch", Name: "task/1-x", SHA: "kept"}, filesOf(task, taskRange{state: state, head: "kept"}), state)
		assert.Nil(t, filesOf(task, taskRange{state: state}), state)
	}
}

func TestAgentTaskFiles(t *testing.T) {
	f := newAgentsFixture(t)
	git := func(stdin string, args ...string) string {
		cmd := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(f.repo).WithStdinBytes([]byte(stdin))
		out, _, err := cmd.WithEnv(append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")).RunStdString(f.ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	blob := func(text string) string { return git(text, "hash-object", "-w", "--stdin") }
	tree := func(entries ...string) string { return git(strings.Join(entries, "\n")+"\n", "mktree") }
	file := blob("x\n")
	b := tree("100644 blob " + file + "\tc.txt")
	a := tree("040000 tree "+b+"\tb", "100644 blob "+file+"\tx.txt")
	many := tree("100644 blob "+file+"\tf1", "100644 blob "+file+"\tf2", "100644 blob "+file+"\tf3", "100644 blob "+file+"\tf4", "100644 blob "+file+"\tf5")
	vendor := tree("100644 blob " + file + "\tlib.go")
	inner := git("", "commit-tree", "-m", "inner", a) // a submodule's commit that is in the repo, whose tree must not show
	root := tree("040000 tree "+a+"\ta", "040000 tree "+many+"\tmany", "160000 commit "+inner+"\tsub", "040000 tree "+vendor+"\tvendor",
		"120000 blob "+blob("a")+"\tlink", "100644 blob "+file+"\tz.txt")
	commit := git("", "commit-tree", "-m", "files", root)
	git("", "update-ref", "refs/heads/files-test", commit)
	defer git("", "update-ref", "-d", "refs/heads/files-test")

	task := &anorak_model.AgentTask{BaseBranch: "files-test"} // no branch yet: the start's files
	files, err := taskFilesCommit(f.ctx, access_model.Permission{}, f.repo, task)
	require.NoError(t, err)
	assert.Equal(t, &api.AgentGitFiles{Of: "base", Name: "files-test", SHA: commit}, files, "no branch row: no push time")

	paths := func(nodes []*AgentFilesNode) []string {
		var out []string
		for _, n := range nodes {
			out = append(out, n.FullPath)
		}
		return out
	}
	folder := func(dir string, skip int, open ...string) *AgentTaskFolder {
		t.Helper()
		out, err := AgentTaskFiles(f.ctx, access_model.Permission{}, f.repo, task, commit, dir, skip, open)
		require.NoError(t, err)
		return out
	}
	refused := func(err error) string {
		var e *AgentError
		require.ErrorAs(t, err, &e)
		return e.Code
	}
	top := folder("", 0)
	assert.Equal(t, []string{"a", "many", "sub", "vendor", "link", "z.txt"}, paths(top.Nodes), "folders first, as the code view")
	assert.Equal(t, [2]string{"commit", "symlink"}, [2]string{top.Nodes[2].EntryMode, top.Nodes[4].EntryMode})
	assert.Zero(t, top.More)
	assert.NotEmpty(t, top.Icons)

	opened := folder("", 0, "a/b", "nope/x", "../a", "z.txt", "link", "sub", "sub/b")
	assert.Equal(t, []string{"a/b", "a/x.txt"}, paths(opened.Nodes[0].Children))
	assert.Equal(t, []string{"a/b/c.txt"}, paths(opened.Nodes[0].Children[0].Children))
	for _, n := range opened.Nodes[1:] {
		assert.Nil(t, n.Children, "only folders on the way to an open path, never a link: %s", n.FullPath)
	}
	assert.Equal(t, []string{"a/b/c.txt"}, paths(folder("a", 0, "a/b", "b").Nodes[0].Children), "open paths are from the top")
	assert.Nil(t, folder("", 0, "a/missing", "a/x.txt").Nodes[0].Children, "an open path that isn't a folder opens nothing on its way")

	for _, dir := range []string{"link", "z.txt", "nope", "/a", "a/", "a/./b", "../a", "a/../a", "sub", "sub/b", "z.txt/b", "link/b", "a/x.txt/b"} {
		_, err := AgentTaskFiles(f.ctx, access_model.Permission{}, f.repo, task, commit, dir, 0, nil)
		assert.Equal(t, "not_found", refused(err), dir)
	}
	_, err = AgentTaskFiles(f.ctx, access_model.Permission{}, f.repo, task, "0000", "", 0, nil)
	var e *AgentError
	require.ErrorAs(t, err, &e)
	assert.Equal(t, [2]any{"stale", commit}, [2]any{e.Code, e.Current["sha"]})

	defer test.MockVariableValue(&filesFolderPage, 2)()
	page := folder("many", 0)
	assert.Equal(t, []string{"many/f1", "many/f2"}, paths(page.Nodes))
	assert.Equal(t, 3, page.More)
	page = folder("many", 4)
	assert.Equal(t, [2]any{[]string{"many/f5"}, 0}, [2]any{paths(page.Nodes), page.More})
	assert.Empty(t, folder("many", 9).Nodes)
	page = folder("", 0, "vendor", "many")
	assert.Equal(t, []string{"a", "many", "vendor"}, paths(page.Nodes), "an open folder past the page is listed too")
	assert.Equal(t, 4, page.More)
	assert.Equal(t, [2]any{[]string{"vendor/lib.go"}, 0}, [2]any{paths(page.Nodes[2].Children), page.Nodes[2].More})
	assert.Equal(t, 3, page.Nodes[1].More)

	defer test.MockVariableValue(&filesBudget, 5)()
	page = folder("", 0, "a", "many") // the top page takes 2, a 2, and many's 2 no longer fit
	assert.Equal(t, []string{"a/b", "a/x.txt"}, paths(page.Nodes[0].Children))
	assert.Nil(t, page.Nodes[1].Children, "past the budget")
	assert.True(t, page.Incomplete)

	list, err := AgentTaskFileNames(f.ctx, access_model.Permission{}, f.repo, task, commit, 0)
	require.NoError(t, err)
	assert.Equal(t, []string{"a/b/c.txt", "a/x.txt", "link", "many/f1", "many/f2", "many/f3", "many/f4", "many/f5", "vendor/lib.go", "z.txt"}, list.Files, "vendored ones too")
	assert.Equal(t, []string{"link"}, list.Links)
	defer test.MockVariableValue(&filesListPage, 3)()
	list, err = AgentTaskFileNames(f.ctx, access_model.Permission{}, f.repo, task, commit, 2)
	require.NoError(t, err)
	assert.Equal(t, [3]any{[]string{"link", "many/f1", "many/f2"}, []string{"link"}, 5}, [3]any{list.Files, list.Links, list.More}, "the page's own links")
	list, err = AgentTaskFileNames(f.ctx, access_model.Permission{}, f.repo, task, commit, 3)
	require.NoError(t, err)
	assert.Equal(t, [3]any{[]string{"many/f1", "many/f2", "many/f3"}, []string(nil), 4}, [3]any{list.Files, list.Links, list.More})

	gone := &anorak_model.AgentTask{BaseBranch: "gone"}
	_, err = taskFilesCommit(f.ctx, access_model.Permission{}, f.repo, gone)
	assert.Equal(t, "unknown", refused(err), "no base, nothing to show")
	_, err = AgentTaskFileNames(f.ctx, access_model.Permission{}, f.repo, gone, commit, 0)
	assert.Equal(t, "unknown", refused(err))
}

func TestTaskEditBase(t *testing.T) {
	f := newAgentsFixture(t)
	task := &anorak_model.AgentTask{Index: 1, Branch: "task/1-a b", BaseBranch: "master"}
	owner, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, f.user)
	require.NoError(t, err)
	units := func(mode perm_model.AccessMode, types ...unit_model.Type) access_model.Permission {
		var p access_model.Permission
		var list []*repo_model.RepoUnit
		for _, u := range types {
			list = append(list, &repo_model.RepoUnit{RepoID: f.repo.ID, Type: u})
		}
		p.SetUnitsWithDefaultAccessMode(list, mode)
		return p
	}
	ok := taskRange{state: "ok", head: "head"}
	pull := func(merged, closed bool) *issues_model.PullRequest {
		return &issues_model.PullRequest{HasMerged: merged, Issue: &issues_model.Issue{IsClosed: closed}}
	}
	const want = "/user2/repo1/_edit/task/1-a%20b/"
	assert.Equal(t, want, taskEditBase(f.ctx, f.user, owner, f.repo, task, ok, nil, false), "a writer of the task's branch")
	assert.Equal(t, want, taskEditBase(f.ctx, f.user, owner, f.repo, task, ok, pull(false, false), true), "its pull request open")
	assert.Equal(t, want, taskEditBase(f.ctx, f.user, owner, f.repo, task, ok, pull(true, true), true), "merged, with work since")
	assert.Equal(t, want, taskEditBase(f.ctx, f.user, units(perm_model.AccessModeWrite, unit_model.TypeCode), f.repo, task, ok, nil, false), "a writer who can't see pull requests: the task has none")
	assert.Empty(t, taskEditBase(f.ctx, f.user, owner, f.repo, task, ok, pull(false, true), true), "its pull request closed")
	for _, state := range []string{"merged", "closed", "deleted", "missing"} {
		assert.Empty(t, taskEditBase(f.ctx, f.user, owner, f.repo, task, taskRange{state: state, head: "kept"}, nil, false), state)
	}
	assert.Empty(t, taskEditBase(f.ctx, nil, owner, f.repo, task, ok, nil, false), "anonymous")
	assert.Empty(t, taskEditBase(f.ctx, f.user, units(perm_model.AccessModeRead, unit_model.TypeCode, unit_model.TypePullRequests), f.repo, task, ok, nil, false), "a code reader")
	assert.Empty(t, taskEditBase(f.ctx, f.user, owner, f.repo, &anorak_model.AgentTask{BaseBranch: "master"}, ok, nil, false), "no task branch yet")

	rule := &git_model.ProtectedBranch{RepoID: f.repo.ID, RuleName: "task/*"}
	require.NoError(t, db.Insert(f.ctx, rule))
	defer func() { _, _ = db.DeleteByID[git_model.ProtectedBranch](f.ctx, rule.ID) }()
	assert.Empty(t, taskEditBase(f.ctx, f.user, owner, f.repo, task, ok, nil, false), "a protected branch the doer can't push to: the editor would only offer a new branch")
}

func TestAgentTaskFileRows(t *testing.T) {
	f := newAgentsFixture(t)
	git := func(stdin string, args ...string) string {
		cmd := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(f.repo).WithStdinBytes([]byte(stdin))
		out, _, err := cmd.WithEnv(append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")).RunStdString(f.ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	blob := func(text string) string { return git(text, "hash-object", "-w", "--stdin") }
	tree := func(entries ...string) string { return git(strings.Join(entries, "\n")+"\n", "mktree") }
	png := "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89"
	pointer, err := lfs.GeneratePointer(strings.NewReader("a large file"))
	require.NoError(t, err)
	_, err = git_model.NewLFSMetaObject(f.ctx, f.repo.ID, pointer)
	require.NoError(t, err)
	defer func() { _, _ = git_model.RemoveLFSMetaObjectByOid(f.ctx, f.repo.ID, pointer.Oid) }()
	sub := tree("100644 blob " + blob("package a\n") + "\tb.go")
	root := tree("040000 tree "+sub+"\ta", "100644 blob "+blob("one\ntwo\n\u202ethree")+"\tmain.go", "100644 blob "+blob("")+"\tempty.txt",
		"100644 blob "+blob(png)+"\tlogo.png", "100644 blob "+blob("\x00\x01\x02\x03")+"\tdata.bin", "100644 blob "+blob(pointer.StringContent())+"\tbig.psd",
		"120000 blob "+blob("a/b.go")+"\tlink", "160000 commit "+git("", "commit-tree", "-m", "inner", sub)+"\tsub",
		"100644 blob "+blob(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`)+"\tpic.svg", "100644 blob "+blob("*.weird linguist-language=Go\n")+"\t.gitattributes",
		"100644 blob "+blob("package main\n")+"\tx.weird", "100644 blob "+blob("<img src=x onerror=alert(1)>\n")+"\tevil.txt")
	commit := git("", "commit-tree", "-m", "files", root)
	git("", "update-ref", "refs/heads/file-rows-test", commit)
	defer git("", "update-ref", "-d", "refs/heads/file-rows-test")
	task := &anorak_model.AgentTask{BaseBranch: "file-rows-test"}
	open := func(p string) *AgentTaskFile {
		t.Helper()
		out, err := AgentTaskFileRows(f.ctx, access_model.Permission{}, f.repo, task, commit, p, translation.MockLocale{})
		require.NoError(t, err)
		return out
	}

	text := open("main.go")
	assert.Equal(t, [3]any{"text", 3, false}, [3]any{text.Kind, text.Lines, text.Truncated}, "three lines, the last without a line break")
	require.Len(t, text.Rows, 3)
	assert.Contains(t, string(text.Rows[0]), `class="`, "coloured as the code view")
	assert.Contains(t, string(text.Rows[2]), "escaped-code-point", "a bidi character shows escaped")
	assert.Equal(t, "/user2/repo1/raw/commit/"+commit+"/main.go", text.RawURL)
	assert.Equal(t, [2]any{"text", 1}, [2]any{open("a/b.go").Kind, open("a/b.go").Lines})
	assert.Zero(t, open("empty.txt").Lines)
	assert.Contains(t, string(open("x.weird").Rows[0]), `class="kn"`, "coloured as the language its attribute names")
	evil := string(open("evil.txt").Rows[0])
	assert.NotContains(t, evil, "<img")
	assert.Contains(t, evil, "&lt;img")
	defer test.MockVariableValue(&setting.UI.SVG.Enabled, true)()
	assert.Equal(t, "image", open("pic.svg").Kind)
	defer test.MockVariableValue(&setting.UI.SVG.Enabled, false)()
	assert.Equal(t, "text", open("pic.svg").Kind, "its source, as the code view shows it when SVG images are off")

	for p, kind := range map[string]string{"logo.png": "image", "data.bin": "binary", "link": "link"} {
		got := open(p)
		assert.Equal(t, kind, got.Kind, p)
		assert.Empty(t, got.Rows, p)
	}
	defer test.MockVariableValue(&setting.LFS.StartServer, false)()
	assert.Equal(t, "text", open("big.psd").Kind, "without LFS a pointer is the text it is, as the code view")
	defer test.MockVariableValue(&setting.LFS.StartServer, true)()
	lfsFile := open("big.psd")
	assert.Equal(t, [3]any{"lfs", pointer.Size, "/user2/repo1/media/commit/" + commit + "/big.psd"}, [3]any{lfsFile.Kind, lfsFile.Size, lfsFile.RawURL})
	assert.Equal(t, "a/b.go", open("link").Target)

	for _, p := range []string{"", "a", "sub", "sub/b.go", "link/b.go", "nope", "/main.go", "./main.go", "a/../main.go", "main.go/x"} {
		_, err := AgentTaskFileRows(f.ctx, access_model.Permission{}, f.repo, task, commit, p, translation.MockLocale{})
		var e *AgentError
		require.ErrorAs(t, err, &e, p)
		assert.Equal(t, "not_found", e.Code, "a folder, a submodule, a path through a link or nothing: %q", p)
	}
	_, err = AgentTaskFileRows(f.ctx, access_model.Permission{}, f.repo, task, "0000", "main.go", translation.MockLocale{})
	var e *AgentError
	require.ErrorAs(t, err, &e)
	assert.Equal(t, [2]any{"stale", commit}, [2]any{e.Code, e.Current["sha"]})

	defer test.MockVariableValue(&fileRowsLines, 2)()
	cut := open("main.go")
	assert.Equal(t, [3]any{2, 3, true}, [3]any{len(cut.Rows), cut.Lines, cut.Truncated}, "the first lines, and how many there are")
	defer test.MockVariableValue(&setting.UI.MaxDisplayFileSize, 4)()
	big := open("main.go")
	assert.Equal(t, [2]any{"too_large", int64(len("one\ntwo\n\u202ethree"))}, [2]any{big.Kind, big.Size})
}

func TestCutLines(t *testing.T) {
	text := []byte("ab\ncd\nef")
	assert.Equal(t, "ab\ncd\n", string(cutLines(text, 2, 100)))
	assert.Equal(t, "ab\n", string(cutLines(text, 9, 5)), "whole lines within the bytes")
	assert.Equal(t, "ab\ncd\nef", string(cutLines(text, 9, 100)))
	assert.Equal(t, "a", string(cutLines([]byte("aéb"), 9, 2)), "one long line cut at a character")

	lines := func(text string, maxLines, maxBytes int) [3]any {
		defer test.MockVariableValue(&fileRowsLines, maxLines)()
		defer test.MockVariableValue(&fileRowsBytes, maxBytes)()
		shown, n, truncated, err := readLines(strings.NewReader(text))
		require.NoError(t, err)
		return [3]any{string(shown), n, truncated}
	}
	assert.Equal(t, [3]any{"", 0, false}, lines("", 9, 100))
	assert.Equal(t, [3]any{"a", 1, false}, lines("a", 9, 100))
	assert.Equal(t, [3]any{"a\nb\n", 2, false}, lines("a\nb\n", 9, 100), "no line after the last line break")
	assert.Equal(t, [3]any{"a\n", 3, true}, lines("a\nbcdef\ng", 9, 4), "the rest counted, not kept")
	assert.Equal(t, [3]any{"abc", 1, true}, lines("abcdefgh", 9, 3), "one long line, cut")
	assert.Equal(t, [3]any{"a\nb\n", 3, true}, lines("a\nb\nc", 2, 100))
}
