// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSavedWorkTriggers decides each entry of a host's report in a fixed order: a deleted repo's goes, a quarantined
// folder waits, a save already made is carried on, a permanent change saves the work, and a finished task's folder
// goes. Saves and their removals pass only through the gate, and a suppressed one is never a task_done.
func TestSavedWorkTriggers(t *testing.T) {
	defer test.MockVariableValue(&completedWorkspaceGrace, 0)()
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	runner.Protocol = agent.ReportFormat3
	open, done := f.create(), f.create()
	_, err := DispatchAgentTurn(f.ctx, runner) // the evidence that this host may hold user 2's work in repo 1
	require.NoError(t, err)
	f.must(done, AgentCommand{Op: OpClose})

	on, off := answerRules{savedWork: true, inventory: true}, answerRules{inventory: true}
	mapped := []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}}
	ws := func(task, gen int64) agent.WorkspaceReport {
		return agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: gen}
	}
	entry := func(r agent.WorkspaceReport) agent.InventoryEntry {
		return agent.InventoryEntry{WorkspaceReport: r, State: "ready"}
	}
	beat := func(rules answerRules, users []agent.HostUser, entries ...agent.InventoryEntry) ([]agent.WorkspaceRemoval, []agent.SaveOrder) {
		t.Helper()
		remove, save, err := heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: users, Inventory: entries}, agent.ReportFormat3, rules)
		require.NoError(t, err)
		return remove, save
	}
	removal := func(reason agent.RemovalReason, r agent.WorkspaceReport) []agent.WorkspaceRemoval {
		return []agent.WorkspaceRemoval{{WorkspaceReport: r, Reason: reason}}
	}
	saveOf := func(r agent.WorkspaceReport) *anorak_model.AgentSave {
		save, has, err := anorak_model.GetAgentSaveBySubject(f.ctx, anorak_model.AgentSaveSubjectKey(runner.ID, r))
		require.NoError(t, err)
		if !has {
			return nil
		}
		return save
	}
	ordered := func(save []agent.SaveOrder, r agent.WorkspaceReport, reason agent.SaveReason) *anorak_model.AgentSave {
		t.Helper()
		s := saveOf(r)
		require.NotNil(t, s)
		require.Len(t, save, 1)
		assert.Equal(t, agent.SaveOrder{Subject: r, Reason: reason, Operation: s.Operation, Token: save[0].Token}, save[0])
		assert.True(t, checkAgentSaveToken(runner, s.Operation, save[0].Token, time.Now()))
		assert.Equal(t, reason, s.Reason)
		return s
	}

	// a done task's folder goes, an open one's stays
	remove, save := beat(on, mapped, entry(ws(open, 1)), entry(ws(done, 1)))
	assert.Equal(t, removal(agent.RemovalTaskDone, ws(done, 1)), remove)
	assert.Empty(t, save)

	// moved: suppressed, it answers nothing and makes no save, never task_done
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
	remove, save = beat(off, mapped, entry(ws(done, 2)))
	assert.Empty(t, remove)
	assert.Empty(t, save)
	assert.Nil(t, saveOf(ws(done, 2)))
	_, save = beat(on, mapped, entry(ws(done, 2)))
	moved := ordered(save, ws(done, 2), agent.SaveMoved)
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, runner.ID))

	// a save already made is carried on with its first reason when access is back, and its folder never takes task_done
	remove, save = beat(on, mapped, entry(ws(done, 2)))
	assert.Empty(t, remove)
	assert.Equal(t, moved.Operation, ordered(save, ws(done, 2), agent.SaveMoved).Operation)
	remove, save = beat(off, mapped, entry(ws(done, 2)))
	assert.Empty(t, remove)
	assert.Empty(t, save)
	format2, _, err := heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2), Workspaces: []agent.WorkspaceReport{ws(done, 2), ws(done, 1)}}, agent.ReportFormat2, off)
	require.NoError(t, err)
	assert.Equal(t, removal(agent.RemovalTaskDone, ws(done, 1)), format2, "a format-2 report of a bound folder takes no task_done either")
	runner.Protocol = agent.ProtocolMin
	_, save = beat(on, mapped, entry(ws(done, 2)))
	assert.Empty(t, save, "a protocol-2 host gets no save")
	runner.Protocol = agent.ReportFormat3

	// a complete save's folder goes on its receipt, an empty one's as empty, a cancelled one's as its repo's
	for _, s := range []struct {
		gen   int64
		state anorak_model.SaveState
	}{{3, anorak_model.SaveComplete}, {4, anorak_model.SaveEmpty}, {5, anorak_model.SaveCancelled}} {
		require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
		_, save = beat(on, mapped, entry(ws(open, s.gen)))
		require.Len(t, save, 1)
		require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, runner.ID))
		_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentSave)).Where("operation = ?", save[0].Operation).
			Update(map[string]any{"state": s.state, "checksum": "c0ffee"})
		require.NoError(t, err)
	}
	complete, empty := saveOf(ws(open, 3)), saveOf(ws(open, 4))
	remove, save = beat(on, mapped, entry(ws(open, 3)), entry(ws(open, 4)), entry(ws(open, 5)))
	assert.Equal(t, []agent.WorkspaceRemoval{
		{WorkspaceReport: ws(open, 3), Reason: agent.RemovalSaved, Operation: complete.Operation, Disposition: &agent.SaveReceipt{Operation: complete.Operation, SavedID: complete.ID, Checksum: "c0ffee"}},
		{WorkspaceReport: ws(open, 4), Reason: agent.RemovalSaved, Operation: empty.Operation, Disposition: &agent.SaveReceipt{Operation: empty.Operation, Empty: true}},
		{WorkspaceReport: ws(open, 5), Reason: agent.RemovalRepoDeleted},
	}, remove)
	assert.Empty(t, save)
	remove, _ = beat(off, mapped, entry(ws(open, 3)), entry(ws(open, 4)), entry(ws(open, 5)))
	assert.Equal(t, removal(agent.RemovalRepoDeleted, ws(open, 5)), remove, "remove saved waits for the gate")

	// transferred beats a remap: the repo's setting still names the host, which the repo can't use anymore
	runner.Level, runner.OwnerID = anorak_model.HostLevelOrg, 999
	_, save = beat(on, []agent.HostUser{{ID: 2, OSUser: "anorak-other", UID: 1002}}, entry(ws(open, 6)))
	ordered(save, ws(open, 6), agent.SaveTransferred)
	runner.Level, runner.OwnerID = anorak_model.HostLevelInstance, 0

	// the mapping, from a valid snapshot: another OS user or a resolved UID is a remap; an unresolved UID is not, and
	// unmapped is removed
	_, save = beat(on, []agent.HostUser{{ID: 2, OSUser: "anorak-other", UID: 1002}}, entry(ws(open, 7)))
	ordered(save, ws(open, 7), agent.SaveRemapped)
	_, save = beat(on, []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 2002}}, entry(ws(open, 8)))
	ordered(save, ws(open, 8), agent.SaveRemapped)
	remove, save = beat(off, []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 2002}}, entry(ws(done, 8)))
	assert.Empty(t, remove, "a remapped done task's folder, its save suppressed, takes no task_done")
	assert.Empty(t, save)
	remove, save = beat(on, []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: -1}}, entry(ws(open, 9)), entry(ws(done, 9)))
	assert.Equal(t, removal(agent.RemovalTaskDone, ws(done, 9)), remove)
	assert.Empty(t, save)
	_, save = beat(on, []agent.HostUser{{ID: 4, OSUser: "anorak-u4", UID: 1004}}, entry(ws(open, 10)))
	ordered(save, ws(open, 10), agent.SaveRemoved)

	// the mapping defers without a valid snapshot: format 2, a stale one, or one the host couldn't read
	format2, saves, err := heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(4), Workspaces: []agent.WorkspaceReport{ws(open, 11)}}, agent.ReportFormat2, on)
	require.NoError(t, err)
	assert.Empty(t, format2)
	assert.Empty(t, saves, "format 2's users say nothing about who is unmapped")
	_, save = beat(on, []agent.HostUser{{ID: 4, OSUser: "anorak-u4", UID: 1004}}, entry(ws(open, 11)))
	ordered(save, ws(open, 11), agent.SaveRemoved)
	_, saves, err = heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, UsersUnknown: true, Inventory: []agent.InventoryEntry{entry(ws(open, 16))}}, agent.ReportFormat3, on)
	require.NoError(t, err)
	assert.Empty(t, saves, "a host that couldn't read its config defers, however fresh the snapshot it keeps")
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("users_unix").NoAutoTime().Update(&anorak_model.AgentRunner{UsersUnix: 1})
	require.NoError(t, err)
	_, saves, err = heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, UsersUnknown: true, Inventory: []agent.InventoryEntry{entry(ws(open, 12))}}, agent.ReportFormat3, on)
	require.NoError(t, err)
	assert.Empty(t, saves, "a stale snapshot, kept by unknown users, defers")

	// a deleted account and lost Code write are removals, whatever the snapshot
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentHostWorkspace{HostID: runner.ID, RepoID: 1, UserID: 9999}, &anorak_model.AgentHostWorkspace{HostID: runner.ID, RepoID: 1, UserID: 4}))
	gone := agent.WorkspaceReport{Person: 9999, OSUser: "anorak-u9999", OSUID: 1999, Repo: 1, Kind: agent.WorkspaceProjectFolder, Gen: 13}
	reader := agent.WorkspaceReport{Person: 4, OSUser: "anorak-u4", OSUID: 1004, Repo: 1, Kind: agent.WorkspaceProjectFolder, Gen: 13}
	_, save = beat(on, []agent.HostUser{{ID: 9999, OSUser: "anorak-u9999", UID: 1999}, {ID: 4, OSUser: "anorak-u4", UID: 1004}}, entry(gone), entry(reader))
	require.Len(t, save, 2)
	assert.Equal(t, agent.SaveRemoved, save[0].Reason)
	assert.Equal(t, gone, save[0].Subject)
	assert.Equal(t, agent.SaveRemoved, save[1].Reason)
	assert.Equal(t, reader, save[1].Subject)

	// nothing without evidence, for an unattributed or refused mirror, or, without routing, for mirrors and quarantines
	elsewhere := ws(1, 14)
	elsewhere.Repo = 6
	unattributed := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 14}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerUnattributed}}
	mirror := entry(agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 14})
	refused := mirror
	refused.State = "refused"
	quarantine := agent.InventoryEntry{WorkspaceReport: ws(done, 15), Quarantine: "1-build-2-15", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
	remove, save = beat(on, mapped, entry(elsewhere), unattributed, refused, quarantine)
	assert.Empty(t, remove)
	assert.Empty(t, save, "a quarantined folder waits for its admin")
	_, save = beat(on, mapped, mirror)
	ordered(save, mirror.WorkspaceReport, agent.SaveMoved)
	remove, save = beat(answerRules{savedWork: true}, mapped, mirror, quarantine)
	assert.Empty(t, remove)
	assert.Empty(t, save)

	// a deleted repo's things go without a save, a quarantined folder by its full identity, before any save made
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	remove, save = beat(on, mapped, mirror, quarantine, entry(ws(open, 3)))
	assert.Equal(t, []agent.WorkspaceRemoval{
		{WorkspaceReport: mirror.WorkspaceReport, Reason: agent.RemovalRepoDeleted},
		{WorkspaceReport: quarantine.WorkspaceReport, Quarantine: "1-build-2-15", Reason: agent.RemovalRepoDeleted},
		{WorkspaceReport: ws(open, 3), Reason: agent.RemovalRepoDeleted},
	}, remove)
	assert.Empty(t, save)
	remove, _ = beat(answerRules{}, mapped, mirror, quarantine)
	assert.Empty(t, remove, "without routing, not even a deleted repo's mirror or quarantine")
}

