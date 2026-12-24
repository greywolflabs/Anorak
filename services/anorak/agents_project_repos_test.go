// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	repoSHA1 = "1111111111111111111111111111111111111111"
	repoSHA2 = "2222222222222222222222222222222222222222"
	repoSHA3 = "3333333333333333333333333333333333333333"
)

// writeRaw appends events as the server would, for kinds no command writes yet.
func (f *agentsFixture) writeRaw(index int64, events ...agent.Envelope) error {
	_, err := appendAgentTask(f.ctx, f.repo, index, func(*anorak_model.AgentTask) (*writePlan, error) {
		return &writePlan{events: events}, nil
	})
	return err
}

func repoEvent(kind agent.Kind, actor agent.Actor, data any) agent.Envelope {
	b, _ := json.Marshal(data)
	return agent.Envelope{Kind: kind, Actor: actor, Data: b}
}

var (
	repoUser   = agent.Actor{Type: agent.ActorUser, UserID: 2}
	repoSystem = agent.Actor{Type: agent.ActorSystem}
)

func addedRepo(id int64, name string) agent.RepoAdded {
	return agent.RepoAdded{RepoID: id, FullName: name, Folder: agent.AddedRepoFolder(name), BaseBranch: "main", BaseSHA: repoSHA1, AddedBy: agent.AddedByPerson}
}

