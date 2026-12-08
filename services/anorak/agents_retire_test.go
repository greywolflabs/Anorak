// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/audit"
	"gitea.dev/services/pubsub"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestRetireAgentHost starts a host's retirement once: the turn it holds is stopped with host_retired, a queued turn
// stays queued for the repo's next host, and from then on the host is nobody's and gets no lease, by dispatch or
// directly, and no renewal. Nothing is deleted.
func TestRetireAgentHost(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	held, queued := f.create(), f.create()
	attempt, gen, _, err := GrantLease(f.ctx, f.repo, held, runner.ID, 1)
	require.NoError(t, err)

	stale := *runner // a copy from before the retirement, as an authenticated request holds
	id, err := RetireAgentHost(f.ctx, runner)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	again, err := RetireAgentHost(f.ctx, &stale)
	require.NoError(t, err)
	assert.Equal(t, id, again, "starting it again keeps the retirement")
	host := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID})
	assert.Equal(t, anorak_model.HostRetiring, host.State)
	assert.Equal(t, id, host.RetirementID)
	assert.NotZero(t, host.RetiringUnix)

	assert.Equal(t, agent.StatusStopped, f.task(held).Status, "the turn it held is stopped")
	events, _, err := ListAgentEvents(f.ctx, f.repo, held, 0, 0)
	require.NoError(t, err)
	last := events[len(events)-1]
	assert.Equal(t, agent.KindTaskStopped, last.Kind)
	assert.JSONEq(t, `{"reason":"host_retired"}`, string(last.Data))
	assert.Equal(t, agent.StatusQueued, f.task(queued).Status, "a turn it doesn't hold stays queued")

	current, err := RepoAgentHost(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Nil(t, current, "no repo's host")
	usable, err := UsableAgentHosts(f.ctx, f.repo)
	require.NoError(t, err)
	assert.Empty(t, usable)
	require.ErrorIs(t, SetRepoAgentHost(f.ctx, f.repo, runner.ID), errHostNotUsable)
	_, err = DispatchAgentTurn(f.ctx, &stale)
	require.ErrorIs(t, err, ErrNoAgentWork, "no work for it, also through a stale copy")
	_, _, _, err = GrantLease(f.ctx, f.repo, queued, runner.ID, 1)
	assertAgentErr(t, err, "fenced")
	_, err = RenewLease(f.ctx, f.repo, held, runner.ID, attempt, gen)
	assertAgentErr(t, err, "fenced")

	host.Protocol = agent.ReportFormat3
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, runner.ID, 1, 2)) // as a dispatch before the retirement did
	ws := agent.InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 1, Kind: agent.WorkspaceProjectFolder, Gen: 1}, State: "ready"}
	_, save, err := heartbeatAnswer(f.ctx, host, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}}, Inventory: []agent.InventoryEntry{ws}}, agent.ReportFormat3, answerRules{savedWork: true, inventory: true})
	require.NoError(t, err)
	require.Len(t, save, 1, "everything a retiring host holds is saved, its person still mapped and writing")
	assert.Equal(t, agent.SaveRetired, save[0].Reason)

	for _, bean := range []any{&anorak_model.AgentConnection{RunnerID: runner.ID}, &anorak_model.AgentHostUser{HostID: runner.ID}} {
		unittest.AssertExistsAndLoadBean(t, bean)
	}
	setting, err := anorak_model.GetAgentRepoSetting(f.ctx, f.repo.ID)
	require.NoError(t, err)
	assert.Equal(t, runner.ID, setting.HostID, "the repo's setting still names it, for what the host holds")
}

// TestRetiringHostRenewal refuses a renewal of a lease a retiring host still holds, in the renewal's own update too:
// the check before it may have passed while the host was still active.
func TestRetiringHostRenewal(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	attempt, gen, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	t.Cleanup(func() { beforeRenewUpdate = nil })
	beforeRenewUpdate = func() {
		_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("state").Update(&anorak_model.AgentRunner{State: anorak_model.HostRetiring})
		require.NoError(t, err)
	}
	_, err = RenewLease(f.ctx, f.repo, index, runner.ID, attempt, gen)
	assertAgentErr(t, err, "fenced")
}

// TestDirectGrantWaitsForRetirement takes the runner's lock for a direct grant, as dispatch does, so it can't land in a
// repo a retirement holding that lock never scanned.
func TestDirectGrantWaitsForRetirement(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	release, err := globallock.Lock(f.ctx, runnerLockKey(runner.ID))
	require.NoError(t, err)
	granted := make(chan error, 1)
	go func() {
		_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
		granted <- err
	}()
	select {
	case <-granted:
		t.Fatal("the grant didn't wait for the runner's lock")
	case <-time.After(200 * time.Millisecond):
	}
	release()
	require.NoError(t, <-granted)
}

