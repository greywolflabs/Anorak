// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSurvey compares the sandbox on disk with the records at startup: a mirror no record names is recorded as
// unattributed, with the tasks its saved refs name; an export's leftover refs go; and records of a quarantined folder
// or an unreferenced mirror go only once their folder is confirmed gone, also when the whole sandbox root is.
func TestSurvey(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	l := c.layout(c.Users["2"])
	key := buildKey(t, agent.WorkspaceBuild, 1)
	mirror := l.mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	git("update-ref", "refs/anorak/saved/task-5/1", base)
	git("update-ref", "refs/anorak/saved/project/1", base)
	git("update-ref", exportRef+"9", base) // left by an export killed before it could clean up
	git("update-ref", stashRef+"3", base)

	// a mirror with no record, as hosts from before mirror records left it
	require.NoError(t, u.records.remove(key))
	require.NoError(t, u.records.removeMirror(key.Mirror(), ""))
	// in another repo, a quarantine still on disk and one the admin removed; and a mirror record whose mirror is gone
	other := buildKey(t, agent.WorkspaceBuild, 3)
	other.Repo = 9
	kept := filepath.Join(l.root, "worktrees", ".damaged", "9-3-2")
	require.NoError(t, os.MkdirAll(kept, 0o700))
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: other, Gen: 2, Path: kept}))
	other.Task = 4
	gone := filepath.Join(l.root, "worktrees", ".damaged", "9-4-2")
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: other, Gen: 2, Path: gone}))
	stale := key.Mirror()
	stale.Repo = 8
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: stale, Gen: 3, State: StateReady, Tasks: []int64{6}}))
	// a mirror and its quarantine the admin both removed
	removed := buildKey(t, agent.WorkspaceBuild, 6)
	removed.Repo = 10
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: removed, Gen: 5, Path: filepath.Join(l.root, "worktrees", ".damaged", "10-6-5")}))
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: removed.Mirror(), Gen: 4, State: StateReady, Tasks: []int64{6}}))

	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)

	mirrors, err := u.records.listMirrors()
	require.NoError(t, err)
	byRepo := map[int64]*MirrorRecord{}
	for _, m := range mirrors {
		byRepo[m.Repo] = m
	}
	assert.Nil(t, byRepo[8], "the record of a mirror that's gone, which nothing references, is forgotten")
	assert.Nil(t, byRepo[10], "also once the quarantine that referenced it is confirmed gone, in the same start")
	assert.NotNil(t, byRepo[9], "a quarantine still there keeps its mirror's record")
	adopted := byRepo[7]
	require.NotNil(t, adopted)
	assert.Equal(t, int64(UnattributedPerson), adopted.Person, "never given to whoever the config maps now")
	assert.Equal(t, int64(7), adopted.Repo)
	require.NotNil(t, adopted.Blocker)
	assert.Equal(t, agent.BlockerUnattributed, adopted.Blocker.Code)
	assert.Equal(t, []int64{5}, adopted.Tasks, "with the tasks its saved refs name")
	assert.Empty(t, git("for-each-ref", exportRef, stashRef), "an export's leftover refs go at startup")
	_, _, err = u.records.loadDamaged("9-3-2")
	require.NoError(t, err, "a quarantine still there stays")
	_, _, err = u.records.loadDamaged("9-4-2")
	require.ErrorIs(t, err, os.ErrNotExist, "one confirmed gone is forgotten")

	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceBlocked, "nobody prepares in a mirror whose owner isn't known")
	blocked, ok := errors.AsType[*runner.BlockedError](err)
	require.True(t, ok)
	assert.Equal(t, agent.BlockerUnattributed, blocked.Code, "the turn names the mirror nobody owns")

	require.NoError(t, os.RemoveAll(c.Root)) // as a volume not mounted yet
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err := u.records.loadMirror(adopted.MirrorKey)
	require.NoError(t, err)
	assert.True(t, has, "a root whose folder isn't there either keeps its records")
	require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "unmounted"), c.Root))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err = u.records.loadMirror(adopted.MirrorKey)
	require.NoError(t, err)
	assert.True(t, has, "nor does a link to one")
	require.NoError(t, os.Remove(c.Root))
	require.NoError(t, os.MkdirAll(c.Root, 0o755)) // the admin moved the sandbox away
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err = u.records.loadMirror(adopted.MirrorKey)
	require.NoError(t, err)
	assert.False(t, has, "a sandbox root that's gone counts as empty, so the unattributed mirror's record goes")
	prepare(t, u, lease(cloneURL, base, true))
}

// TestSurveyMergesTasks adds the tasks a recorded mirror's saved refs name to its history, and leaves the records of
// an account the host can't run as.
func TestSurveyMergesTasks(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	mirror := c.layout(c.Users["2"]).mirror(7)
	sh(t, mirror, "git", "--git-dir="+mirror, "update-ref", "refs/anorak/saved/task-9/1", base)
	elsewhere := buildKey(t, agent.WorkspaceBuild, 1).Mirror()
	elsewhere.OSUser = "anorak-gone"
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: elsewhere, Gen: 9, State: StateReady}))
	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)
	m, _, err := u.records.loadMirror(buildKey(t, agent.WorkspaceBuild, 1).Mirror())
	require.NoError(t, err)
	assert.Equal(t, []int64{1, 9}, m.Tasks)
	_, has, err := u.records.loadMirror(elsewhere)
	require.NoError(t, err)
	assert.True(t, has, "an account with no sandbox the host can see is left as it is")

	// a mirror the host can't read is there all the same: its record stays, and nothing in it changes
	require.NoError(t, u.records.remove(buildKey(t, agent.WorkspaceBuild, 1)))
	sh(t, mirror, "git", "--git-dir="+mirror, "update-ref", exportRef+"9", base)
	require.NoError(t, os.Rename(mirror, mirror+".real"))
	require.NoError(t, os.Symlink(mirror+".real", mirror))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err = u.records.loadMirror(buildKey(t, agent.WorkspaceBuild, 1).Mirror())
	require.NoError(t, err)
	assert.True(t, has, "an unreadable mirror's record isn't forgotten")
	assert.NotEmpty(t, sh(t, mirror+".real", "git", "--git-dir="+mirror+".real", "for-each-ref", exportRef), "and nothing in it is changed")
}

