// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildKey(t *testing.T, kind agent.WorkspaceKind, task int64) Key {
	me, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.Atoi(me.Uid)
	require.NoError(t, err)
	return Key{Person: 2, OSUser: me.Username, UID: uid, Repo: 7, Kind: kind, Task: task}
}

// TestKeptWorkspace keeps a build folder's unsaved work across turns and retries, keeps it when the branch moves under
// it and tells the agent, brings a clean folder to the branch, and carries a rewind on every turn until it is resolved.
func TestKeptWorkspace(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	assert.True(t, ws.Made())
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "new.txt"), []byte("wip"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("changed\n"), 0o644))
	session := &runner.KeptSession{Engine: "claude", Task: 1, Turn: "t1", State: json.Value(`{"session_id":"s"}`)}
	require.NoError(t, ws.KeepSession(session))
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.False(t, ws.Made(), "the folder's next turn finds it")
	for _, want := range []string{"t1", ""} {
		kept, err := ws.TakeSession()
		require.NoError(t, err)
		if want == "" {
			assert.Nil(t, kept, "taken once")
			continue
		}
		require.NotNil(t, kept, "the folder's next turn takes the session its last turn kept")
		assert.Equal(t, want, kept.Turn)
		assert.JSONEq(t, string(session.State), string(kept.State))
	}
	for range 2 {
		ws, note := prepare(t, u, lease(cloneURL, base, true))
		assert.FileExists(t, filepath.Join(ws.Dir(), "new.txt"), "a new turn or a retry keeps it")
		assert.Nil(t, note)
	}

	moved := pushTo(t, bare, "task/1-x", "upstream.txt")
	ws, note := prepare(t, u, lease(cloneURL, moved, true))
	assert.FileExists(t, filepath.Join(ws.Dir(), "new.txt"), "unsaved work stays when the branch moves")
	assert.Equal(t, base, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	require.NotNil(t, note)
	assert.True(t, note.Behind)
	assert.Equal(t, moved, note.BaseSHA)

	require.NoError(t, os.Remove(filepath.Join(ws.Dir(), "new.txt")))
	sh(t, ws.Dir(), "git", "checkout", "--", "README.md")
	require.NoError(t, ws.KeepSession(session))
	ws, note = prepare(t, u, lease(cloneURL, moved, true))
	assert.Nil(t, note)
	assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "a clean folder is brought to the branch")
	kept, err := ws.TakeSession()
	require.NoError(t, err)
	assert.Nil(t, kept, "which its kept session never read")
	assert.Equal(t, "task/1-x", sh(t, ws.Dir(), "git", "rev-parse", "--abbrev-ref", "HEAD"))

	sh(t, bare, "git", "update-ref", "refs/heads/task/1-x", base)
	for range 2 {
		ws, note = prepare(t, u, lease(cloneURL, base, true))
		assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "the folder keeps what the server dropped")
		require.NotNil(t, note)
		assert.Equal(t, moved, note.Rewound, "every turn says so")
	}
	sh(t, ws.Dir(), "git", "reset", "--quiet", "--hard", base)
	_, note = prepare(t, u, lease(cloneURL, base, true))
	assert.Nil(t, note, "resolved once the folder no longer holds it")
}

// TestLocalBranchKept never moves a task branch past commits only this host has: a folder made again checks the
// branch out as it is, and the lost folder's commit is kept under refs/anorak/saved.
func TestLocalBranchKept(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "local.txt"), []byte("mine"), 0o644))
	sh(t, ws.Dir(), "git", "add", "local.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "local")
	local := sh(t, ws.Dir(), "git", "rev-parse", "HEAD")
	require.NoError(t, os.RemoveAll(ws.Dir()))

	ws, note := prepare(t, u, lease(cloneURL, base, true))
	assert.Equal(t, local, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	assert.Equal(t, "task/1-x", sh(t, ws.Dir(), "git", "rev-parse", "--abbrev-ref", "HEAD"))
	require.NotNil(t, note, "the agent hears it is on commits only this host has")
	assert.Equal(t, local, note.Head)
	assert.False(t, note.Behind)
	mirror := c.layout(c.Users["2"]).mirror(7)
	assert.Equal(t, local, sh(t, mirror, "git", "--git-dir="+mirror, "rev-parse", "refs/anorak/saved/task-1/1"))
}

// TestRecoverAttempt changes nothing in the folder of an attempt resumed after a restart, and abandons it when the
// folder is damaged, so its lease runs out and the next attempt gets a new folder.
func TestRecoverAttempt(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "wip.txt"), []byte("wip"), 0o644))
	resumed, _, err := u.Prepare(t.Context(), lease(cloneURL, base, true), true)
	require.NoError(t, err)
	assert.Equal(t, ws.Dir(), resumed.Dir())
	assert.FileExists(t, filepath.Join(ws.Dir(), "wip.txt"))

	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), true)
	require.ErrorIs(t, err, runner.ErrWorkspaceAbandoned)
	_, has, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	assert.False(t, has)
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "wip.txt"))
	damaged, err := filepath.Glob(filepath.Join(c.layout(c.Users["2"]).root, "worktrees", ".damaged", "*", "wip.txt"))
	require.NoError(t, err)
	assert.Len(t, damaged, 1)

	// a folder no record knows, as when the records were lost, is kept aside too, never made over
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "unknown.txt"), []byte("mine"), 0o644))
	require.NoError(t, os.RemoveAll(u.records.dir))
	prepare(t, u, lease(cloneURL, base, true))
	damaged, err = filepath.Glob(filepath.Join(c.layout(c.Users["2"]).root, "worktrees", ".damaged", "*", "unknown.txt"))
	require.NoError(t, err)
	assert.Len(t, damaged, 1)
}

