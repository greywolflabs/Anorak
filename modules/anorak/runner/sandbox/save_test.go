// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func instruction(e runner.InventoryEntry, operation string) runner.SaveInstruction {
	return runner.SaveInstruction{Subject: e.WorkspaceReport, Reason: agent.SaveRemoved, Operation: operation}
}

// TestBindSave records a save on the record it names, once: the same instruction again changes nothing, and another
// operation, another generation or an unattributed mirror are refused.
func TestBindSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")))
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")), "the same instruction again")
	require.Error(t, u.BindSave(t.Context(), instruction(build, "op-2")), "another operation for a bound generation")
	retired := instruction(build, "op-1")
	retired.Reason = agent.SaveRetired
	require.Error(t, u.BindSave(t.Context(), retired), "or the same operation with another reason")
	old := build
	old.Gen--
	require.Error(t, u.BindSave(t.Context(), instruction(old, "op-3")), "a generation the host doesn't have")
	unattributed := build
	unattributed.Person = UnattributedPerson
	require.Error(t, u.BindSave(t.Context(), instruction(unattributed, "op-4")))
	mirror := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	require.Error(t, u.BindSave(t.Context(), instruction(mirror, "op-1")), "an operation another folder keeps, whenever it was bound")

	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	assert.Equal(t, string(SavePhaseDraining), bound.State, "the inventory says where the save stands")
	assert.Equal(t, "op-1", bound.Operation)
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	assert.Equal(t, StateReady, rec.State, "the record's own state is left as it was")

	rec.State = StateRecoveryRequired
	require.NoError(t, u.records.save(rec))
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")), "its own operation, also once it is left for the admin")
}

// TestSaveFences keeps a folder whose save is bound, or whose mirror's is, from every new turn and execution, and
// from a finished task's cleanup; a deleted repo's cleanup still has it removed.
func TestSaveFences(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")))

	_, err := ws.Start(t.Context(), &bytes.Buffer{}, "sh", "-c", "true")
	require.ErrorIs(t, err, runner.ErrWorkspaceSaving, "no execution starts in it")
	_, _, err = u.Prepare(t.Context(), lease(cloneURL, base, true), false)
	require.ErrorIs(t, err, runner.ErrWorkspaceSaving, "no turn prepares it")
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: build.WorkspaceReport, Reason: agent.RemovalTaskDone})
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir(), "a finished task's cleanup leaves it to the save")

	plan := lease(cloneURL, base, false)
	plan.Task = 2
	planning, _ := prepare(t, u, plan)
	mirror := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	before, _, err := u.records.loadMirror(MirrorKey{Person: mirror.Person, OSUser: mirror.OSUser, UID: mirror.OSUID, Repo: 7})
	require.NoError(t, err)
	require.NoError(t, u.BindSave(t.Context(), instruction(mirror, "op-m")))
	_, err = planning.Start(t.Context(), &bytes.Buffer{}, "sh", "-c", "true")
	require.ErrorIs(t, err, runner.ErrWorkspaceSaving, "nor in any folder made from a mirror being saved")
	plan.Task = 3
	_, _, err = u.Prepare(t.Context(), plan, false)
	require.ErrorIs(t, err, runner.ErrWorkspaceSaving)
	after, _, err := u.records.loadMirror(before.MirrorKey)
	require.NoError(t, err)
	assert.Equal(t, before.Tasks, after.Tasks, "a refused prepare adds nothing to the mirror's history")

	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: build.WorkspaceReport, Reason: agent.RemovalRepoDeleted})
	require.NoError(t, err)
	require.NoError(t, u.FinishRemoval(t.Context(), build), "its kept word removes it")
	assert.NoDirExists(t, ws.Dir(), "a deleted repo's folder goes, without a save")
}

// TestLegacyRemovals leaves a finished task's removal a restart cut short for the server's next answer, finishes a
// deleted repo's at once, and lets a deleted repo's answer turn a finished task's removal into one without a save.
func TestLegacyRemovals(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "wip.txt"), []byte("wip"), 0o644))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Reason = StateRemoving, agent.RemovalTaskDone
	require.NoError(t, u.records.save(rec))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir(), "a finished task's removal waits for the server")

	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	_, err = u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: build.WorkspaceReport, Reason: agent.RemovalRepoDeleted})
	require.NoError(t, err)
	assert.NoDirExists(t, ws.Dir())
	mirror := c.layout(c.Users["2"]).mirror(7)
	if _, err := os.Stat(mirror); err == nil {
		assert.Empty(t, sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", "refs/anorak/saved/"), "and a deleted repo's answer means no save")
	}

	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Reason = StateRemoving, agent.RemovalRepoDeleted
	require.NoError(t, u.records.save(rec))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NoDirExists(t, ws.Dir(), "a deleted repo's removal finishes at once")

	// a half-made folder's removal that failed, bound since, is never finished by a start
	ws, _ = prepare(t, u, lease(cloneURL, base, true))
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Reason, rec.NoSave = StateRemoving, agent.RemovalTaskDone, true
	require.NoError(t, u.records.save(rec))
	require.NoError(t, u.BindSave(t.Context(), instruction(entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }), "op-n")))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.DirExists(t, ws.Dir())
	rec, has, err := u.records.load(key)
	require.NoError(t, err)
	require.True(t, has)
	assert.NotNil(t, rec.Save)
}