// TestHistoricalProbe asks about a folder's executions as the account its record names, also when the config no
// longer maps the person to it, instead of counting them as running for good.
func TestHistoricalProbe(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	rec.Execs = []string{strings.Repeat("a", 32)} // never launched: the probe cancels it
	c.Users = map[string]string{"3": c.Users["2"]}
	b, err := json.Marshal(c)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(u.configPath, b, 0o644))
	running, killed, err := u.probe(t.Context(), rec)
	require.NoError(t, err)
	assert.False(t, running)
	assert.False(t, killed)
}

// TestSurveyAfterCrash finds, in one start, a mirror whose claim a crash left unused while a folder was made from it,
// and records it as unattributed rather than leave it to whoever prepares next; a mirror holding only what was
// fetched from the server is left for the next prepare, with no record.
func TestSurveyAfterCrash(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	require.NoError(t, u.records.remove(key))
	m, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	m.State, m.Tasks = StateCreating, nil
	require.NoError(t, u.records.saveMirror(m))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	mirrors, err := u.records.listMirrors()
	require.NoError(t, err)
	require.Len(t, mirrors, 1)
	assert.Equal(t, int64(UnattributedPerson), mirrors[0].Person)

	fetched := lease(cloneURL, base, false)
	fetched.Repo.ID, fetched.GitToken = 8, "anorak-push-wrong" // makes the mirror, then fails to fetch
	_, _, err = u.Prepare(t.Context(), fetched, false)
	require.Error(t, err)
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	mirrors, err = u.records.listMirrors()
	require.NoError(t, err)
	assert.Len(t, mirrors, 1, "a mirror with nothing of anyone's in it gets no record")
}

// TestSurveyOldUID records a mirror on disk as unattributed when the only record of it names an older UID of the
// account, keeping that record as history.
func TestSurveyOldUID(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	mirror := c.layout(c.Users["2"]).mirror(7)
	sh(t, mirror, "git", "--git-dir="+mirror, "update-ref", "refs/anorak/saved/task-4/1", base)
	require.NoError(t, u.records.remove(key))
	m, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	require.NoError(t, u.records.removeMirror(key.Mirror(), ""))
	m.UID++ // the account was made again, under another UID
	require.NoError(t, u.records.saveMirror(m))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err := u.records.loadMirror(m.MirrorKey)
	require.NoError(t, err)
	assert.True(t, has, "the older UID's record stays as history")
	adopted, has, err := u.records.loadMirror(MirrorKey{Person: UnattributedPerson, OSUser: key.OSUser, UID: UnattributedUID, Repo: 7})
	require.NoError(t, err)
	require.True(t, has, "the mirror on disk is recorded as unattributed")
	assert.Equal(t, []int64{4}, adopted.Tasks)
}

// TestSurveyHiddenWork records a mirror as unattributed whenever anything in it may be someone's work that git
// wouldn't list: a malformed branch or stash, a symbolic ref pointing nowhere, a reflog with no ref left, a packed
// local ref, a detached HEAD. Only a mirror with nothing but fetched refs is left unrecorded.
func TestSurveyHiddenWork(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	fetched := lease(cloneURL, base, false)
	fetched.Repo.ID, fetched.GitToken = 8, "anorak-push-wrong" // makes the mirror, then fails to fetch
	_, _, err := u.Prepare(t.Context(), fetched, false)
	require.Error(t, err)
	mirror := c.layout(c.Users["2"]).mirror(8)
	unattributed := MirrorKey{Person: UnattributedPerson, OSUser: c.Users["2"], UID: UnattributedUID, Repo: 8}
	write := func(rel, content string) func() {
		path := filepath.Join(mirror, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		old, had := os.ReadFile(path)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return func() {
			if had == nil {
				require.NoError(t, os.WriteFile(path, old, 0o600))
			} else {
				require.NoError(t, os.Remove(path))
			}
		}
	}
	recorded := func() bool {
		_, err := u.Reconcile(t.Context())
		require.NoError(t, err)
		_, has, err := u.records.loadMirror(unattributed)
		require.NoError(t, err)
		require.NoError(t, u.records.removeMirror(unattributed, ""))
		return has
	}
	assert.False(t, recorded(), "nothing but fetched data: no record")
	for name, apply := range map[string]func() func(){
		"malformed branch": func() func() { return write("refs/heads/local", "garbage\n") },
		"malformed stash":  func() func() { return write("refs/stash", "garbage\n") },
		"dangling symref":  func() func() { return write("refs/heads/alias", "ref: refs/heads/nowhere\n") },
		"reflog only":      func() func() { return write("logs/refs/stash", base+" "+base+" a <a> 0 +0000\tWIP\n") },
		"HEAD reflog only": func() func() { return write("logs/HEAD", base+" "+base+" a <a> 0 +0000\tcommit: local\n") },
		"packed local ref": func() func() { return write("packed-refs", base+" refs/heads/packed\n") },
		"detached HEAD":    func() func() { return write("HEAD", base+"\n") },
	} {
		undo := apply()
		assert.True(t, recorded(), name)
		undo()
	}
}
