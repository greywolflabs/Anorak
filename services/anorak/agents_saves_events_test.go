// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentSaveNotifications writes workspace.saved once to each task a complete save's manifest names, a stopped one
// too and changing no status, whatever retries it, and lists a task's saves still pending.
func TestAgentSaveNotifications(t *testing.T) {
	f := newAgentsFixture(t)
	queued, stopped := f.create(), f.create()
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, &anorak_model.AgentTask{ID: f.task(stopped).ID, PendingStop: "admin"}, "pending_stop"))
	require.NoError(t, writePendingStop(f.ctx, f.repo, stopped))
	require.Equal(t, agent.StatusStopped, f.task(stopped).Status)

	save := func(op string, state anorak_model.SaveState, tasks []int64) *anorak_model.AgentSave {
		s := &anorak_model.AgentSave{
			Operation: op, SubjectKey: op, OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: 1, UserID: 2, OSUser: "anorak-u2", OSUID: 1002,
			Kind: agent.WorkspaceProjectFolder, Gen: 1, Reason: agent.SaveRetired, State: state, Tasks: tasks,
		}
		if state == anorak_model.SaveComplete {
			s.Manifest = &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceProjectFolder, Tasks: tasks}
		}
		require.NoError(t, db.Insert(f.ctx, s))
		return s
	}
	done := save("01a1eb52-d2a5-71c2-82d5-86848515dce1", anorak_model.SaveComplete, []int64{queued, stopped, 999})
	saved := func(index int64) []agent.Envelope {
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		var out []agent.Envelope
		for _, e := range events {
			if e.Kind == agent.KindWorkspaceSaved {
				out = append(out, e)
			}
		}
		return out
	}

	notifyAgentSaves(f.ctx, 0)
	assert.NotZero(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: done.ID}).NotifiedUnix)
	for _, index := range []int64{queued, stopped} {
		got := saved(index)
		require.Len(t, got, 1, "task %d", index)
		assert.JSONEq(t, `{"saved_id":`+strconv.FormatInt(done.ID, 10)+`,"reason":"retired"}`, string(got[0].Data))
		assert.Equal(t, agent.ActorSystem, got[0].Actor.Type)
	}
	assert.Equal(t, agent.StatusQueued, f.task(queued).Status, "it changes no status")
	assert.Equal(t, agent.StatusStopped, f.task(stopped).Status)

	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentSave)).ID(done.ID).Update(map[string]any{"notified_unix": 0}) // as a crash before the mark
	require.NoError(t, err)
	notifyAgentSaves(f.ctx, f.repo.ID)
	assert.Len(t, saved(queued), 1, "never twice")
	assert.Len(t, saved(stopped), 1)

	waiting := save("01a1eb52-d2a5-71c2-82d5-86848515dce2", anorak_model.SavePending, []int64{queued})
	pending, err := PendingAgentSaves(f.ctx, f.repo)
	require.NoError(t, err)
	require.Len(t, pending[queued], 1)
	assert.Equal(t, waiting.Operation, pending[queued][0].Operation)
	assert.Empty(t, pending[stopped], "a complete save isn't pending")
}

// TestWorkspaceSavedOnlyFromTheSystem refuses a workspace.saved a user or a turn wrote, or one naming no save, as damage.
func TestWorkspaceSavedOnlyFromTheSystem(t *testing.T) {
	task := &anorak_model.AgentTask{Status: agent.StatusQueued}
	event := func(actor agent.ActorType, turn, data string) *agent.Envelope {
		return &agent.Envelope{V: agent.EnvelopeVersion, Kind: agent.KindWorkspaceSaved, Task: 1, Seq: 2, Time: time.Now(), Actor: agent.Actor{Type: actor, UserID: 2}, Turn: turn, Data: []byte(data)}
	}
	require.NoError(t, applyEventState(task, event(agent.ActorSystem, "", `{"saved_id":7,"reason":"retired"}`)))
	for name, e := range map[string]*agent.Envelope{
		"a user":    event(agent.ActorUser, "", `{"saved_id":7,"reason":"retired"}`),
		"a turn":    event(agent.ActorSystem, "01a1eb52-d2a5-71c2-82d5-86848515dce3", `{"saved_id":7,"reason":"retired"}`),
		"no save":   event(agent.ActorSystem, "", `{"saved_id":0,"reason":"retired"}`),
		"no reason": event(agent.ActorSystem, "", `{"saved_id":7,"reason":"whim"}`),
	} {
		require.ErrorIs(t, applyEventState(task, e), agent.ErrDamaged, name)
	}
}

