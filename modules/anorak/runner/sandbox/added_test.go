// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const addedFolder = ".anorak-repos/o/other"

// addedLease is a build lease of repo 7 with repo 8 added, served beside it.
func addedLease(t *testing.T, cloneURL, base, bare string) *agent.Lease {
	other := filepath.Join(filepath.Dir(bare), "other.git")
	if _, err := os.Stat(other); err != nil {
		sh(t, filepath.Dir(bare), "git", "clone", "--quiet", "--bare", bare, other)
	}
	l := lease(cloneURL, base, true)
	l.ReadToken = testToken
	l.Repos = []agent.LeaseAddedRepo{{ID: 8, Owner: "o", Name: "other", CloneURL: strings.TrimSuffix(cloneURL, "repo.git") + "other.git", Folder: addedFolder, BaseBranch: "master", Branch: "task/1-x", BaseSHA: base}}
	return l
}

// TestAddedRepos makes an added repo's folder inside the task's, hidden from it, keeps its unsaved work across turns,
// and keeps that work in the added repo's own mirror before the folder goes, when the lease drops it or the task ends.
func TestAddedRepos(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, addedLease(t, cloneURL, base, bare))
	child := filepath.Join(ws.Dir(), addedFolder)
	assert.FileExists(t, filepath.Join(child, "README.md"))
	assert.Equal(t, "task/1-x", sh(t, child, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.Equal(t, []string{addedFolder}, ws.added)
	assert.Contains(t, ws.pushRepos, "o/other")
	assert.Empty(t, sh(t, ws.Dir(), "git", "status", "--porcelain", "--ignored=no"), "the task folder's git doesn't see it")

	require.NoError(t, os.WriteFile(filepath.Join(child, "wip.txt"), []byte("wip"), 0o644))
	prepare(t, u, addedLease(t, cloneURL, base, bare))
	assert.FileExists(t, filepath.Join(child, "wip.txt"), "a new turn keeps its unsaved work")

	prepare(t, u, lease(cloneURL, base, true))
	assert.NoDirExists(t, filepath.Join(ws.Dir(), agent.AddedReposDir), "a lease without it removes it")
	mirror := c.layout(c.Users["2"]).mirror(8)
	kept := strings.Fields(sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", "--format=%(refname)", addedKeptRefs))
	require.Len(t, kept, 1, "its work is kept in its own repo's mirror first")
	assert.Equal(t, "wip", sh(t, mirror, "git", "--git-dir="+mirror, "show", kept[0]+":wip.txt"))
	assert.Equal(t, addedKeptMessage, sh(t, mirror, "git", "--git-dir="+mirror, "log", "-1", "--format=%B", kept[0]), "it says nothing of the home task")

	ws, _ = prepare(t, u, addedLease(t, cloneURL, base, bare))
	require.NoError(t, os.WriteFile(filepath.Join(child, "done.txt"), []byte("done"), 0o644))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{Person: key.Person, OSUser: key.OSUser, OSUID: key.UID, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Gen: rec.Gen, Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.NoDirExists(t, ws.Dir())
	kids, err := u.records.listAdded()
	require.NoError(t, err)
	assert.Empty(t, kids)
	kept = strings.Fields(sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", "--format=%(refname)", addedKeptRefs))
	assert.Len(t, kept, 2, "the task's end keeps it too")
	assert.NotContains(t, sh(t, mirror, "git", "--git-dir="+mirror, "worktree", "list"), addedFolder, "its worktree is pruned")
}

// TestAddedReposDamaged keeps a damaged added repo's folder whole before making it again, and tells every turn where.
func TestAddedReposDamaged(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, addedLease(t, cloneURL, base, bare))
	child := filepath.Join(ws.Dir(), addedFolder)
	require.NoError(t, os.WriteFile(filepath.Join(child, "wip.txt"), []byte("wip"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(child, ".git")))
	_, note := prepare(t, u, addedLease(t, cloneURL, base, bare))
	require.NotNil(t, note)
	require.Len(t, note.Kept, 1)
	assert.Equal(t, runner.KeptWork{Repo: 8, Folder: addedFolder, Ref: note.Kept[0].Ref}, note.Kept[0])
	assert.Equal(t, "wip", sh(t, child, "git", "show", note.Kept[0].Ref+":files/wip.txt"), "seen from the folder made again")
	assert.NoFileExists(t, filepath.Join(child, "wip.txt"))
	_, again := prepare(t, u, addedLease(t, cloneURL, base, bare))
	require.NotNil(t, again)
	assert.Equal(t, note.Kept, again.Kept, "every turn hears it, so a prepare cut short later loses nothing")
}

// TestAddedReposRefused refuses a task folder whose .anorak-repos the host didn't make, a symlink in its place, and
// added repos in a project folder; a planning copy gets its own detached copy at the base.
func TestAddedReposRefused(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	stray := filepath.Join(ws.Dir(), agent.AddedReposDir, "x", "y")
	require.NoError(t, os.MkdirAll(stray, 0o755))
	_, _, err := u.Prepare(t.Context(), addedLease(t, cloneURL, base, bare), false)
	refused, ok := errors.AsType[*runner.RefusedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, agent.FailAddedFolderTaken, refused.Reason)

	require.NoError(t, os.RemoveAll(filepath.Join(ws.Dir(), agent.AddedReposDir)))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(ws.Dir(), agent.AddedReposDir)))
	_, _, err = u.Prepare(t.Context(), addedLease(t, cloneURL, base, bare), false)
	require.Error(t, err, "a symlink is never followed")
	require.NoError(t, os.Remove(filepath.Join(ws.Dir(), agent.AddedReposDir)))

	l := addedLease(t, cloneURL, base, bare)
	l.WorkspaceMode = agent.WorkspaceProject
	_, _, err = u.Prepare(t.Context(), l, false)
	refused, ok = errors.AsType[*runner.RefusedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, agent.FailAddedReposProject, refused.Reason)

	l = addedLease(t, cloneURL, base, bare)
	l.Mode, l.Branch = agent.PhasePlan, ""
	plan, _ := prepare(t, u, l)
	child := filepath.Join(plan.Dir(), addedFolder)
	assert.Equal(t, base, sh(t, child, "git", "rev-parse", "HEAD"))
	assert.Equal(t, "HEAD", sh(t, child, "git", "rev-parse", "--abbrev-ref", "HEAD"))
}

// TestAddedReposReconcile finishes a child's removal a restart cut short, and its work is kept once.
func TestAddedReposReconcile(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, addedLease(t, cloneURL, base, bare))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), addedFolder, "wip.txt"), []byte("wip"), 0o644))
	kids, err := u.records.childrenOf(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	require.Len(t, kids, 1)
	kids[0].State = StateKeeping
	require.NoError(t, u.records.saveAdded(kids[0]))

	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(ws.Dir(), addedFolder))
	kids, err = u.records.listAdded()
	require.NoError(t, err)
	assert.Empty(t, kids)
	mirror := c.layout(c.Users["2"]).mirror(8)
	assert.Len(t, strings.Fields(sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", "--format=%(refname)", addedKeptRefs)), 1)
}

// TestAddedScopeInUse keeps the added repo's mirror from being saved and removed while a child is made from it.
func TestAddedScopeInUse(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, addedLease(t, cloneURL, base, bare))
	key := buildKey(t, agent.WorkspaceMirror, 0)
	key.Repo = 8
	live, _, err := u.scopeInUse(key)
	require.NoError(t, err)
	assert.True(t, live)
}

