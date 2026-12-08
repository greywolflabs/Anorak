// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// approvedTask is a task whose plan was approved, so its build turn waits to be dispatched.
func approvedTask(t *testing.T, f *agentsFixture) *anorak_model.AgentTask {
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	revision := newAgentID()
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "plan"}),
		runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{PlanRevision: revision}),
	})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	task = f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA) // the push through the hooks needs a server, see TestAnorakTaskBranch
	return task
}

func setBranch(t *testing.T, f *agentsFixture, branch, target string) {
	if target == "" {
		require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments("refs/heads/"+branch).WithRepo(f.repo).Run(f.ctx))
		return
	}
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/"+branch, target).WithRepo(f.repo).Run(f.ctx))
}

func TestAgentTaskBranch(t *testing.T) {
	f := newAgentsFixture(t)
	task := approvedTask(t, f)
	assert.Equal(t, "65f1bf27bc3bf70f64657658635e66094edbcb4d", task.BranchSHA)

	t.Run("a branch someone moved before the first build attempt", func(t *testing.T) {
		setBranch(t, f, task.Branch, "985f0301dba5e7b34be866819cd15ad3d8f508ee") // branch2's head
		_, _, _, err := GrantLease(f.ctx, f.repo, task.Index, 1, 1)
		assertAgentErr(t, err, "branch_conflict")
		assert.Equal(t, agent.StatusFailed, f.task(task.Index).Status)
		setBranch(t, f, task.Branch, task.BranchSHA)
		f.must(task.Index, AgentCommand{Op: OpResume, AfterSeq: f.task(task.Index).HeadSeq})
	})

	attempt, gen, _, err := GrantLease(f.ctx, f.repo, task.Index, 1, 1)
	require.NoError(t, err, "the first build attempt starts from branch_sha")
	row := attemptRow(t, f, attempt)
	assert.Equal(t, task.BranchSHA, row.BaseSHA)

	t.Run("after the first build attempt", func(t *testing.T) {
		_, err := IngestRunnerBatch(f.ctx, f.repo, task.Index, 1, attempt, gen, []RunnerEvent{
			runnerEvent(agent.KindTurnFailed, f.task(task.Index).TurnID, agent.TurnFailed{Reason: "crash"}),
		})
		require.NoError(t, err)
		f.must(task.Index, AgentCommand{Op: OpResume, AfterSeq: f.task(task.Index).HeadSeq})
		setBranch(t, f, task.Branch, "985f0301dba5e7b34be866819cd15ad3d8f508ee")
		attempt2, _, _, err := GrantLease(f.ctx, f.repo, task.Index, 1, 1)
		require.NoError(t, err, "any head is adopted, such as a push from a crashed attempt")
		assert.Equal(t, "985f0301dba5e7b34be866819cd15ad3d8f508ee", attemptRow(t, f, attempt2).BaseSHA)

		f.must(task.Index, AgentCommand{Op: OpStop})
		f.must(task.Index, AgentCommand{Op: OpResume, AfterSeq: f.task(task.Index).HeadSeq})
		setBranch(t, f, task.Branch, "")
		require.NoError(t, ensureTaskBranch(f.ctx, f.repo, task.Index))
		head, err := taskBranchHead(f.ctx, f.repo, task.Branch)
		require.NoError(t, err)
		assert.Empty(t, head, "never recreated at an older commit")
		_, _, _, err = GrantLease(f.ctx, f.repo, task.Index, 1, 1)
		assertAgentErr(t, err, "branch_missing")
	})
}

func attemptRow(t *testing.T, f *agentsFixture, attemptID string) *anorak_model.AgentAttempt {
	a, has, err := dbGetAttempt(f, attemptID)
	require.NoError(t, err)
	require.True(t, has)
	return a
}

func TestAgentArchiveStopsTasks(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	require.NoError(t, repo_service.SetArchiveRepoState(f.ctx, f.repo, true))
	assert.Equal(t, "archived", f.task(index).PendingStop)
	_, err := RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
	assertAgentErr(t, err, "fenced") // fenced at once, before the stop is written

	require.NoError(t, ReconcileAgents(f.ctx))
	task := f.task(index)
	assert.Equal(t, agent.StatusStopped, task.Status)
	assert.Empty(t, task.PendingStop)
	require.NoError(t, repo_service.SetArchiveRepoState(f.ctx, f.repo, false))
}

func dbGetAttempt(f *agentsFixture, attemptID string) (*anorak_model.AgentAttempt, bool, error) {
	return db.Get[anorak_model.AgentAttempt](f.ctx, builder.Eq{"attempt_id": attemptID})
}