// TestProjectFolderSwitch switches a person's project folder between tasks only when nothing in it is unsaved, and
// never uses it for planning.
func TestProjectFolderSwitch(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	project := func(task int64, branch string) *agent.Lease {
		l := lease(cloneURL, base, true)
		l.Task, l.Branch, l.WorkspaceMode = task, branch, agent.WorkspaceProject
		return l
	}
	ws, _ := prepare(t, u, project(1, "task/1-x"))
	assert.Equal(t, c.layout(c.Users["2"]).workspace(7, agent.WorkspaceProjectFolder, 0), ws.Dir())
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "a.txt"), []byte("a"), 0o644))
	_, _, err := u.Prepare(t.Context(), project(2, "task/2-y"), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBusy)

	plan := lease(cloneURL, base, false)
	plan.Task, plan.WorkspaceMode = 2, agent.WorkspaceProject
	planning, _ := prepare(t, u, plan)
	assert.Equal(t, c.layout(c.Users["2"]).workspace(7, agent.WorkspacePlan, 2), planning.Dir())

	sh(t, ws.Dir(), "git", "stash", "--quiet", "--include-untracked")
	ws, _ = prepare(t, u, project(2, "task/2-y"))
	assert.Equal(t, "task/2-y", sh(t, ws.Dir(), "git", "rev-parse", "--abbrev-ref", "HEAD"))
	ws, _ = prepare(t, u, project(1, "task/1-x"))
	assert.Equal(t, "task/1-x", sh(t, ws.Dir(), "git", "rev-parse", "--abbrev-ref", "HEAD"))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "b.txt"), []byte("b"), 0o644))
	sh(t, ws.Dir(), "git", "add", "b.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "b")
	_, _, err = u.Prepare(t.Context(), project(2, "task/2-y"), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBusy, "a commit only this host has holds the folder too")
}

// TestPlanningCopyStartsOver makes a planning copy a command changed again at the base, since it holds no work.
func TestPlanningCopyStartsOver(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	plan := lease(cloneURL, base, false)
	ws, _ := prepare(t, u, plan)
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "a.txt"), []byte("a"), 0o644))
	sh(t, ws.Dir(), "git", "add", "a.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "a")
	session := &runner.KeptSession{Engine: "claude", Task: 1, Turn: "t1", State: json.Value(`{"session_id":"s"}`)}
	require.NoError(t, ws.KeepSession(session))
	earlier := ws
	ws, _ = prepare(t, u, plan)
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "a.txt"))
	assert.Equal(t, base, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	kept, err := ws.TakeSession()
	require.NoError(t, err)
	assert.Nil(t, kept, "a folder made again has no session of the earlier one's")
	assert.Error(t, earlier.KeepSession(session), "and takes none from the earlier one's turn")
}

// TestInterruptedChange finishes a change a crash interrupted only from a state the change can leave, and otherwise
// leaves the folder as it is for the host's admin.
func TestInterruptedChange(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	moved := pushTo(t, bare, "task/1-x", "upstream.txt")
	key := buildKey(t, agent.WorkspaceBuild, 1)
	interrupt := func() {
		rec, _, err := u.records.load(key)
		require.NoError(t, err)
		rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: moved, Branch: "task/1-x"}
		require.NoError(t, u.records.save(rec))
	}

	interrupt()
	ws, _ := prepare(t, u, lease(cloneURL, moved, true))
	assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "finished")

	sh(t, ws.Dir(), "git", "reset", "--quiet", "--hard", base)
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("staged\n"), 0o644))
	sh(t, ws.Dir(), "git", "add", "README.md")
	sh(t, ws.Dir(), "git", "checkout", "--", ".")
	interrupt()
	_, _, err := u.Prepare(t.Context(), lease(cloneURL, moved, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked, "a staged change neither commit has")
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateRecoveryRequired, rec.State)
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, moved, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked, "it stays blocked")
	assert.Equal(t, "staged\n", sh(t, ws.Dir(), "git", "show", ":README.md")+"\n", "nothing was reset")
}

// TestQuarantineKeepsStaged keeps a damaged folder's admin directory, whose index holds a staged version that is
// neither HEAD's nor the file on disk, past the replacement folder's worktree prune.
func TestQuarantineKeepsStaged(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("staged\n"), 0o644))
	sh(t, ws.Dir(), "git", "add", "README.md")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("on disk\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	prepare(t, u, lease(cloneURL, base, true))

	mirror := c.layout(c.Users["2"]).mirror(7)
	kept, err := filepath.Glob(filepath.Join(mirror, "worktrees", "*", "HEAD.quarantined"))
	require.NoError(t, err)
	require.Len(t, kept, 1)
	admin := filepath.Dir(kept[0])
	assert.Equal(t, "staged", sh(t, mirror, "git", "--git-dir="+admin, "show", ":README.md"))
	assert.FileExists(t, filepath.Join(admin, "locked"))
}

// TestFinishPartialCheckout finishes a change a crash left half done, with the index partly at the target, a file
// still at the start, and a target file written before the index, which an ordinary checkout refuses to overwrite.
func TestFinishPartialCheckout(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	clone := t.TempDir()
	sh(t, clone, "git", "clone", "--quiet", "--branch", "task/1-x", bare, ".")
	require.NoError(t, os.WriteFile(filepath.Join(clone, "README.md"), []byte("target\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(clone, "added.txt"), []byte("added\n"), 0o644))
	sh(t, clone, "git", "add", ".")
	sh(t, clone, "git", "commit", "--quiet", "-m", "target")
	sh(t, clone, "git", "push", "--quiet", "origin", "task/1-x")
	target := sh(t, clone, "git", "rev-parse", "HEAD")

	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	readme := sh(t, clone, "git", "rev-parse", target+":README.md")
	sh(t, ws.Dir(), "git", "fetch", "--quiet", bare, "task/1-x")
	sh(t, ws.Dir(), "git", "update-index", "--cacheinfo", "100644,"+readme+",README.md")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "added.txt"), []byte("added\n"), 0o644))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: target, Branch: "task/1-x"}
	require.NoError(t, u.records.save(rec))

	ws, _ = prepare(t, u, lease(cloneURL, target, true))
	assert.Equal(t, target, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	assert.Empty(t, sh(t, ws.Dir(), "git", "status", "--porcelain"))
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateReady, rec.State)

	// a symlink where the target writes a file isn't the target's, even if what it points at has the same bytes
	sh(t, ws.Dir(), "git", "checkout", "--quiet", "-B", "task/1-x", base)
	elsewhere := filepath.Join(t.TempDir(), "same")
	require.NoError(t, os.WriteFile(elsewhere, []byte("added\n"), 0o644))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(ws.Dir(), "added.txt")))
	rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: target, Branch: "task/1-x"}
	require.NoError(t, u.records.save(rec))
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, target, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked)
	link, err := os.Readlink(filepath.Join(ws.Dir(), "added.txt"))
	require.NoError(t, err)
	assert.Equal(t, elsewhere, link, "left as it is")
}

