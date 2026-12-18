// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/test"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePull is a pull request row in repo from head to base, as one opened by hand would leave, without git refs.
func fakePull(ctx context.Context, t *testing.T, repo *repo_model.Repository, index int64, head, base string) *issues_model.PullRequest {
	issue := &issues_model.Issue{RepoID: repo.ID, Index: index, PosterID: 2, Title: "refunds", IsPull: true}
	require.NoError(t, db.Insert(ctx, issue))
	pr := &issues_model.PullRequest{IssueID: issue.ID, Index: index, HeadRepoID: repo.ID, BaseRepoID: repo.ID, HeadBranch: head, BaseBranch: base, Flow: issues_model.PullRequestFlowGithub}
	require.NoError(t, db.Insert(ctx, pr))
	pr.Issue = issue
	return pr
}

func mergeFake(ctx context.Context, t *testing.T, pr *issues_model.PullRequest) {
	pr.HasMerged, pr.MergedCommitID, pr.MergerID, pr.Issue.IsClosed = true, repoSHA3, 2, true
	_, err := db.GetEngine(ctx).ID(pr.ID).Cols("has_merged", "merged_commit_id", "merger_id").Update(pr)
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(pr.IssueID).Cols("is_closed").Update(pr.Issue)
	require.NoError(t, err)
}

// TestAgentCurrentBase: a renamed base is followed to the name it has now; a chain that leads nowhere keeps the name.
func TestAgentCurrentBase(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	makeBranch(f.ctx, t, utf8, "trunk", headOf(f.ctx, t, utf8, utf8.DefaultBranch), 2)
	defer dropBranch(f.ctx, t, utf8, "trunk")
	require.NoError(t, db.Insert(f.ctx, &git_model.RenamedBranch{RepoID: utf8.ID, From: "old", To: "middle"}))
	require.NoError(t, db.Insert(f.ctx, &git_model.RenamedBranch{RepoID: utf8.ID, From: "middle", To: "trunk"}))
	require.NoError(t, db.Insert(f.ctx, &git_model.RenamedBranch{RepoID: utf8.ID, From: "lost", To: "gone"}))
	for base, want := range map[string]string{"old": "trunk", "trunk": "trunk", "lost": "lost", "never": "never"} {
		got, err := currentBase(f.ctx, utf8, base)
		require.NoError(t, err)
		assert.Equal(t, want, got, base)
	}
}

// TestAgentAddedPullText: an added repo's pull request carries the task's title and link, and in the more-open case
// only its generic name.
func TestAgentAddedPullText(t *testing.T) {
	f := newAgentsFixture(t)
	task := &anorak_model.AgentTask{Index: 42, Title: "Add refunds"}
	title, body := addedPullText(f.repo, task, &anorak_model.AgentTaskRepo{Branch: "repo1/task/42-add-refunds"})
	assert.Equal(t, "Add refunds", title)
	assert.Equal(t, "Opened from Anorak task "+f.repo.HTMLURL()+"/agents/42", body)
	title, body = addedPullText(f.repo, task, &anorak_model.AgentTaskRepo{Branch: "task/17-refunds", PublicName: "17-refunds"})
	assert.Equal(t, []string{"17-refunds", addedPullBody}, []string{title, body}, "nothing of home")
}