// TestKeepsCodeWrite counts Code write as though the unit were enabled: disabling it takes nobody's access.
// TestClearedSaves saves what a host's admin cleared, reason cleared: a mirror no one could be told of as no one's, a
// quarantined folder apart from the workspace it was, each higher attempt under a new operation that replaces the last,
// and only on that save's receipt does the entry go. A clear never asks for anything else.
func TestClearedSaves(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	runner.Protocol = agent.ReportFormat3
	task := f.create()
	_, err := DispatchAgentTurn(f.ctx, runner) // the evidence that this host was given work in repo 1
	require.NoError(t, err)
	on := answerRules{savedWork: true, inventory: true}
	beat := func(rules answerRules, clears ...agent.InventoryEntry) ([]agent.WorkspaceRemoval, []agent.SaveOrder) {
		t.Helper()
		remove, save, err := heartbeatAnswer(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, UsersUnknown: true, Clears: clears}, agent.ReportFormat3, rules)
		require.NoError(t, err)
		return remove, save
	}
	cleared := func(e agent.InventoryEntry, attempt int64) agent.InventoryEntry {
		e.Clear = &agent.ClearRequest{Attempt: attempt}
		return e
	}
	saveOf := func(e agent.InventoryEntry) *anorak_model.AgentSave {
		t.Helper()
		save, has, err := anorak_model.GetAgentSaveBySubject(f.ctx, anorak_model.AgentSaveEntryKey(runner.ID, e))
		require.NoError(t, err)
		require.True(t, has)
		return save
	}

	unattributed := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 4}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerUnattributed}}
	remove, save := beat(answerRules{inventory: true}, cleared(unattributed, 0))
	assert.Empty(t, remove)
	assert.Empty(t, save, "only through the saved-work gate")
	_, save = beat(on, cleared(unattributed, 0))
	require.Len(t, save, 1)
	nobody := saveOf(unattributed)
	assert.Equal(t, agent.SaveOrder{Subject: unattributed.WorkspaceReport, Reason: agent.SaveCleared, Operation: nobody.Operation, Token: save[0].Token}, save[0])
	assert.Zero(t, nobody.UserID, "saved as no one's")
	_, save = beat(on, cleared(unattributed, 0))
	assert.Equal(t, nobody.Operation, save[0].Operation, "the same attempt asked again is the same save")

	// a higher attempt replaces the save under a new operation; a lower one, a late heartbeat's, changes nothing
	_, save = beat(on, cleared(unattributed, 1))
	again := saveOf(unattributed)
	require.Len(t, save, 1)
	assert.NotEqual(t, nobody.Operation, again.Operation)
	assert.Equal(t, again.Operation, save[0].Operation)
	old, _, err := anorak_model.GetAgentSaveByOperation(f.ctx, nobody.Operation)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SaveSuperseded, old.State)
	err = FreezeAgentSaveTasks(f.ctx, runner, old.Operation, AgentSaveToken(runner, old.Operation, time.Now()), []int64{task})
	require.ErrorIs(t, err, errSaveSuperseded, "the replaced save takes no more calls")
	_, save = beat(on, cleared(unattributed, 0))
	assert.Equal(t, again.Operation, save[0].Operation)

	// a save of no one's names at least one of the repo's tasks, and only those
	freeze := func(tasks ...int64) error {
		return FreezeAgentSaveTasks(f.ctx, runner, again.Operation, AgentSaveToken(runner, again.Operation, time.Now()), tasks)
	}
	require.ErrorContains(t, freeze(), "no one's")
	require.ErrorContains(t, freeze(task, task+1), "no one's")
	require.NoError(t, freeze(task))
	assert.True(t, taskRefsFrozen([]agent.SavedRef{{Name: "refs/anorak/saved/task-" + strconv.FormatInt(task, 10) + "/head"}, {Name: "refs/heads/main"}}, []int64{task}))
	assert.False(t, taskRefsFrozen([]agent.SavedRef{{Name: "refs/anorak/saved/task-" + strconv.FormatInt(task+1, 10) + "/head"}}, []int64{task}), "an upload naming another task's refs is refused")
	assert.False(t, taskRefsFrozen([]agent.SavedRef{{Name: "refs/anorak/saved/task-x/head"}}, []int64{task}))

	// the current save is read again under the fence, so an attempt another process made meanwhile is answered
	current, _, got, err := insertAgentSave(f.ctx, runner, cleared(unattributed, 1), anorak_model.AgentSaveEntryKey(runner.ID, unattributed), 1, agent.SaveCleared, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, again.ID, got.ID)
	assert.Same(t, current, got)

	// a first clear replaces a save the entry had, which stands for the folder as it was then
	blockedWS := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: 6}
	earlier, err := EnsureAgentSave(f.ctx, runner, blockedWS, agent.SaveRetired, nil)
	require.NoError(t, err)
	blocked := agent.InventoryEntry{WorkspaceReport: blockedWS, State: "recovery_required", Blocker: &agent.Blocker{Code: agent.BlockerUploadFailed}}
	_, save = beat(on, cleared(blocked, 0))
	require.Len(t, save, 1)
	assert.NotEqual(t, earlier.Operation, save[0].Operation)
	assert.Equal(t, agent.SaveCleared, saveOf(blocked).Reason)
	_, again2 := beat(on, cleared(blocked, 0))
	assert.Equal(t, save[0].Operation, again2[0].Operation)

	// a quarantine naming a save of another workspace replaces nothing of it
	other, err := EnsureAgentSave(f.ctx, runner, agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: 7}, agent.SaveRetired, nil)
	require.NoError(t, err)
	stray := agent.InventoryEntry{WorkspaceReport: blockedWS, Quarantine: "1-build-1-6", Operation: other.Operation, Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	_, save = beat(on, cleared(stray, 1))
	require.Len(t, save, 1)
	other, _, err = anorak_model.GetAgentSaveByOperation(f.ctx, other.Operation)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SavePending, other.State)

	// a quarantined folder is its own save, which replaces the one it carried from the workspace it was
	ws := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: task, Gen: 5}
	carried, err := EnsureAgentSave(f.ctx, runner, ws, agent.SaveRetired, nil)
	require.NoError(t, err)
	quarantine := agent.InventoryEntry{WorkspaceReport: ws, Quarantine: "1-build-1-5", Operation: carried.Operation, State: string(agent.SavePhaseDraining), Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}}
	_, save = beat(on, cleared(quarantine, 1))
	folder := saveOf(quarantine)
	require.Len(t, save, 1)
	assert.Equal(t, agent.SaveOrder{Subject: ws, Quarantine: "1-build-1-5", Reason: agent.SaveCleared, Operation: folder.Operation, Token: save[0].Token}, save[0])
	old, _, err = anorak_model.GetAgentSaveByOperation(f.ctx, carried.Operation)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SaveSuperseded, old.State, "the carried save can't stand for the folder")

	// the entry goes only on its own save's receipt
	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error {
		folder.Checksum, folder.Manifest = strings.Repeat("a", 64), savedManifest(makeSavedBundle(t))
		_, err := anorak_model.CompleteAgentSave(ctx, folder)
		return err
	}))
	remove, save = beat(on, cleared(quarantine, 1))
	assert.Equal(t, []agent.WorkspaceRemoval{{WorkspaceReport: ws, Quarantine: "1-build-1-5", Reason: agent.RemovalSaved, Operation: folder.Operation, Disposition: agentSaveReceipt(folder)}}, remove)
	assert.Empty(t, save)
	_, save = beat(on, cleared(quarantine, 2))
	require.Len(t, save, 1)
	kept, _, err := anorak_model.GetAgentSaveByOperation(f.ctx, folder.Operation)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.SaveComplete, kept.State, "a complete save replaced stays saved work")

	// nothing without evidence; a deleted repo's entry goes as its rule says, but not one of no one's
	elsewhere := unattributed
	elsewhere.Repo = 6
	remove, save = beat(on, cleared(elsewhere, 0))
	assert.Empty(t, remove)
	assert.Empty(t, save)
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	remove, save = beat(on, cleared(unattributed, 3), cleared(agent.InventoryEntry{WorkspaceReport: ws, State: "recovery_required", Blocker: &agent.Blocker{Code: agent.BlockerRecoveryRequired}}, 0))
	assert.Equal(t, []agent.WorkspaceRemoval{{WorkspaceReport: ws, Reason: agent.RemovalRepoDeleted}}, remove)
	assert.Empty(t, save)
}