// TestSuccessiveRewrites keeps warning about commits a rewind dropped while the folder holds them, also after the
// branch is rewritten again.
func TestSuccessiveRewrites(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	a := pushTo(t, bare, "task/1-x", "a.txt")
	ws, _ := prepare(t, u, lease(cloneURL, a, true))
	require.Equal(t, a, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))

	clone := t.TempDir()
	sh(t, clone, "git", "clone", "--quiet", "--branch", "task/1-x", bare, ".")
	sh(t, clone, "git", "reset", "--quiet", "--hard", base)
	require.NoError(t, os.WriteFile(filepath.Join(clone, "b.txt"), []byte("b"), 0o644))
	sh(t, clone, "git", "add", "b.txt")
	sh(t, clone, "git", "commit", "--quiet", "-m", "b")
	sh(t, clone, "git", "push", "--quiet", "--force", "origin", "task/1-x")
	b := sh(t, clone, "git", "rev-parse", "HEAD")
	_, note := prepare(t, u, lease(cloneURL, b, true))
	require.NotNil(t, note)
	assert.Equal(t, a, note.Rewound)

	sh(t, bare, "git", "update-ref", "refs/heads/task/1-x", base)
	_, note = prepare(t, u, lease(cloneURL, base, true))
	require.NotNil(t, note, "the folder still holds a, which the server dropped")
	assert.Equal(t, a, note.Rewound)
}

// TestStagedGitlinkHoldsFolder counts a staged submodule pointer as a change, so a project folder holding one doesn't
// switch to another task.
func TestStagedGitlinkHoldsFolder(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	project := func(task int64, branch string) *agent.Lease {
		l := lease(cloneURL, base, true)
		l.Task, l.Branch, l.WorkspaceMode = task, branch, agent.WorkspaceProject
		return l
	}
	ws, _ := prepare(t, u, project(1, "task/1-x"))
	sh(t, ws.Dir(), "git", "update-index", "--cacheinfo", "160000,2222222222222222222222222222222222222222,sub")
	_, _, err := u.Prepare(t.Context(), project(2, "task/2-y"), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBusy)
}

// TestRecordIdentity keeps the records of two OS users with one UID apart, and refuses a record that is another
// workspace's.
func TestRecordIdentity(t *testing.T) {
	r := &records{dir: t.TempDir()}
	first := Key{Person: 2, OSUser: "anorak-a", UID: 1001, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1}
	renamed := first
	renamed.OSUser = "anorak-b"
	require.NoError(t, r.save(&Record{Key: first, Gen: 1, State: StateReady}))
	_, has, err := r.load(renamed)
	require.NoError(t, err)
	assert.False(t, has, "a renamed account starts its own records")
	b, err := os.ReadFile(r.path(first))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(r.path(renamed), b, 0o600))
	_, _, err = r.load(renamed)
	assert.ErrorContains(t, err, "another workspace's")
}

// TestSymlinkedAdminDirectories refuses a mirror whose worktrees directory is a symlink, so neither git nor quarantine
// writes through it.
func TestSymlinkedAdminDirectories(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	worktrees := filepath.Join(c.layout(c.Users["2"]).mirror(7), "worktrees")
	outside := t.TempDir()
	require.NoError(t, os.Rename(worktrees, filepath.Join(outside, "worktrees")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "worktrees"), worktrees))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	_, _, err := u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorContains(t, err, "not a directory of the sandbox")
	locked, err := filepath.Glob(filepath.Join(outside, "worktrees", "*", "locked"))
	require.NoError(t, err)
	assert.Empty(t, locked, "nothing was written through the symlink")
	assert.DirExists(t, ws.Dir(), "and the folder wasn't moved")
}

func removeAll(t *testing.T, u *UnixUser, reason agent.RemovalReason, match func(agent.WorkspaceReport) bool) []error {
	reports, err := u.Workspaces()
	require.NoError(t, err)
	var errs []error
	for _, r := range reports {
		if match(r) {
			_, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: r, Reason: reason})
			errs = append(errs, err)
		}
	}
	return errs
}

func all(agent.WorkspaceReport) bool { return true }

// TestCleanupSaves keeps a finished task's unsaved work before its folder goes, as git stash --include-untracked
// records it: the commit only this host has, the staged and the on-disk version, and untracked files git doesn't
// ignore. A clean folder goes without a save.
func TestCleanupSaves(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "local.txt"), []byte("local"), 0o644))
	sh(t, ws.Dir(), "git", "add", "local.txt")
	sh(t, ws.Dir(), "git", "commit", "--quiet", "-m", "local")
	local := sh(t, ws.Dir(), "git", "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("staged\n"), 0o644))
	sh(t, ws.Dir(), "git", "add", "README.md")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("on disk\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "new.txt"), []byte("new"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".gitignore"), []byte(".env\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".env"), []byte("SECRET=1"), 0o644))
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	assert.NoDirExists(t, ws.Dir())
	reports, err := u.Workspaces()
	require.NoError(t, err)
	assert.Empty(t, reports)

	mirror := c.layout(c.Users["2"]).mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	saved := "refs/anorak/saved/task-1/1"
	assert.Equal(t, local, git("rev-parse", saved+"^1"), "on top of the commit only this host had")
	assert.Equal(t, "on disk", git("show", saved+":README.md"))
	assert.Equal(t, "staged", git("show", saved+"^2:README.md"))
	assert.Equal(t, "new", git("show", saved+"^3:new.txt"))
	assert.Equal(t, "new", git("show", saved+":new.txt"))
	assert.Equal(t, "local", git("show", saved+":local.txt"))
	assert.NotContains(t, git("ls-tree", "-r", "--name-only", saved), ".env", "ignored files stay out")
	assert.NotContains(t, git("ls-tree", "-r", "--name-only", saved+"^3"), ".env")
	assert.Contains(t, git("log", "-1", "--format=%B", saved), "Reason: task_done")

	ws, _ = prepare(t, u, lease(cloneURL, base, false))
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	assert.NoDirExists(t, ws.Dir())
	assert.NotContains(t, git("for-each-ref", "--format=%(refname)"), "refs/anorak/saved/task-1/2", "a clean folder goes without a save")
}