// taskRepoRows are the task's rows without their IDs, which a rebuild gives anew.
func taskRepoRows(t *testing.T, f *agentsFixture, index int64) []anorak_model.AgentTaskRepo {
	rows, err := anorak_model.ListAgentTaskRepos(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	out := make([]anorak_model.AgentTaskRepo, len(rows))
	for i, r := range rows {
		out[i], out[i].ID, out[i].TaskID = *r, 0, 0
	}
	return out
}

// TestAgentAddedReposReplay writes every added-repo kind and rebuilds the rows from the journal alone.
func TestAgentAddedReposReplay(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, f.task(index).TurnID, agent.TurnCompleted{})})
	require.NoError(t, err)

	billing, web := addedRepo(3, "user2/billing"), addedRepo(4, "user2/web")
	web.AddedBy = agent.AddedByAgent
	require.NoError(t, f.writeRaw(index,
		repoEvent(agent.KindRepoAdded, repoUser, billing),
		repoEvent(agent.KindRepoAdded, repoSystem, web),
	))
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoRemoved, repoUser, agent.RepoRemoved{RepoID: 4})))
	web.AddedBy, web.PublicName = agent.AddedByPerson, "17-add-refunds"
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, web)))
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindMergeOrdered, repoUser, agent.MergeOrdered{Repos: []int64{4, f.repo.ID, 3}})))
	rows := taskRepoRows(t, f, index)
	require.Len(t, rows, 2)
	assert.Equal(t, []int{-1, 1}, []int{rows[0].Position, rows[1].Position}, "web before home, billing after it")
	assert.Equal(t, []string{"", ""}, []string{rows[0].Branch, rows[1].Branch}, "no branches before the home branch")
	assert.False(t, rows[0].Removed, "added again")

	task := f.task(index)
	prev, _, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	turnStarted := repoEvent(agent.KindTurnStarted, repoSystem, agent.TurnStarted{Mode: agent.PhaseBuild, Identity: prev.Identity})
	turnStarted.Turn = newAgentID()
	require.NoError(t, f.writeRaw(index, startsTurn(repoEvent(agent.KindMessageUser, repoUser, agent.MessageUser{
		Text: "build it", Mode: agent.PhaseBuild, Branch: "task/1-add-dark-mode", BranchSHA: "65f1bf27bc3bf70f64657658635e66094edbcb4d",
		RepoBranches: map[int64]agent.RepoBranch{3: {Branch: "repo1/task/1-add-dark-mode", BranchSHA: repoSHA1}, 4: {Branch: "task/17-add-refunds", BranchSHA: repoSHA1}},
	}), turnStarted)...))
	assert.Equal(t, task.HeadSeq+2, f.task(index).HeadSeq)
	started := time.Date(2026, 12, 13, 10, 0, 0, 250_000_000, time.UTC)
	require.NoError(t, f.writeRaw(index,
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: 3, Started: started}),
		repoEvent(agent.KindRepoBranchMade, repoSystem, agent.RepoBranchMade{RepoID: 3, SHA: repoSHA1}),
		repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: 4, Started: started}),
		repoEvent(agent.KindRepoUsed, repoSystem, agent.RepoUsed{RepoID: 3, BaseSHA: repoSHA1}),
	))

	task = f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA)
	defer setBranch(t, f, task.Branch, "")
	defer test.MockVariableValue(&taskReposGrant, func(context.Context, *repo_model.Repository, *anorak_model.AgentTask, int64) error { return nil })() // its repos are names alone
	defer test.MockVariableValue(&grantRepos, func(context.Context, *anorak_model.AgentTask, *anorak_model.AgentTurn) ([]agent.AttemptRepo, []agent.Envelope, error) {
		return []agent.AttemptRepo{{RepoID: 3, Folder: ".anorak-repos/user2/billing", BaseBranch: "main", Branch: "repo1/task/1-add-dark-mode", BaseSHA: repoSHA1, AddedSeq: 5}}, nil, nil
	})()
	attempt, gen = f.lease(index)
	checkpoint := func(repos map[int64]agent.RepoCheckpoint) error {
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{SHA: task.BranchSHA, Branch: task.Branch, Repos: repos})})
		return err
	}
	require.NoError(t, checkpoint(map[int64]agent.RepoCheckpoint{4: {SHA: repoSHA2, AddedSeq: 8}}), "web isn't the attempt's: it moves nothing")
	assert.Empty(t, f.taskRepo(index, 4).CheckpointSHA)
	assertAgentErr(t, checkpoint(map[int64]agent.RepoCheckpoint{5: {SHA: repoSHA2}}), "invalid") // repo 5 isn't the task's
	require.NoError(t, checkpoint(map[int64]agent.RepoCheckpoint{3: {SHA: repoSHA2, Adopted: true, AddedSeq: 5}}))
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{})})
	require.NoError(t, err)

	run, rest := newAgentID(), newAgentID()
	homePin := agent.MergePR{PRID: 10, Index: 1, Head: task.BranchSHA, Base: "master"}
	require.NoError(t, f.writeRaw(index,
		repoEvent(agent.KindRepoPROpened, repoUser, agent.RepoPROpened{RepoID: 3, Index: 5}),
		repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: run, Order: []int64{f.repo.ID, 3}, By: 2, PRs: map[int64]agent.MergePR{
			f.repo.ID: homePin, 3: {PRID: 11, Index: 5, Head: repoSHA2, Base: "main"},
		}}),
		repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: 3, Index: 5, SHA: repoSHA3, Run: run}),
		repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: f.repo.ID, Index: 1, SHA: repoSHA3, Run: run}),
		repoEvent(agent.KindMergeAllFinished, repoSystem, agent.MergeAllFinished{Run: run}),
		repoEvent(agent.KindMergeOrdered, repoSystem, agent.MergeOrdered{Repos: []int64{f.repo.ID, 3, 4}}),
		repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: rest, Order: []int64{f.repo.ID}, By: 2, PRs: map[int64]agent.MergePR{f.repo.ID: homePin}}),
		repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: f.repo.ID, Index: 1, SHA: repoSHA2}), // by someone else, meanwhile
		repoEvent(agent.KindMergeAllStopped, repoSystem, agent.MergeAllStopped{Run: rest, RepoID: f.repo.ID, Reason: "checks"}),
	))
	stopped := func() {
		task := f.task(index)
		assert.Equal(t, []any{rest, agent.MergeStopped, int64(2), []int64{f.repo.ID}, map[int64]agent.MergePR{f.repo.ID: homePin}, f.repo.ID, "checks", repoSHA2},
			[]any{task.MergeRun, task.MergeState, task.MergeBy, task.MergeOrder, task.MergePins, task.MergeStoppedAt, task.MergeReason, task.MergeHomeSHA})
	}
	stopped()

	want := []anorak_model.AgentTaskRepo{
		{
			OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, AddedRepoID: 3, FullNameAtAdd: "user2/billing", Folder: ".anorak-repos/user2/billing",
			Position: 1, BaseBranch: "main", Branch: "repo1/task/1-add-dark-mode", BranchSHA: repoSHA1, State: anorak_model.TaskRepoReady,
			CreateStartedUnix: started.Unix(), CheckpointSHA: repoSHA2, Used: true, PRIndex: 5, MergedSHA: repoSHA3, AddedSeq: 5,
		},
		{
			OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, AddedRepoID: 4, FullNameAtAdd: "user2/web", Folder: ".anorak-repos/user2/web",
			Position: 2, BaseBranch: "main", Branch: "task/17-add-refunds", BranchSHA: repoSHA1, PublicName: "17-add-refunds",
			State: anorak_model.TaskRepoCreating, CreateStartedUnix: started.Unix(), AddedSeq: 8, // its second add
		},
	}
	assert.Equal(t, want, taskRepoRows(t, f, index))
	assert.Equal(t, agent.StatusIdle, f.task(index).Status, "no kind of them changes the status")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.False(t, f.task(index).Damaged)
	assert.Equal(t, want, taskRepoRows(t, f, index), "the journal alone gives the same rows")
	stopped()
}