// TestAddedRepoMidTurn makes the folder of a repo the agent added in a running turn, leaving the task folder's work as it
// is, and sends the push token there until the repo leaves the task; a folder the host didn't make refuses it.
func TestAddedRepoMidTurn(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, c := testSandbox(t, nil)
	added := addedLease(t, cloneURL, base, bare).Repos[0]
	l := lease(cloneURL, base, true)
	l.ReadToken, l.Attempt = testToken, "a-1"
	ws, _ := prepare(t, u, l)
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "wip.txt"), []byte("wip"), 0o644))

	require.NoError(t, ws.AddRepo(t.Context(), added))
	child := filepath.Join(ws.Dir(), addedFolder)
	assert.Equal(t, "task/1-x", sh(t, child, "git", "rev-parse", "--abbrev-ref", "HEAD"))
	assert.FileExists(t, filepath.Join(ws.Dir(), "wip.txt"), "the turn's work stays")
	assert.Equal(t, []string{addedFolder}, ws.added)
	pushList := c.layout(c.Users["2"]).pushList("a-1")
	b, err := os.ReadFile(pushList)
	require.NoError(t, err)
	assert.Equal(t, "o/other\n", string(b))
	require.NoError(t, ws.AddRepo(t.Context(), added), "again, as a retried call does")
	assert.Equal(t, []string{"o/other"}, ws.pushRepos)

	require.NoError(t, ws.DropPushRepo(t.Context(), "o/other"))
	b, err = os.ReadFile(pushList)
	require.NoError(t, err)
	assert.Equal(t, "\n", string(b))
	assert.DirExists(t, child, "its folder stays until the next turn keeps its work")

	var wg sync.WaitGroup
	for _, n := range []string{"o/a", "o/b", "o/c", "o/d"} {
		wg.Go(func() { assert.NoError(t, ws.AddPushRepo(t.Context(), n)) })
	}
	wg.Wait()
	assert.ElementsMatch(t, []string{"o/a", "o/b", "o/c", "o/d"}, ws.pushRepos, "parallel calls keep each other's repos")

	ws, _ = prepare(t, u, l)
	require.NoError(t, os.MkdirAll(filepath.Join(ws.Dir(), agent.AddedReposDir, "x", "y"), 0o755))
	err = ws.AddRepo(t.Context(), added)
	refused, ok := errors.AsType[*runner.RefusedError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, agent.FailAddedFolderTaken, refused.Reason)
}