// TestDispatchNotesSavedWorkFirst writes the workspace.saved a task is owed in the grant of its next turn, before its
// attempt.started, however many other saves wait, so that turn's conversation holds it; a direct grant too.
func TestDispatchNotesSavedWorkFirst(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	for i := range 101 { // older saves for nobody, ahead of it in any bounded scan
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSave{
			Operation: newAgentID(), SubjectKey: "other-" + strconv.Itoa(i), OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: 1, UserID: 2,
			OSUser: "anorak-u2", OSUID: 1002, Kind: agent.WorkspaceProjectFolder, Gen: int64(i + 1), Reason: agent.SaveRetired, State: anorak_model.SaveComplete,
			Manifest: &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceProjectFolder},
		}))
	}
	owed := &anorak_model.AgentSave{
		Operation: newAgentID(), SubjectKey: "owed", OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: 1, UserID: 2, OSUser: "anorak-u2", OSUID: 1002,
		Kind: agent.WorkspaceProjectFolder, Gen: 500, Reason: agent.SaveRetired, State: anorak_model.SaveComplete,
		Manifest: &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceProjectFolder, Tasks: []int64{index}},
	}
	require.NoError(t, db.Insert(f.ctx, owed))

	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.Equal(t, index, lease.Task)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	var saved, started int64
	for _, e := range events {
		switch e.Kind {
		case agent.KindWorkspaceSaved:
			saved = e.Seq
		case agent.KindAttemptStarted:
			started = e.Seq
		}
	}
	require.NotZero(t, saved, "written before the turn")
	assert.Less(t, saved, started, "so the turn's conversation holds it")
}

// TestGrantNotesSavedWorkFirst writes, in a direct grant too, the workspace.saved the task is owed before its
// attempt.started, in the same write.
func TestGrantNotesSavedWorkFirst(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSave{
		Operation: newAgentID(), SubjectKey: "owed", OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: 1, UserID: 2, OSUser: "anorak-u2", OSUID: 1002,
		Kind: agent.WorkspaceProjectFolder, Gen: 1, Reason: agent.SaveRetired, State: anorak_model.SaveComplete,
		Manifest: &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceProjectFolder, Tasks: []int64{index}},
	}))
	_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(events), 2)
	assert.Equal(t, agent.KindWorkspaceSaved, events[len(events)-2].Kind)
	assert.Equal(t, agent.KindAttemptStarted, events[len(events)-1].Kind)
}

// TestGrantDrainsALongSavedWorkBacklog writes a backlog of more workspace.saved events than one batch holds in commits
// of their own before the grant, which then fits, so the turn still starts and its conversation holds them all.
func TestGrantDrainsALongSavedWorkBacklog(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	const owed = journal.MaxBatchEvents + 10
	for i := range owed {
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentSave{
			Operation: newAgentID(), SubjectKey: "owed-" + strconv.Itoa(i), OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: 1, UserID: 2,
			OSUser: "anorak-u2", OSUID: 1002, Kind: agent.WorkspaceProjectFolder, Gen: int64(i + 1), Reason: agent.SaveRetired, State: anorak_model.SaveComplete,
			Manifest: &agent.SaveManifest{Version: 1, Kind: agent.WorkspaceProjectFolder, Tasks: []int64{index}},
		}))
	}
	_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	saved, last, after := 0, agent.Kind(""), int64(0)
	for {
		events, next, err := ListAgentEvents(f.ctx, f.repo, index, after, 0)
		require.NoError(t, err)
		for _, e := range events {
			if e.Kind == agent.KindWorkspaceSaved {
				saved++
			}
			last = e.Kind
		}
		if next == 0 {
			break
		}
		after = next
	}
	assert.Equal(t, owed, saved)
	assert.Equal(t, agent.KindAttemptStarted, last)
}