// TestCleanupKeeps leaves a workspace when the answer names an older generation, when the person is now mapped to
// another OS user, until a restart finds them mapped back, and when its save fails.
func TestCleanupKeeps(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	old := reports[0]
	old.Gen--
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: old, Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir(), "an old answer can't remove a folder made again since")

	me := c.Users["2"]
	writeConfig := func(osUser string) {
		c.Users["2"] = osUser
		b, err := json.Marshal(c)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(u.configPath, b, 0o644))
	}
	writeConfig("nobody")
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: reports[0], Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir(), "kept while the person is mapped to another OS user")
	writeConfig(me)
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir(), "a restart leaves a finished task's removal for the server's next answer")
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: reports[0], Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.NoDirExists(t, ws.Dir(), "which finishes it")

	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	blob := sh(t, ws.Dir(), "git", "hash-object", "-w", "README.md")
	sh(t, ws.Dir(), "sh", "-c", "printf '100644 "+blob+" 1\\tconflict.txt\\n100644 "+blob+" 2\\tconflict.txt\\n' | git update-index --index-info")
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.Error(t, err)
	}
	assert.DirExists(t, ws.Dir(), "a save that fails keeps the folder")
}

// TestCleanupRepoDeleted removes a deleted repo's folders without a save, and with its last one the person's mirror,
// its saved refs and its quarantined folders.
func TestCleanupRepoDeleted(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "wip.txt"), []byte("wip"), 0o644))
	plan := lease(cloneURL, base, false)
	plan.Task = 2
	planning, _ := prepare(t, u, plan)
	l := c.layout(c.Users["2"])

	for _, err := range removeAll(t, u, agent.RemovalRepoDeleted, func(r agent.WorkspaceReport) bool { return r.Kind == agent.WorkspaceBuild }) {
		require.NoError(t, err)
	}
	assert.NoDirExists(t, ws.Dir())
	assert.DirExists(t, l.mirror(7), "another workspace of the repo is left")
	_, has, err := u.records.loadMirror(buildKey(t, agent.WorkspaceBuild, 1).Mirror())
	require.NoError(t, err)
	assert.True(t, has, "with its mirror's record")
	assert.Empty(t, sh(t, l.mirror(7), "git", "--git-dir="+l.mirror(7), "for-each-ref", "refs/anorak/saved/task-1/"), "no save")

	for _, err := range removeAll(t, u, agent.RemovalRepoDeleted, all) {
		require.NoError(t, err)
	}
	assert.NoDirExists(t, planning.Dir())
	assert.NoDirExists(t, l.mirror(7))
	damaged, err := filepath.Glob(filepath.Join(l.root, "worktrees", ".damaged", "7-*"))
	require.NoError(t, err)
	assert.Empty(t, damaged)
	records, err := filepath.Glob(filepath.Join(u.records.dir, "damaged-*.json"))
	require.NoError(t, err)
	assert.Empty(t, records)
	_, has, err = u.records.loadMirror(buildKey(t, agent.WorkspaceBuild, 1).Mirror())
	require.NoError(t, err)
	assert.False(t, has, "the mirror's record goes with it")
}

// TestCleanupSavesHiddenChanges counts and saves a changed file the index marks skip-worktree, keeps a file whose name
// starts with a space as it is, and leaves the folder's own index byte for byte when the save fails.
func TestCleanupSavesHiddenChanges(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	sh(t, ws.Dir(), "git", "update-index", "--skip-worktree", "README.md")
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "README.md"), []byte("hidden change\n"), 0o644))
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	mirror := c.layout(c.Users["2"]).mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	assert.Equal(t, "hidden change", git("show", "refs/anorak/saved/task-1/1:README.md"), "the only change was behind skip-worktree")

	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), " spaced.txt"), []byte("spaced"), 0o644))
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	assert.Equal(t, "spaced", git("show", "refs/anorak/saved/task-1/2^3: spaced.txt"))

	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	blob := sh(t, ws.Dir(), "git", "hash-object", "-w", "README.md")
	sh(t, ws.Dir(), "sh", "-c", "printf '100644 "+blob+" 1\\tconflict.txt\\n100644 "+blob+" 2\\tconflict.txt\\n' | git update-index --index-info")
	admin := filepath.Join(mirror, "worktrees", filepath.Base(sh(t, ws.Dir(), "git", "rev-parse", "--git-dir")))
	before, err := os.ReadFile(filepath.Join(admin, "index"))
	require.NoError(t, err)
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.Error(t, err)
	}
	after, err := os.ReadFile(filepath.Join(admin, "index"))
	require.NoError(t, err)
	assert.Equal(t, before, after, "a failed save leaves the folder's index as it was")
}