// TestAgentAddedReposDamage: an event of the wrong form, or one the rows can't follow, is refused before it is written,
// and one in a journal written otherwise marks the task damaged as it is projected.
func TestAgentAddedReposDamage(t *testing.T) {
	f := newAgentsFixture(t)
	refused := map[string]agent.Envelope{
		"home as an added repo": repoEvent(agent.KindRepoAdded, repoUser, addedRepo(f.repo.ID, "user2/repo1")),
		"another folder":        repoEvent(agent.KindRepoAdded, repoUser, func() agent.RepoAdded { d := addedRepo(3, "user2/billing"); d.Folder = "billing"; return d }()),
		"a branch before home's": repoEvent(agent.KindRepoAdded, repoUser, func() agent.RepoAdded {
			d := addedRepo(3, "user2/billing")
			d.Branch, d.BranchSHA = "b", repoSHA1
			return d
		}()),
		"the agent's as a person's": repoEvent(agent.KindRepoAdded, repoUser, func() agent.RepoAdded { d := addedRepo(3, "user2/billing"); d.AddedBy = agent.AddedByAgent; return d }()),
		"a removal by the system":   repoEvent(agent.KindRepoRemoved, repoSystem, agent.RepoRemoved{RepoID: 3}),
		"an order without home":     repoEvent(agent.KindMergeOrdered, repoUser, agent.MergeOrdered{Repos: []int64{3}}),
		"a run for someone else":    repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: newAgentID(), Order: []int64{1}, By: 3, PRs: map[int64]agent.MergePR{1: {PRID: 1, Index: 1, Head: repoSHA1, Base: "master"}}}),
		"an unpinned pull request":  repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: newAgentID(), Order: []int64{1, 3}, By: 2, PRs: map[int64]agent.MergePR{1: {PRID: 1, Index: 1, Head: repoSHA1, Base: "master"}}}),
		"a pin without its number":  repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: newAgentID(), Order: []int64{1}, By: 2, PRs: map[int64]agent.MergePR{1: {PRID: 1, Head: repoSHA1, Base: "master"}}}),
		"a stop of no run":          repoEvent(agent.KindMergeAllStopped, repoSystem, agent.MergeAllStopped{Run: newAgentID(), RepoID: 1, Reason: "checks"}),
		"a finish of no run":        repoEvent(agent.KindMergeAllFinished, repoSystem, agent.MergeAllFinished{Run: newAgentID()}),
		"repo branches without home's": repoEvent(agent.KindMessageUser, repoUser, agent.MessageUser{
			Text: "x", Mode: agent.PhasePlan,
			RepoBranches: map[int64]agent.RepoBranch{3: {Branch: "b", BranchSHA: repoSHA1}},
		}),
	}
	index := f.create()
	for name, e := range refused {
		require.ErrorIs(t, f.writeRaw(index, e), agent.ErrDamaged, name)
	}
	assert.False(t, f.task(index).Damaged)

	added := repoEvent(agent.KindRepoAdded, repoUser, addedRepo(3, "user2/billing"))
	run := newAgentID()
	pins := map[int64]agent.MergePR{f.repo.ID: {PRID: 1, Index: 1, Head: repoSHA1, Base: "master"}, 3: {PRID: 2, Index: 5, Head: repoSHA1, Base: "main"}}
	homeOnly := map[int64]agent.MergePR{f.repo.ID: pins[f.repo.ID]}
	started := repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: run, Order: []int64{f.repo.ID}, By: 2, PRs: homeOnly})
	started2 := repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: newAgentID(), Order: []int64{f.repo.ID}, By: 2, PRs: homeOnly})
	checkpointed := repoEvent(agent.KindCheckpoint, repoSystem, agent.Checkpoint{SHA: repoSHA1, Branch: "b", Repos: map[int64]agent.RepoCheckpoint{3: {SHA: repoSHA2}}})
	unfollowable := map[string][]agent.Envelope{
		"a removal of a repo never added":   {repoEvent(agent.KindRepoRemoved, repoUser, agent.RepoRemoved{RepoID: 3})},
		"a repo added twice in one write":   {added, added},
		"a branch made unannounced":         {added, repoEvent(agent.KindRepoBranchMade, repoSystem, agent.RepoBranchMade{RepoID: 3, SHA: repoSHA1})},
		"a branch made before it's named":   {added, repoEvent(agent.KindRepoBranchCreating, repoSystem, agent.RepoBranchCreating{RepoID: 3, Started: time.Now()})},
		"an order leaving a repo out":       {added, repoEvent(agent.KindMergeOrdered, repoUser, agent.MergeOrdered{Repos: []int64{f.repo.ID}})},
		"a merge of another pull request":   {added, repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: 3, Index: 5, SHA: repoSHA1})},
		"a checkpoint before the branch is": {added, checkpointed},
		"a run in a repo it doesn't change": {repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: run, Order: []int64{f.repo.ID, 3}, By: 2, PRs: pins})},
		"a second run while one runs":       {started, started2},
		"a stop at a repo it doesn't merge": {started, repoEvent(agent.KindMergeAllStopped, repoSystem, agent.MergeAllStopped{Run: run, RepoID: 3, Reason: "checks"})},
		"a stop of another run":             {started, repoEvent(agent.KindMergeAllStopped, repoSystem, agent.MergeAllStopped{Run: newAgentID(), RepoID: f.repo.ID, Reason: "checks"})},
		"a finish after the stop":           {started, repoEvent(agent.KindMergeAllStopped, repoSystem, agent.MergeAllStopped{Run: run, RepoID: f.repo.ID, Reason: "checks"}), repoEvent(agent.KindMergeAllFinished, repoSystem, agent.MergeAllFinished{Run: run})},
		"a finish before its merges": {
			added, repoEvent(agent.KindRepoPROpened, repoUser, agent.RepoPROpened{RepoID: 3, Index: 5}),
			repoEvent(agent.KindMergeAllStarted, repoUser, agent.MergeAllStarted{Run: run, Order: []int64{f.repo.ID, 3}, By: 2, PRs: pins}),
			repoEvent(agent.KindMergeAllFinished, repoSystem, agent.MergeAllFinished{Run: run}),
		},
		"home's merge outside a run":    {repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: f.repo.ID, Index: 1, SHA: repoSHA1})},
		"home's merge a run didn't pin": {started, repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: f.repo.ID, Index: 2, SHA: repoSHA1, Run: run})},
		"a run's merge it didn't pin": {
			added, repoEvent(agent.KindRepoPROpened, repoUser, agent.RepoPROpened{RepoID: 3, Index: 5}), started,
			repoEvent(agent.KindRepoPRMerged, repoUser, agent.RepoPRMerged{RepoID: 3, Index: 5, SHA: repoSHA1, Run: run}),
		},
	}
	for name, events := range unfollowable {
		index := f.create()
		head := f.task(index).HeadSeq
		require.ErrorIs(t, f.writeRaw(index, events...), agent.ErrDamaged, name)
		assert.Equal(t, head, f.task(index).HeadSeq, "%s: nothing written", name)
	}

	index = f.create()
	for i := range agent.MaxAddedRepos {
		require.NoError(t, f.writeRaw(index, repoEvent(agent.KindRepoAdded, repoUser, addedRepo(int64(100+i), "user2/r"+string(rune('a'+i))))))
	}
	require.ErrorIs(t, f.writeRaw(index, added), agent.ErrDamaged, "a tenth added repo")

	index = f.create() // a journal written by something else is checked as it is projected
	task := f.task(index)
	require.NoError(t, f.writeRaw(index, added))
	head, err := journal.Head(f.ctx, f.journal(), index)
	require.NoError(t, err)
	checkpointed.V, checkpointed.Task, checkpointed.ID, checkpointed.Seq, checkpointed.Time = agent.EnvelopeVersion, index, newAgentID(), task.HeadSeq+2, time.Now()
	meta := metaOf(task)
	meta.HeadSeq = checkpointed.Seq
	_, err = journal.Append(f.ctx, f.journal(), git.ObjectFormatFromName(f.repo.ObjectFormatName), head, []agent.Envelope{checkpointed}, meta, agentSig())
	require.NoError(t, err)
	_, err = catchUpTaskOf(f.ctx, f.repo, index)
	require.NoError(t, err)
	assert.True(t, f.task(index).Damaged)
	assert.Empty(t, taskRepoRows(t, f, index)[0].CheckpointSHA)
}