// TestRetirementStopOutlivesExpiry keeps a retirement's stop when the lease expires around it, its expiry begun before
// the retirement and finished before the stop is written: the turn is stopped host_retired, not failed for a third
// lost lease.
func TestRetirementStopOutlivesExpiry(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	expire := func() {
		t.Helper()
		lease, has, err := anorak_model.GetAgentLease(f.ctx, f.task(index).ID)
		require.NoError(t, err)
		require.True(t, has)
		lease.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
		_, err = db.GetEngine(f.ctx).ID(lease.ID).Cols("expires_at").Update(lease)
		require.NoError(t, err)
		require.NoError(t, ExpireLease(f.ctx, f.repo, lease))
	}
	for range 2 { // two lost leases: a third would fail the turn
		_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
		require.NoError(t, err)
		expire()
		require.Equal(t, agent.StatusQueued, f.task(index).Status)
	}
	_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	lease, _, err := anorak_model.GetAgentLease(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	lease.State, lease.ExpiresAt = anorak_model.LeaseExpiring, time.Now().Add(-time.Second).UnixMilli() // expiry began, its lease.lost not written yet
	_, err = db.GetEngine(f.ctx).ID(lease.ID).Cols("state", "expires_at").Update(lease)
	require.NoError(t, err)
	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error { // the retirement's commit, before its stop is written
		_, err := anorak_model.MarkAgentHostRetiring(ctx, runner.ID, "r-1")
		return err
	}))
	require.NoError(t, ExpireLease(f.ctx, f.repo, lease))
	task := f.task(index)
	assert.Equal(t, agent.StatusStopped, task.Status)
	assert.Empty(t, task.PendingStop)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"host_retired"}`, string(events[len(events)-1].Data))
}

// TestForgetAgentHost forgets only a retiring host, under the retirement it shows: at once it goes with its people and
// evidence, saves of its work not uploaded yet are cancelled while completed ones stay, and no lease of it is left.
func TestForgetAgentHost(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	held := f.create()
	_, _, _, err := GrantLease(f.ctx, f.repo, held, runner.ID, 1)
	require.NoError(t, err)
	assertAgentErr(t, ForgetAgentHost(f.ctx, runner, "01a1eb52-d2a5-71c2-82d5-86848515dcf0"), "not_retiring")

	id, err := RetireAgentHost(f.ctx, runner)
	require.NoError(t, err)
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, runner.ID, 1, 2))
	save := func(op string, state anorak_model.SaveState, gen int64) *anorak_model.AgentSave {
		s := &anorak_model.AgentSave{
			Operation: op, SubjectKey: op, OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, HostID: runner.ID, UserID: 2, OSUser: "anorak-u2", OSUID: 1002,
			Kind: agent.WorkspaceProjectFolder, Gen: gen, Reason: agent.SaveRetired, State: state, Tasks: []int64{held},
		}
		require.NoError(t, db.Insert(f.ctx, s))
		return s
	}
	broker := &hintBroker{Broker: pubsub.NewMemoryBroker()}
	defer test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker)()
	pending := save("01a1eb52-d2a5-71c2-82d5-86848515dcf1", anorak_model.SavePending, 1)
	complete := save("01a1eb52-d2a5-71c2-82d5-86848515dcf2", anorak_model.SaveComplete, 2)

	assertAgentErr(t, ForgetAgentHost(f.ctx, runner, "01a1eb52-d2a5-71c2-82d5-86848515dcf3"), "retirement_conflict")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID})
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	require.NoError(t, ForgetAgentHost(audit.WithDoer(f.ctx, doer), runner, id))
	var events []*audit_model.Event
	require.NoError(t, db.GetEngine(f.ctx).Where(builder.Like{"action", "anorak:agenthost:forget"}).Find(&events))
	require.Len(t, events, 1, "who forgot it is in the audit log")
	assert.Equal(t, doer.ID, events[0].ActorID)
	assert.Contains(t, events[0].Message, id)
	for _, gone := range []any{&anorak_model.AgentRunner{ID: runner.ID}, &anorak_model.AgentHostRetirement{HostID: runner.ID}, &anorak_model.AgentHostUser{HostID: runner.ID}, &anorak_model.AgentHostWorkspace{HostID: runner.ID}} {
		unittest.AssertNotExistsBean(t, gone)
	}
	assert.Equal(t, anorak_model.SaveCancelled, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: pending.ID}).State, "its work not uploaded is given up")
	assert.Contains(t, broker.take(), AgentTaskTopic(f.repo.ID, held), "the task's banner goes")
	assert.Equal(t, anorak_model.SaveComplete, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentSave{ID: complete.ID}).State, "saved work outlives it")
	unittest.AssertNotExistsBean(t, &anorak_model.AgentLease{RunnerID: runner.ID, State: anorak_model.LeaseActive})
	assert.Equal(t, agent.StatusStopped, f.task(held).Status, "the turn it held stays stopped with its retirement's stop")
	assertAgentErr(t, ForgetAgentHost(f.ctx, runner, id), "not_found")
}

// TestForgetKeepsAStrongerStop writes the stop a forgotten host's turn was already due, such as a transfer's a crash
// left unwritten, never a lost lease in its place.
func TestForgetKeepsAStrongerStop(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	held := f.create()
	_, _, _, err := GrantLease(f.ctx, f.repo, held, runner.ID, 1)
	require.NoError(t, err)
	require.NoError(t, anorak_model.MarkAgentPendingStops(f.ctx, f.repo.ID, "transferred")) // its stop not written yet
	id, err := RetireAgentHost(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, f.task(held).Status.IsActive(), "the retirement keeps the transfer's reason")
	require.NoError(t, ForgetAgentHost(f.ctx, runner, id))
	assert.Equal(t, agent.StatusStopped, f.task(held).Status)
	events, _, err := ListAgentEvents(f.ctx, f.repo, held, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"transferred"}`, string(events[len(events)-1].Data))
}