// TestCleanupFindsEarlierQuarantine records a folder that an earlier try quarantined, when a crash kept the runner
// from recording it, instead of forgetting it.
func TestCleanupFindsEarlierQuarantine(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	l := c.layout(c.Users["2"])
	moved := filepath.Join(l.root, "worktrees", ".damaged", "7-1-"+strconv.FormatInt(reports[0].Gen, 10))
	require.NoError(t, os.MkdirAll(filepath.Dir(moved), 0o700))
	require.NoError(t, os.Rename(ws.Dir(), moved))
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	rec.State, rec.Reason = StateRemoving, agent.RemovalTaskDone
	require.NoError(t, u.records.save(rec))

	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: reports[0], Reason: agent.RemovalTaskDone}) // the server's next answer
	require.NoError(t, err)
	damaged, err := filepath.Glob(filepath.Join(u.records.dir, "damaged-*.json"))
	require.NoError(t, err)
	assert.Len(t, damaged, 1, "the quarantined folder keeps its record")
	assert.DirExists(t, moved)
}

// TestCleanupRefusesSymlinkedDamaged never follows a symlinked quarantine directory when a deleted repo takes its
// quarantined folders along.
func TestCleanupRefusesSymlinkedDamaged(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	outside := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(outside, "7-keep"), 0o700))
	damaged := filepath.Join(c.layout(c.Users["2"]).root, "worktrees", ".damaged")
	require.NoError(t, os.RemoveAll(damaged))
	require.NoError(t, os.Symlink(outside, damaged))
	for _, err := range removeAll(t, u, agent.RemovalRepoDeleted, all) {
		require.Error(t, err)
	}
	assert.DirExists(t, filepath.Join(outside, "7-keep"))
}

// TestWorkspaceHold keeps a folder held while a program started in it runs, also from cleanup, frees it once the
// launcher confirms the program and all it started gone, and leaves it for the host's admin when a launcher died
// without confirming that.
func TestWorkspaceHold(t *testing.T) {
	t.Cleanup(test.MockVariableValue(&holdWait, 300*time.Millisecond))
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", "echo started; exec sleep 300")
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "started\n", line)

	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceHeld)
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	assert.DirExists(t, ws.Dir(), "not removed while its program runs")

	require.NoError(t, p.Stop())
	_ = p.Wait()
	prepare(t, u, lease(cloneURL, base, true))
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	assert.Empty(t, rec.Execs, "forgotten once confirmed gone")
	execs := filepath.Join(c.layout(c.Users["2"]).root, "run", "execs")
	left, err := os.ReadDir(execs)
	require.NoError(t, err)
	assert.Empty(t, left)

	killed := strings.Repeat("0f", 16)
	require.NoError(t, os.WriteFile(filepath.Join(execs, killed+".lock"), []byte("running "+killed+"\n"), 0o600))
	require.NoError(t, u.addExec(rec.Key, rec.Gen, rec.Attempt, killed))
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked)
	rec, _, err = u.records.load(rec.Key)
	require.NoError(t, err)
	assert.Equal(t, StateRecoveryRequired, rec.State)
}

// TestExecutionLaunch closes the windows around a launch: an execution the host probes before its launcher locks it
// is cancelled and can't start afterwards, one running reads as running until done, an unlocked empty lock file
// counts as killed, and an account recreated under the same name can't vouch for the old one's executions.
func TestExecutionLaunch(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	l := c.layout(c.Users["2"])
	late := strings.Repeat("1a", 16)
	resp, err := l.probe([]string{late})
	require.NoError(t, err)
	assert.Equal(t, ProbeResponse{}, *resp, "not started, and now it can't")
	_, err = l.holdExecution(late)
	require.Error(t, err, "a launcher arriving after the probe doesn't start")
	old := time.Now().Add(-365 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(l.execDir(), late+".lock"), old, old))
	_, err = l.probe([]string{strings.Repeat("5e", 16)})
	require.NoError(t, err)
	_, err = l.holdExecution(late)
	require.Error(t, err, "however late it arrives")

	live := strings.Repeat("2b", 16)
	release, err := l.holdExecution(live)
	require.NoError(t, err)
	resp, err = l.probe([]string{live})
	require.NoError(t, err)
	assert.True(t, resp.Running)
	release()
	resp, err = l.probe([]string{live})
	require.NoError(t, err)
	assert.Equal(t, ProbeResponse{}, *resp)
	assert.NoFileExists(t, filepath.Join(l.execDir(), live+".lock"), "a finished one's file goes")

	empty := strings.Repeat("3c", 16)
	require.NoError(t, os.WriteFile(filepath.Join(l.execDir(), empty+".lock"), nil, 0o600))
	resp, err = l.probe([]string{empty})
	require.NoError(t, err)
	assert.True(t, resp.Killed, "free and not done: nothing confirmed its programs gone")

	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	require.Error(t, u.addExec(rec.Key, rec.Gen+1, rec.Attempt, strings.Repeat("4d", 16)), "the folder was made again since")
	other := *rec
	other.UID++
	other.Execs = []string{live}
	running, killed, err := u.probe(t.Context(), &other)
	require.NoError(t, err)
	assert.True(t, running, "another account under that name can't confirm them gone")
	assert.False(t, killed)
}

// TestCreatingMadeAgain makes a folder a crash left half made again from scratch, since nothing of the person's
// reached it.
func TestCreatingMadeAgain(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "half.txt"), []byte("half"), 0o644))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Target = StateCreating, &Position{Commit: base, Branch: "task/1-x"}
	require.NoError(t, u.records.save(rec))

	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	assert.NoFileExists(t, filepath.Join(ws.Dir(), "half.txt"))
	assert.Equal(t, base, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	again, _, err := u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateReady, again.State)
	assert.Greater(t, again.Gen, rec.Gen, "a new generation")
}