// TestSaveSurvivesStartup keeps every bound save through what a start does to records: a creating record isn't
// removed, an unused mirror claim isn't dropped, a mirror whose folder is gone isn't forgotten, conflicting history
// doesn't retire it, and a folder export quarantines carries its binding along.
func TestSaveSurvivesStartup(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)

	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State = StateCreating
	require.NoError(t, u.records.save(rec))
	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")))
	gone := key.Mirror()
	gone.Repo = 8
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: gone, Gen: 40, State: StateCreating, Save: &SaveBinding{Operation: "op-c", Reason: agent.SaveRemoved, Phase: SavePhaseDraining}}))
	absent := key.Mirror()
	absent.Repo = 9
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: absent, Gen: 41, State: StateReady, Save: &SaveBinding{Operation: "op-a", Reason: agent.SaveRemoved, Phase: SavePhaseDraining}}))
	unreferenced := key.Mirror()
	unreferenced.Repo = 10 // nothing on disk, nothing referencing it
	require.NoError(t, u.records.saveMirror(&MirrorRecord{MirrorKey: unreferenced, Gen: 43, State: StateReady, Save: &SaveBinding{Operation: "op-u", Reason: agent.SaveRemoved, Phase: SavePhaseDraining}}))
	conflicting := key
	conflicting.Repo, conflicting.Person = 9, 4
	require.NoError(t, u.records.save(&Record{Key: conflicting, Gen: 42, State: StateReady}))

	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	_, has, err := u.records.load(key)
	require.NoError(t, err)
	assert.True(t, has, "a bound creating record stays")
	for _, k := range []MirrorKey{gone, absent, unreferenced} {
		m, has, err := u.records.loadMirror(k)
		require.NoError(t, err)
		require.True(t, has, "repo %d", k.Repo)
		require.NotNil(t, m.Save)
	}
	m, _, err := u.records.loadMirror(absent)
	require.NoError(t, err)
	require.NotNil(t, m.Blocker, "conflicting history is reported on the bound record, never retiring it")
	assert.Equal(t, agent.BlockerUnattributed, m.Blocker.Code)

	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	rec.State = StateReady
	require.NoError(t, u.records.save(rec))
	ws := testLayout(u).workspace(7, agent.WorkspaceBuild, 1)
	require.NoError(t, os.WriteFile(filepath.Join(ws, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	var out bytes.Buffer
	res, err := u.Export(t.Context(), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }), "", &out)
	require.NoError(t, err)
	require.True(t, res.Quarantined)
	damaged, err := u.records.listDamaged()
	require.NoError(t, err)
	require.Len(t, damaged, 1)
	require.NotNil(t, damaged[0].Save, "the quarantine carries the save's binding")
	assert.Equal(t, "op-1", damaged[0].Save.Operation)
	for range 2 { // and the inventory says so, also after a start
		q := entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })
		assert.Equal(t, "op-1", q.Operation)
		assert.Equal(t, string(SavePhaseDraining), q.State)
		assert.Equal(t, agent.BlockerQuarantined, q.Blocker.Code)
		_, err = u.Reconcile(t.Context())
		require.NoError(t, err)
	}
}

// TestSaveSettlesChange leaves at startup a bound folder a crash left mid-change, keeping its binding, and settles it
// as the save's first step, which leaves its state for the change to decide.
func TestSaveSettlesChange(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Start, rec.Target = StateChanging, &Position{Commit: base, Branch: "task/1-x"}, &Position{Commit: base, Branch: "task/1-x"}
	require.NoError(t, u.records.save(rec))
	build := func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }
	require.NoError(t, u.BindSave(t.Context(), instruction(entry(t, u, build), "op-1")))
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateChanging, rec.State, "binding keeps the change's state")
	assert.NotNil(t, rec.Start)
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateChanging, rec.State, "a bound folder waits for its save's steps")

	drained, err := u.DrainSave(t.Context(), entry(t, u, build))
	require.NoError(t, err)
	assert.False(t, drained)
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	assert.Equal(t, StateReady, rec.State, "the change is settled")
	require.NotNil(t, rec.Save, "and the save stays bound")
	assert.Equal(t, "op-1", rec.Save.Operation)
	drained, err = u.DrainSave(t.Context(), entry(t, u, build))
	require.NoError(t, err)
	assert.True(t, drained, "then drained")
}

// testLayout is the sandbox layout of the test's OS user.
func testLayout(u *UnixUser) layout { return u.cfg.layout(u.cfg.Users["2"]) }