// writeTurnUnprojected appends a resume to a stopped task's journal the way a write that crashed before its projection
// leaves it: the journal has a queued turn, the database still says stopped.
func writeTurnUnprojected(t *testing.T, f *agentsFixture, repo *repo_model.Repository, index int64) {
	task, has, err := anorak_model.GetAgentTask(f.ctx, repo.ID, index)
	require.NoError(t, err)
	require.True(t, has)
	require.Equal(t, agent.StatusStopped, task.Status)
	turn := newAgentID()
	resumed := agent.Envelope{V: 1, ID: newAgentID(), Task: index, Seq: task.HeadSeq + 1, Time: agentNow(), Kind: agent.KindTaskResumed, Turn: turn, Actor: agent.Actor{Type: agent.ActorUser, UserID: 2}, Data: json.Value(`{}`)}
	started := agent.Envelope{V: 1, ID: newAgentID(), Task: index, Seq: task.HeadSeq + 2, Time: agentNow(), Kind: agent.KindTurnStarted, Turn: turn, Actor: agent.Actor{Type: agent.ActorSystem}}
	started.Data, _ = json.Marshal(agent.TurnStarted{Mode: agent.PhasePlan})
	next := *task
	require.NoError(t, applyEventState(&next, &resumed))
	require.NoError(t, applyEventState(&next, &started))
	_, err = journal.Append(f.ctx, repo.AgentsStorageRepo(), git.Sha1ObjectFormat, task.HeadCommit, []agent.Envelope{resumed, started}, metaOf(&next), agentSig())
	require.NoError(t, err)
}

func TestAgentFenceSeesWrittenTurns(t *testing.T) {
	f := newAgentsFixture(t)

	index := f.create()
	f.must(index, AgentCommand{Op: OpStop})
	writeTurnUnprojected(t, f, f.repo, index)
	require.NoError(t, repo_service.SetArchiveRepoState(f.ctx, f.repo, true))
	task := f.task(index)
	assert.Equal(t, agent.StatusQueued, task.Status, "the fence caught the task up first")
	assert.Equal(t, "archived", task.PendingStop)
	require.NoError(t, repo_service.SetArchiveRepoState(f.ctx, f.repo, false))
}

// TestAgentTransferFence is the one test that transfers org3/repo3 (to user1, repo_transfer.yml id=1), since a
// transfer moves the repo's git directory for every later test.
func TestAgentTransferFence(t *testing.T) {
	f := newAgentsFixture(t)
	repo3 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	require.NoError(t, db.Insert(f.ctx, &repo_model.RepoUnit{RepoID: 3, Type: unit_model.TypeAgents}))
	require.NoError(t, SetRepoAgentHost(f.ctx, repo3, fixtureRunner(t, f).ID))
	perm3, err := access_model.GetDoerRepoPermission(f.ctx, repo3, f.user)
	require.NoError(t, err)
	created, err := RunAgentCommand(f.ctx, f.user, perm3, repo3, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "T", BaseBranch: "master", Engine: "claude"})
	require.NoError(t, err)
	_, err = RunAgentCommand(f.ctx, f.user, perm3, repo3, created.Index, AgentCommand{Op: OpStop, IdempotencyKey: newAgentID()})
	require.NoError(t, err)
	writeTurnUnprojected(t, f, repo3, created.Index)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{OwnerID: 3, RepoID: 3, Index: 50, Phase: agent.PhasePlan, Status: agent.StatusIdle}))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{OwnerID: 3, RepoID: 3, Index: 51, Phase: agent.PhaseBuild, Status: agent.StatusRunning}))

	// a write holds the agent lock: the transfer waits for it before opening any transaction, so the holder can
	// still commit, and nothing of the transfer is visible until the lock is released
	release, err := globallock.Lock(f.ctx, anorak_model.AgentRepoLockKey(3))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		done <- repo_service.AcceptTransferOwnership(f.ctx, repo3, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}))
	}()
	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error {
		return db.Insert(ctx, &anorak_model.AgentTask{OwnerID: 3, RepoID: 3, Index: 52, Phase: agent.PhasePlan, Status: agent.StatusIdle})
	}))
	assert.EqualValues(t, 3, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}).OwnerID)
	release()
	require.NoError(t, <-done)
	moved := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: 3, Index: created.Index, OwnerID: 1})
	assert.Equal(t, agent.StatusQueued, moved.Status, "the fence caught the task up first")
	assert.Equal(t, "transferred", moved.PendingStop)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: 3, Index: 51, PendingStop: "transferred"})
	idle := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{RepoID: 3, Index: 50, OwnerID: 1})
	assert.Empty(t, idle.PendingStop, "a waiting task has nothing to stop")
}

func TestAgentBranchCreatorWaitsForDispatch(t *testing.T) {
	f := newAgentsFixture(t)
	task := approvedTask(t, f)
	release, err := globallock.Lock(f.ctx, anorak_model.AgentRepoLockKey(f.repo.ID))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- ensureTaskBranch(f.ctx, f.repo, task.Index) }()
	// while the creator waits: the first build attempt starts, then the branch is deleted
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentAttempt{RepoID: f.repo.ID, TaskID: task.ID, TurnID: task.TurnID, AttemptID: newAgentID(), Gen: 9}))
	setBranch(t, f, task.Branch, "")
	release()
	require.NoError(t, <-done)
	head, err := taskBranchHead(f.ctx, f.repo, task.Branch)
	require.NoError(t, err)
	assert.Empty(t, head, "a creator that waited sees the build attempt and recreates nothing")
}