// TestReconcileAtStartup settles every interrupted folder before the host reports anything: a change interrupted
// mid-checkout is finished, one with a staged change neither commit has or an unexpected HEAD is held and reported
// for the host's admin, and a half-made folder is removed.
func TestReconcileAtStartup(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	moved := pushTo(t, bare, "task/1-x", "upstream.txt")
	prepare(t, u, lease(cloneURL, moved, true)) // the mirror has moved
	sh(t, ws.Dir(), "git", "reset", "--quiet", "--hard", base)
	key := buildKey(t, agent.WorkspaceBuild, 1)
	interrupt := func() {
		rec, _, err := u.records.load(key)
		require.NoError(t, err)
		rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: moved, Branch: "task/1-x"}
		require.NoError(t, u.records.save(rec))
	}
	state := func() RecordState {
		rec, _, err := u.records.load(key)
		require.NoError(t, err)
		return rec.State
	}

	interrupt()
	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.Equal(t, moved, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "finished")
	assert.Equal(t, StateReady, state())

	sh(t, ws.Dir(), "git", "checkout", "--quiet", "--detach", base)
	sh(t, ws.Dir(), "git", "checkout", "--quiet", "-B", "elsewhere")
	interrupt()
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.Equal(t, StateRecoveryRequired, state(), "an unexpected HEAD")
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.True(t, reports[0].Blocked, "reported for the host's admin")

	plan := lease(cloneURL, base, false)
	plan.Task = 2
	planning, _ := prepare(t, u, plan)
	planKey := buildKey(t, agent.WorkspacePlan, 2)
	rec, _, err := u.records.load(planKey)
	require.NoError(t, err)
	rec.State = StateCreating
	require.NoError(t, u.records.save(rec))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NoDirExists(t, planning.Dir(), "nothing of the person's reached a half-made folder")
	_, has, err := u.records.load(planKey)
	require.NoError(t, err)
	assert.False(t, has)
}

// TestSaveNumbering numbers saves past every ref already there and never overwrites one.
func TestSaveNumbering(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	mirror := c.layout(c.Users["2"]).mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	git("update-ref", "refs/anorak/saved/task-1/1", base)
	git("update-ref", "refs/anorak/saved/task-1/7", base)
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "wip.txt"), []byte("wip"), 0o644))
	for _, err := range removeAll(t, u, agent.RemovalTaskDone, all) {
		require.NoError(t, err)
	}
	assert.Equal(t, base, git("rev-parse", "refs/anorak/saved/task-1/1"))
	assert.Equal(t, base, git("rev-parse", "refs/anorak/saved/task-1/7"))
	assert.Equal(t, "wip", git("show", "refs/anorak/saved/task-1/8:wip.txt"))
}

// TestReconcileHoldsDamagedMetadata holds an interrupted change whose mirror metadata is a symlink, reported for the
// host's admin, rather than leaving it changing, and logs where a removal a restart finished saved its work.
func TestReconcileHoldsDamagedMetadata(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: base, Branch: "task/1-x"}
	require.NoError(t, u.records.save(rec))
	worktrees := filepath.Join(c.layout(c.Users["2"]).mirror(7), "worktrees")
	outside := filepath.Join(t.TempDir(), "worktrees")
	require.NoError(t, os.Rename(worktrees, outside))
	require.NoError(t, os.Symlink(outside, worktrees))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	reports, err := u.Workspaces()
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.True(t, reports[0].Blocked)

	require.NoError(t, os.Remove(worktrees))
	require.NoError(t, os.Rename(outside, worktrees))
	plan := lease(cloneURL, base, false)
	plan.Task = 2
	planning, _ := prepare(t, u, plan)
	require.NoError(t, os.WriteFile(filepath.Join(planning.Dir(), "wip.txt"), []byte("wip"), 0o644))
	planKey := buildKey(t, agent.WorkspacePlan, 2)
	rec, _, err = u.records.load(planKey)
	require.NoError(t, err)
	rec.State, rec.Reason = StateRemoving, agent.RemovalTaskDone
	require.NoError(t, u.records.save(rec))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	saved, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: agent.WorkspaceReport{
		Person: planKey.Person, OSUser: planKey.OSUser,
		OSUID: planKey.UID, Repo: planKey.Repo, Kind: planKey.Kind, Task: planKey.Task, Gen: rec.Gen,
	}, Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.Equal(t, "refs/anorak/saved/task-2/1", saved)
	assert.DirExists(t, ws.Dir(), "the held folder stays")
}

// TestTaskHistory records every task whose attempts used a folder, before each runs, in the folder's record and in
// the record of the mirror it was made from, which keeps them after the folder goes.
func TestTaskHistory(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	plan := lease(cloneURL, base, false)
	prepare(t, u, plan)
	plan.Task = 2
	prepare(t, u, plan)
	project := lease(cloneURL, base, true)
	project.WorkspaceMode, project.Task = agent.WorkspaceProject, 3
	prepare(t, u, project)
	project.Task = 4
	prepare(t, u, project)

	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceProjectFolder, 0))
	require.NoError(t, err)
	assert.Equal(t, []int64{3, 4}, rec.Tasks, "a project folder names each task that used it")
	rec, _, err = u.records.load(buildKey(t, agent.WorkspacePlan, 1))
	require.NoError(t, err)
	assert.Equal(t, []int64{1}, rec.Tasks)
	mirror, has, err := u.records.loadMirror(buildKey(t, agent.WorkspacePlan, 1).Mirror())
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, StateReady, mirror.State)
	assert.Equal(t, []int64{1, 2, 3, 4}, mirror.Tasks, "the mirror names every task whose folders it made")

	for _, err := range removeAll(t, u, agent.RemovalTaskDone, func(r agent.WorkspaceReport) bool { return r.Task == 1 }) {
		require.NoError(t, err)
	}
	again, _, err := u.records.loadMirror(mirror.MirrorKey)
	require.NoError(t, err)
	assert.Equal(t, mirror.Tasks, again.Tasks, "and keeps them after a folder goes")
	assert.Equal(t, mirror.Gen, again.Gen)
}