// TestHeartbeatClears takes clears from a host that takes saves, says so in its answer, and drops invalid ones
// without failing the heartbeat.
func TestHeartbeatClears(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	f.create()
	_, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	mirror := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{OSUser: "anorak-u2", OSUID: -1, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 2}, State: "ready", Blocker: &agent.Blocker{Code: agent.BlockerUnattributed}, Clear: &agent.ClearRequest{}}
	caps := runnerCapabilities("claude")
	beat := func(caps *agent.Capabilities, clears ...agent.InventoryEntry) *agent.RunnerConfig {
		t.Helper()
		users := []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}}
		cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: caps, ReportFormat: agent.ReportFormat3, Users: users, Clears: clears})
		require.NoError(t, err)
		return cfg
	}
	cfg := beat(&caps, mirror)
	assert.False(t, cfg.Clears, "a host that doesn't take saves is told nothing of clears")
	assert.Empty(t, cfg.Save)
	caps.Extensions = []string{agent.ExtensionSaveIntake}
	cfg = beat(&caps, mirror)
	assert.True(t, cfg.Clears)
	require.Len(t, cfg.Save, 1)
	assert.Equal(t, agent.SaveCleared, cfg.Save[0].Reason)
	noAttempt := mirror
	noAttempt.Clear = nil
	cfg = beat(&caps, noAttempt)
	assert.True(t, cfg.Clears)
	assert.Empty(t, cfg.Save, "an invalid list is dropped, the heartbeat answered")
}