// TestAgentAddedPullRecords: a pull request from an added repo's task branch to its base is recorded once, the one
// recorded keeps the row while it is open, its merge is recorded, and reconciliation records one the notifier missed.
func TestAgentAddedPullRecords(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	index, err := f.createBuilding("Add refunds", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	require.Equal(t, anorak_model.TaskRepoReady, row.State)
	defer dropBranch(f.ctx, t, utf8, row.Branch)

	first := fakePull(f.ctx, t, utf8, 901, row.Branch, row.BaseBranch)
	require.NoError(t, recordAddedPullOf(f.ctx, first))
	seq := f.task(index).HeadSeq
	require.NoError(t, recordAddedPullOf(f.ctx, first))
	assert.Equal(t, int64(901), f.taskRepo(index, utf8.ID).PRIndex)
	assert.Equal(t, seq, f.task(index).HeadSeq, "recorded once")

	require.NoError(t, recordAddedPullOf(f.ctx, fakePull(f.ctx, t, utf8, 902, row.Branch, "elsewhere")))
	second := fakePull(f.ctx, t, utf8, 903, row.Branch, row.BaseBranch)
	require.NoError(t, recordAddedPullOf(f.ctx, second))
	assert.Equal(t, int64(901), f.taskRepo(index, utf8.ID).PRIndex, "another base isn't the task's, and the open one keeps the row")

	mergeFake(f.ctx, t, first)
	require.NoError(t, noteAddedPullMerged(f.ctx, first, 2))
	require.NoError(t, noteAddedPullMerged(f.ctx, first, 2))
	assert.Equal(t, repoSHA3, f.taskRepo(index, utf8.ID).MergedSHA)

	ids, err := anorak_model.ListUnrecordedAgentTaskRepoPulls(f.ctx)
	require.NoError(t, err)
	assert.Contains(t, ids, second.ID)
	assert.NotContains(t, ids, first.ID)
	reconcileAddedPulls(f.ctx)
	got := f.taskRepo(index, utf8.ID)
	assert.Equal(t, []any{int64(903), ""}, []any{got.PRIndex, got.MergedSHA}, "the newer one carries the work after the merge")

	_, err = f.run(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/utf8"})
	assertAgentErr(t, err, "has_pull")

	// one opened and merged while nothing recorded it is recorded, then its merge
	mergeFake(f.ctx, t, second)
	third := fakePull(f.ctx, t, utf8, 904, row.Branch, row.BaseBranch)
	mergeFake(f.ctx, t, third)
	reconcileAddedPulls(f.ctx)
	got = f.taskRepo(index, utf8.ID)
	assert.Equal(t, []any{int64(904), repoSHA3}, []any{got.PRIndex, got.MergedSHA})
}

// TestAgentAddedPullRetarget: a recorded pull request moved to another base no longer holds the row, its merge isn't the
// task's, and reconcile finds one whose base was renamed.
func TestAgentAddedPullRetarget(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	index, err := f.createBuilding("Add refunds", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	defer dropBranch(f.ctx, t, utf8, row.Branch)
	retarget := func(pr *issues_model.PullRequest) {
		pr.BaseBranch = "elsewhere"
		_, err := db.GetEngine(f.ctx).ID(pr.ID).Cols("base_branch").Update(pr)
		require.NoError(t, err)
	}

	first := fakePull(f.ctx, t, utf8, 921, row.Branch, row.BaseBranch)
	require.NoError(t, recordAddedPullOf(f.ctx, first))
	retarget(first)
	second := fakePull(f.ctx, t, utf8, 922, row.Branch, row.BaseBranch)
	got, err := rowPull(f.ctx, utf8, f.taskRepo(index, utf8.ID))
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, int64(922), got.Index, "found past the retargeted one")
	require.NoError(t, recordAddedPullOf(f.ctx, second))
	assert.Equal(t, int64(922), f.taskRepo(index, utf8.ID).PRIndex)

	retarget(second)
	mergeFake(f.ctx, t, second)
	require.NoError(t, noteAddedPullMerged(f.ctx, second, 2))
	reconcileAddedPulls(f.ctx)
	assert.Empty(t, f.taskRepo(index, utf8.ID).MergedSHA, "merged into another base")
	first.Issue.IsClosed = true
	_, err = db.GetEngine(f.ctx).ID(first.IssueID).Cols("is_closed").Update(first.Issue)
	require.NoError(t, err)
	_, err = planRemoveRepo(f.ctx, f.task(index), "user2/utf8")
	require.NoError(t, err, "neither keeps the repo")

	makeBranch(f.ctx, t, utf8, "trunk", headOf(f.ctx, t, utf8, utf8.DefaultBranch), 2)
	defer dropBranch(f.ctx, t, utf8, "trunk")
	_, err = db.GetEngine(f.ctx).ID(row.ID).Cols("base_branch").Update(&anorak_model.AgentTaskRepo{BaseBranch: "old"})
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &git_model.RenamedBranch{RepoID: utf8.ID, From: "old", To: "trunk"}))
	fakePull(f.ctx, t, utf8, 923, row.Branch, "trunk")
	reconcileAddedPulls(f.ctx)
	assert.Equal(t, int64(923), f.taskRepo(index, utf8.ID).PRIndex, "to the base's name now")
	_, err = f.run(index, AgentCommand{Op: OpRemoveRepo, Repo: "user2/utf8"})
	assertAgentErr(t, err, "has_pull")
}