// TestAccountCollision refuses a workspace whose OS user's folders for the repo still hold someone else's records,
// which would share their paths, and says why in the inventory until they are gone.
func TestAccountCollision(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	key := buildKey(t, agent.WorkspaceBuild, 1)
	other := key
	other.Person, other.Task = 4, 9
	require.NoError(t, u.records.save(&Record{Key: other, Gen: 1, State: StateReady}))
	_, _, err := u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked)
	assert.ErrorContains(t, err, "user 4's workspaces")
	blockedErr, ok := errors.AsType[*runner.BlockedError](err)
	require.True(t, ok)
	assert.Equal(t, agent.BlockerAccountCollision, blockedErr.Code)
	entries, err := u.Inventory()
	require.NoError(t, err)
	var blocked []agent.BlockerCode
	for _, e := range entries {
		if e.NeedsAdmin() {
			blocked = append(blocked, e.Blocker.Code)
		}
	}
	assert.Equal(t, []agent.BlockerCode{agent.BlockerAccountCollision}, blocked)
	refused, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	assert.Equal(t, StateRefused, refused.State)
	for range 2 { // and after a restart
		owner, _, err := u.collision(other)
		require.NoError(t, err)
		assert.Empty(t, owner, "the refusal's record is no evidence against the folders' owner")
		_, err = u.Reconcile(t.Context())
		require.NoError(t, err)
	}

	reused := key
	reused.UID++
	require.NoError(t, u.records.remove(other))
	require.NoError(t, u.records.removeMirror(other.Mirror(), "")) // the restart recorded person 4's mirror too
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: reused, Gen: 1, Path: "/x/.damaged/7-1-1"}))
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	assert.ErrorContains(t, err, "quarantined folder", "an account of the same name with another UID collides too")

	require.NoError(t, os.Remove(filepath.Join(u.records.dir, "damaged-7-1-1.json")))
	prepare(t, u, lease(cloneURL, base, true))
	mirror, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	assert.Nil(t, mirror.Blocker, "the blocker goes once the folders are the person's alone")
}

// TestTaskLimit refuses a task the mirror's history can't take without a save leaving one out, and keeps taking the
// tasks it already names.
func TestTaskLimit(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	key := buildKey(t, agent.WorkspaceBuild, 1)
	full := &MirrorRecord{MirrorKey: key.Mirror(), Gen: 1, State: StateReady}
	for task := int64(2); len(full.Tasks) < agent.MaxSaveTasks; task++ {
		full.Tasks = append(full.Tasks, task)
	}
	require.NoError(t, u.records.saveMirror(full))
	_, _, err := u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked)
	mirror, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	require.NotNil(t, mirror.Blocker)
	assert.Equal(t, agent.BlockerTooMany, mirror.Blocker.Code)
	assert.Len(t, mirror.Tasks, agent.MaxSaveTasks, "nothing is left out")

	known := lease(cloneURL, base, true)
	known.Task = 2
	known.Branch = ""
	known.Mode = agent.PhasePlan
	prepare(t, u, known)
	mirror, _, err = u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	require.NotNil(t, mirror.Blocker, "a full history stays reported")
	assert.Equal(t, agent.BlockerTooMany, mirror.Blocker.Code)
}

// TestSeedRecords gives records from before task histories what is still known, and a mirror record for each mirror
// they were made from, and lists workspaces, mirrors and quarantined folders in the inventory.
func TestSeedRecords(t *testing.T) {
	u, _ := testSandbox(t, nil)
	build, project := buildKey(t, agent.WorkspaceBuild, 5), buildKey(t, agent.WorkspaceProjectFolder, 0)
	require.NoError(t, u.records.save(&Record{Key: build, Gen: 1, State: StateReady}))
	require.NoError(t, u.records.save(&Record{Key: project, Gen: 2, State: StateRecoveryRequired, LastTask: 6}))
	quarantined := buildKey(t, agent.WorkspaceBuild, 7)
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: quarantined, Gen: 3, Path: "/sandboxes/x/worktrees/.damaged/7-7-3"}))
	elsewhere := quarantined
	elsewhere.Repo = 8
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: elsewhere, Gen: 4, Path: "/sandboxes/x/worktrees/.damaged/8-7-4"}))
	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)

	rec, _, err := u.records.load(project)
	require.NoError(t, err)
	assert.Equal(t, []int64{6}, rec.Tasks)
	mirror, has, err := u.records.loadMirror(build.Mirror())
	require.NoError(t, err)
	require.True(t, has)
	assert.Equal(t, []int64{5, 6, 7}, mirror.Tasks)
	mirror8, has, err := u.records.loadMirror(elsewhere.Mirror())
	require.NoError(t, err)
	require.True(t, has, "a quarantined folder's mirror gets a record too")
	assert.Equal(t, []int64{7}, mirror8.Tasks)

	entries, err := u.Inventory()
	require.NoError(t, err)
	type row struct {
		repo       int64
		kind       agent.WorkspaceKind
		task       int64
		quarantine string
		blocker    agent.BlockerCode
	}
	var rows []row
	for _, e := range entries {
		r := row{e.Repo, e.Kind, e.Task, e.Quarantine, ""}
		if e.Blocker != nil {
			r.blocker = e.Blocker.Code
		}
		rows = append(rows, r)
	}
	assert.Equal(t, []row{
		{7, agent.WorkspaceBuild, 5, "", ""},
		{7, agent.WorkspaceBuild, 7, "7-7-3", agent.BlockerQuarantined},
		{7, agent.WorkspaceMirror, 0, "", ""},
		{7, agent.WorkspaceProjectFolder, 0, "", agent.BlockerRecoveryRequired},
		{8, agent.WorkspaceBuild, 7, "8-7-4", agent.BlockerQuarantined},
		{8, agent.WorkspaceMirror, 0, "", ""},
	}, rows)
	reports, err := u.Workspaces()
	require.NoError(t, err)
	assert.Len(t, reports, 2, "what the server is told stays the workspaces")
}