// TestForgottenHostTurnsEndWhileAgentsOff ends, also while agents are off, the turns of a host that went before they
// were ended, as a crash right after forgetting it leaves them.
func TestForgottenHostTurnsEndWhileAgentsOff(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	held := f.create()
	_, _, _, err := GrantLease(f.ctx, f.repo, held, runner.ID, 1)
	require.NoError(t, err)
	_, err = anorak_model.MarkAgentHostRetiring(f.ctx, runner.ID, "01a1eb52-d2a5-71c2-82d5-86848515dcf4") // its stop not written yet
	require.NoError(t, err)
	require.NoError(t, anorak_model.DeleteAgentHosts(f.ctx, builder.Eq{"id": runner.ID}))
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	require.NoError(t, endForgottenHostTurns(f.ctx))
	assert.Equal(t, agent.StatusStopped, f.task(held).Status)
	events, _, err := ListAgentEvents(f.ctx, f.repo, held, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"host_retired"}`, string(events[len(events)-1].Data))
	unittest.AssertNotExistsBean(t, &anorak_model.AgentLease{RunnerID: runner.ID, State: anorak_model.LeaseActive})
}

// TestExpireLeaseWritesADueStop writes the stop a turn is due when its lease ends, also through lease expiry racing a
// forget, never a lost lease in its place; a deleted driver's stop only while the driver is gone.
func TestExpireLeaseWritesADueStop(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	transferred, stale := f.create(), f.create()
	for _, index := range []int64{transferred, stale} {
		_, _, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
		require.NoError(t, err)
	}
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, &anorak_model.AgentTask{ID: f.task(transferred).ID, PendingStop: "transferred"}, "pending_stop"))
	require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, &anorak_model.AgentTask{ID: f.task(stale).ID, PendingStop: "driver_deleted"}, "pending_stop")) // its driver still exists
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentLease)).Where("runner_id = ?", runner.ID).Update(map[string]any{"state": anorak_model.LeaseExpiring})
	require.NoError(t, err)
	for _, index := range []int64{transferred, stale} {
		lease, has, err := anorak_model.GetAgentLease(f.ctx, f.task(index).ID)
		require.NoError(t, err)
		require.True(t, has)
		require.NoError(t, ExpireLease(f.ctx, f.repo, lease))
	}
	assert.Equal(t, agent.StatusStopped, f.task(transferred).Status)
	events, _, err := ListAgentEvents(f.ctx, f.repo, transferred, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"transferred"}`, string(events[len(events)-1].Data))
	events, _, err = ListAgentEvents(f.ctx, f.repo, stale, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, agent.KindLeaseLost, events[len(events)-1].Kind, "a stale deleted driver's stop isn't due")
}

// TestRetiringHostTurnsStopWhileAgentsOff writes, also while agents are off, the stop of a turn its host's retirement
// marked inside its organization's deletion, which nothing else writes then.
func TestRetiringHostTurnsStopWhileAgentsOff(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	held := f.create()
	_, _, _, err := GrantLease(f.ctx, f.repo, held, runner.ID, 1)
	require.NoError(t, err)
	require.NoError(t, anorak_model.RetireAgentHostsInTx(f.ctx, builder.Eq{"id": runner.ID}))
	require.True(t, f.task(held).Status.IsActive(), "marked, not written")
	again, err := anorak_model.MarkAgentHostRetiring(f.ctx, runner.ID, "01a1eb52-d2a5-71c2-82d5-86848515dcf8")
	require.NoError(t, err)
	assert.Equal(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID}).RetirementID, again, "a second retirement keeps the first")
	_, err = anorak_model.MarkAgentHostRetiring(f.ctx, 999999, "01a1eb52-d2a5-71c2-82d5-86848515dcf7")
	require.ErrorIs(t, err, anorak_model.ErrAgentHostGone, "a host finished or forgotten meanwhile")
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	require.NoError(t, endForgottenHostTurns(f.ctx))
	assert.Equal(t, agent.StatusStopped, f.task(held).Status)
	events, _, err := ListAgentEvents(f.ctx, f.repo, held, 0, 0)
	require.NoError(t, err)
	assert.JSONEq(t, `{"reason":"host_retired"}`, string(events[len(events)-1].Data))
}

// TestRetireGoneHost answers a removal of a host that finished or was forgotten since the caller read it as not found.
func TestRetireGoneHost(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	require.NoError(t, anorak_model.DeleteAgentHosts(f.ctx, builder.Eq{"id": runner.ID}))
	_, err := RetireAgentHost(f.ctx, runner)
	assertAgentErr(t, err, "not_found")
}