// TestAgentOpenPullAddedOnly: the command recording Open pull request finishes when only an added repo has a pull
// request, also when home's lookup fails, and refuses when no repo has one.
func TestAgentOpenPullAddedOnly(t *testing.T) {
	f, utf8, _ := addedReposFixture(t)
	index, err := f.createBuilding("Add refunds", TaskRepoPick{Repo: "user2/utf8"})
	require.NoError(t, err)
	row := f.taskRepo(index, utf8.ID)
	defer dropBranch(f.ctx, t, utf8, row.Branch)
	task := f.task(index)
	setBranch(t, f, task.Branch, task.BranchSHA)
	defer setBranch(t, f, task.Branch, "")
	defer test.MockVariableValue(&taskReposGrant, func(context.Context, *repo_model.Repository, *anorak_model.AgentTask, int64) error { return nil })()
	defer test.MockVariableValue(&grantRepos, func(context.Context, *anorak_model.AgentTask, *anorak_model.AgentTurn) ([]agent.AttemptRepo, []agent.Envelope, error) {
		return nil, nil, nil
	})()
	attempt, gen := f.lease(index)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{SHA: task.BranchSHA, Branch: task.Branch})})
	require.NoError(t, err)

	open := AgentCommand{Op: OpOpenPR, Open: true}
	_, err = f.run(index, open)
	assertAgentErr(t, err, "not_ready")

	require.NoError(t, recordAddedPullOf(f.ctx, fakePull(f.ctx, t, utf8, 911, row.Branch, row.BaseBranch)))
	defer test.MockVariableValue(&homeTaskPull, func(context.Context, *repo_model.Repository, *anorak_model.AgentTask) (*issues_model.PullRequest, bool, error) {
		return nil, false, errors.New("git broke")
	})()
	open.IdempotencyKey = uuid.NewString()
	first, err := RunAgentCommand(f.ctx, f.user, f.perm, f.repo, index, open)
	require.NoError(t, err)
	again, err := RunAgentCommand(f.ctx, f.user, f.perm, f.repo, index, open)
	require.NoError(t, err)
	assert.Equal(t, []any{int64(0), first.Seq, true}, []any{again.PRIndex, again.Seq, again.Replayed}, "a replay of the noop")

	// retargeted, it no longer stands for the task
	_, err = db.GetEngine(f.ctx).Where("base_repo_id = ? AND `index` = ?", utf8.ID, 911).Cols("base_branch").Update(&issues_model.PullRequest{BaseBranch: "elsewhere"})
	require.NoError(t, err)
	defer test.MockVariableValue(&homeTaskPull, func(context.Context, *repo_model.Repository, *anorak_model.AgentTask) (*issues_model.PullRequest, bool, error) {
		return nil, false, nil
	})()
	open.IdempotencyKey = uuid.NewString()
	_, err = RunAgentCommand(f.ctx, f.user, f.perm, f.repo, index, open)
	assertAgentErr(t, err, "not_ready")
	pulls, err := taskRepoPulls(f.ctx, f.user, f.repo, index, nil)
	require.NoError(t, err)
	assert.Equal(t, []TaskRepoPull{{Repo: "user2/utf8"}}, pulls)
}