func TestKeepsCodeWrite(t *testing.T) {
	f := newAgentsFixture(t)
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	write, err := keepsCodeWrite(f.ctx, f.repo, reader)
	require.NoError(t, err)
	assert.False(t, write, "a reader of a public repo")

	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: perm.AccessModeWrite}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
	_, err = db.GetEngine(f.ctx).Where("repo_id = ? AND `type` = ?", 1, unit_model.TypeCode).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	p, err := access_model.GetIndividualUserRepoPermission(f.ctx, repo, reader)
	require.NoError(t, err)
	require.False(t, p.CanWrite(unit_model.TypeCode), "Gitea's own check says no while Code is off")
	write, err = keepsCodeWrite(f.ctx, repo, reader)
	require.NoError(t, err)
	assert.True(t, write, "a collaborator with write while Code is disabled")
	assert.False(t, repo.UnitEnabled(f.ctx, unit_model.TypeCode), "the repo itself is left as it was")
}

// TestHeartbeatSaveLimits sends the server's limits to a protocol-3 host, and, with the gate closed, neither a save nor
// task_done for a moved repo's finished task.
func TestHeartbeatSaveLimits(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	done := f.create()
	_, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	f.must(done, AgentCommand{Op: OpClose})
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
	caps := runnerCapabilities("claude")
	ws := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: done, Gen: 1}
	users := []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}}
	inventory := []agent.InventoryEntry{{WorkspaceReport: ws, State: "ready"}}
	cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: &caps, ReportFormat: agent.ReportFormat3, Users: users, Inventory: inventory})
	require.NoError(t, err)
	assert.Equal(t, saveLimits(), cfg.SaveLimits)
	assert.Empty(t, cfg.Save)
	assert.Empty(t, cfg.Remove)
	unittest.AssertNotExistsBean(t, &anorak_model.AgentSave{HostID: runner.ID})
	caps.Protocol.Max = agent.ProtocolMin
	cfg, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: &caps, Users: hostUsers(2)})
	require.NoError(t, err)
	assert.Nil(t, cfg.SaveLimits)
}