// TestSeedConflicts records a mirror whose old records name more than one person, or more than one UID, for the
// same OS user's folders of a repo as unattributed, never as one of theirs, and changes nothing when run again.
func TestSeedConflicts(t *testing.T) {
	u, _ := testSandbox(t, nil)
	a := buildKey(t, agent.WorkspaceBuild, 1)
	a.Repo = 9
	b := a
	b.Person, b.Task = 4, 2
	c := a
	c.Repo, c.UID, c.Task = 10, a.UID+1, 3
	d := a
	d.Repo, d.Task = 10, 4
	for _, k := range []Key{a, b, c, d} {
		require.NoError(t, u.records.save(&Record{Key: k, Gen: k.Task, State: StateReady}))
	}
	// mirror records written before for one of them, as an earlier version did, are folded in
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: a.Mirror(), Gen: 20, State: StateReady, Tasks: []int64{1, 5}}))
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: c.Mirror(), Gen: 21, State: StateReady, Tasks: []int64{3}}))
	for range 2 {
		_, err := u.Reconcile(t.Context())
		require.NoError(t, err)
		mirrors, err := u.records.listMirrors()
		require.NoError(t, err)
		require.Len(t, mirrors, 2)
		byRepo := map[int64]*MirrorRecord{}
		for _, m := range mirrors {
			assert.Equal(t, int64(UnattributedPerson), m.Person, "repo %d", m.Repo)
			require.NotNil(t, m.Blocker)
			assert.Equal(t, agent.BlockerUnattributed, m.Blocker.Code)
			byRepo[m.Repo] = m
		}
		assert.Equal(t, []int64{1, 2, 5}, byRepo[9].Tasks, "with every task, also the retired record's")
		assert.Contains(t, byRepo[9].Blocker.Detail, "user 4", "two people")
		assert.Equal(t, []int64{3, 4}, byRepo[10].Tasks)
		assert.Contains(t, byRepo[10].Blocker.Detail, strconv.Itoa(c.UID), "two UIDs")
	}
	owner, cause, err := u.collision(a)
	require.NoError(t, err)
	assert.NotEmpty(t, owner, "nobody prepares in folders whose owner isn't known")
	assert.Equal(t, agent.BlockerUnattributed, cause, "the turn names the mirror nobody owns, not a collision")
}

// TestSeedOverLimit reports a history longer than a save can name, seeded or already recorded, and keeps all of it.
func TestSeedOverLimit(t *testing.T) {
	u, _ := testSandbox(t, nil)
	key := buildKey(t, agent.WorkspaceBuild, 0)
	require.NoError(t, os.MkdirAll(u.records.dir, 0o700))
	for task := int64(1); task <= agent.MaxSaveTasks+1; task++ { // written directly: syncing each would be slow
		k := key
		k.Task = task
		b, err := json.Marshal(&Record{Key: k, Gen: task, State: StateReady, Tasks: []int64{task}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(u.records.path(k), b, 0o600))
	}
	recorded := key.Mirror()
	recorded.Repo = 13
	long := &MirrorRecord{MirrorKey: recorded, Gen: 1, State: StateReady}
	for task := int64(1); task <= agent.MaxSaveTasks+1; task++ {
		long.Tasks = append(long.Tasks, task)
	}
	require.NoError(t, u.records.saveMirror(long))
	var since int64
	for range 2 {
		_, err := u.Reconcile(t.Context())
		require.NoError(t, err)
		for _, k := range []MirrorKey{key.Mirror(), recorded} {
			m, has, err := u.records.loadMirror(k)
			require.NoError(t, err)
			require.True(t, has)
			assert.Len(t, m.Tasks, agent.MaxSaveTasks+1)
			require.NotNil(t, m.Blocker, "repo %d", k.Repo)
			assert.Equal(t, agent.BlockerTooMany, m.Blocker.Code)
			if k == recorded {
				if since == 0 {
					since = m.Blocker.Since
				}
				assert.Equal(t, since, m.Blocker.Since, "running again changes nothing")
			}
		}
	}
}

// TestUnusedClaim forgets a mirror claim a failed prepare left before any folder was made from it, at once and at the
// next start, so the OS user can be given to someone else; a claim a folder was made from stays.
func TestUnusedClaim(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	bad := lease(cloneURL, base, true)
	bad.GitToken = "anorak-push-wrong"
	_, _, err := u.Prepare(t.Context(), bad, false)
	require.Error(t, err)
	key := buildKey(t, agent.WorkspaceBuild, 1)
	_, has, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	assert.False(t, has, "the failed prepare forgets its claim")

	other := key
	other.Person = 4
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: key.Mirror(), Gen: 1, State: StateCreating}))
	used := key
	used.Repo = 8
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: used.Mirror(), Gen: 2, State: StateCreating}))
	require.NoError(t, u.records.save(&Record{Key: used, Gen: 3, State: StateCreating}))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	owner, _, err := u.collision(other)
	require.NoError(t, err)
	assert.Empty(t, owner, "after a restart the OS user can be given to someone else")
	_, has, err = u.records.loadMirror(used.Mirror())
	require.NoError(t, err)
	assert.True(t, has, "a claim a folder was made from stays")
}

// TestNodeTurnCommit: a node turn's planning copy checks out a commit only a tag holds, or only its pull request's head,
// again on the next prepare; a commit nothing on the server holds isn't there.
func TestNodeTurnCommit(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	commitOff := func(name string) string {
		c := pushTo(t, bare, "master", name)
		sh(t, bare, "git", "update-ref", "refs/heads/master", base) // no branch holds it any more
		return c
	}
	tagged := commitOff("tagged.txt")
	sh(t, bare, "git", "tag", "v1", tagged)
	pulled := commitOff("pulled.txt")
	sh(t, bare, "git", "update-ref", "refs/pull/3/head", pulled)
	gone := commitOff("gone.txt")

	node := func(task int64, commit, pullRef string) *agent.Lease {
		l := lease(cloneURL, commit, false)
		l.Task, l.Mode = task, agent.PhaseNode
		l.Node = &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "v", Type: agent.OutputText}}, MaxTurns: 1, Commit: commit, PullRef: pullRef}
		return l
	}
	ws, _ := prepare(t, u, node(1, tagged, ""))
	assert.Equal(t, tagged, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	ws, _ = prepare(t, u, node(2, pulled, "refs/pull/3/head"))
	assert.Equal(t, pulled, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"))
	ws, _ = prepare(t, u, node(1, tagged, ""))
	assert.Equal(t, tagged, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "prepared again")

	_, _, err := u.Prepare(t.Context(), node(3, gone, ""), false)
	require.ErrorContains(t, err, "not in the repository")
}