// TestHeartbeatSaveIntake answers for mirrors and quarantined folders only a protocol-3 host that says, this time, that
// it takes them; one that doesn't still gets today's removals of its plain workspaces.
func TestHeartbeatSaveIntake(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	f.create()
	_, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	ws := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}
	mirror := agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceMirror, Gen: 2}
	inventory := []agent.InventoryEntry{
		{WorkspaceReport: ws, State: "ready"},
		{WorkspaceReport: mirror, State: "ready"},
		{WorkspaceReport: ws, Quarantine: "1-build-1-1", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}},
	}
	beat := func(caps *agent.Capabilities) []agent.WorkspaceRemoval {
		t.Helper()
		users := []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}}
		cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: caps, ReportFormat: agent.ReportFormat3, Users: users, Inventory: inventory})
		require.NoError(t, err)
		return cfg.Remove
	}
	plain := []agent.WorkspaceRemoval{{WorkspaceReport: ws, Reason: agent.RemovalRepoDeleted}}
	caps := runnerCapabilities("claude")
	assert.Equal(t, plain, beat(&caps), "protocol 3 alone takes no more than today's")
	caps.Extensions = []string{agent.ExtensionSaveIntake}
	assert.Equal(t, append(plain,
		agent.WorkspaceRemoval{WorkspaceReport: mirror, Reason: agent.RemovalRepoDeleted},
		agent.WorkspaceRemoval{WorkspaceReport: ws, Quarantine: "1-build-1-1", Reason: agent.RemovalRepoDeleted},
	), beat(&caps))
	assert.Equal(t, plain, beat(nil), "said again on every heartbeat that reports capabilities")
	caps.Protocol.Max = agent.ProtocolMin
	assert.Equal(t, plain, beat(&caps), "and only at protocol 3")
}
