// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pullReviewsOn switches reviews on for the fixture's repo as user 2, with one Claude reviewer on a host that reviews pull
// requests, for any pull request whatever its age.
func pullReviewsOn(t *testing.T, f *agentsFixture) *anorak_model.AgentProfile {
	t.Cleanup(test.MockVariableValue(&setting.AnorakAgents.PullReviews, true))
	t.Cleanup(agent.MockPullReviewVersions("claude", []string{"2."}))
	p := f.agentProfile(f.user.ID, "Reviewer", "claude", "claude-sonnet-5-5", "", "")
	require.NoError(t, writeAgentLists(f.ctx, f.user.ID, &AgentLists{Reviewers: []int64{p.ID}}))
	t.Cleanup(test.MockVariableValue(&reviewStatusBatch, 0))
	require.NoError(t, SetRepoPullReviews(f.ctx, f.user, f.repo, &PullReviewChange{Enabled: new(true), Reviewers: &[]int64{p.ID}}))
	setRepoReviews(t, f, map[string]any{"pull_reviews_since": 0, "review_status_sweep": ""}) // the switch's statuses have a test of their own
	host := fixtureRunner(t, f)
	host.Capabilities.Extensions = []string{agent.ExtensionPullReviews}
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	return p
}

func setRepoReviews(t *testing.T, f *agentsFixture, cols map[string]any) {
	t.Helper()
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentRepoSetting)).Where("repo_id = ?", f.repo.ID).Update(cols)
	require.NoError(t, err)
}

// TestPullReviewGate: the gate's checks in their order, each giving its state.
func TestPullReviewGate(t *testing.T) {
	f := newAgentsFixture(t)
	pullReviewsOn(t, f)
	pull := func() *issues_model.PullRequest { // open, from the repo, by a writer
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
		require.NoError(t, pr.LoadIssue(f.ctx))
		return pr
	}
	gate := func(pr *issues_model.PullRequest, row *anorak_model.PullReview, why anorak_model.PullReviewWhy) anorak_model.PullReviewState {
		t.Helper()
		state, err := pullReviewGate(f.ctx, f.repo, pr, row, why)
		require.NoError(t, err)
		return state
	}
	opened := anorak_model.PullReviewOpened
	assert.Equal(t, anorak_model.PullReviewGo, gate(pull(), nil, opened))

	setting.AnorakAgents.PullReviews = false
	assert.Equal(t, anorak_model.PullReviewOff, gate(pull(), nil, opened), "the feature off")
	setting.AnorakAgents.PullReviews = true
	setRepoReviews(t, f, map[string]any{"pull_reviews": false})
	assert.Equal(t, anorak_model.PullReviewOff, gate(pull(), nil, opened), "the repository's reviews off")
	setRepoReviews(t, f, map[string]any{"pull_reviews": true})

	closed := pull()
	closed.Issue.IsClosed = true
	assert.Equal(t, anorak_model.PullReviewClosed, gate(closed, nil, anorak_model.PullReviewCommand))

	draft := pull()
	draft.Issue.Title = "WIP: " + draft.Issue.Title
	assert.Equal(t, anorak_model.PullReviewDraft, gate(draft, nil, anorak_model.PullReviewCommand))
	setRepoReviews(t, f, map[string]any{"review_drafts_on": true})
	assert.Equal(t, anorak_model.PullReviewGo, gate(draft, nil, opened), "Skip drafts unticked")
	setRepoReviews(t, f, map[string]any{"review_drafts_on": false})

	fork := pull()
	fork.HeadRepoID = 99
	assert.Equal(t, anorak_model.PullReviewWaiting, gate(fork, nil, opened), "a fork's needs a yes")
	byReader := pull()
	byReader.Issue.PosterID, byReader.Flow = 4, issues_model.PullRequestFlowAGit
	assert.Equal(t, anorak_model.PullReviewWaiting, gate(byReader, nil, opened), "an AGit pull request by a reader")
	yes := &anorak_model.PullReview{ClearedBy: 2, ClearedHead: "a1", WantedHead: "a1"}
	assert.Equal(t, anorak_model.PullReviewGo, gate(fork, yes, opened), "the yes")
	yes.WantedHead = "b2"
	assert.Equal(t, anorak_model.PullReviewGo, gate(fork, yes, anorak_model.PullReviewPushed), "the yes holds after a push")
	setRepoReviews(t, f, map[string]any{"pull_reviews": false}) // closed and reopened while reviews were off
	closing := &issues_model.Comment{Type: issues_model.CommentTypeClose, IssueID: fork.IssueID, PosterID: 2}
	require.NoError(t, db.Insert(f.ctx, closing))
	defer func() { _, _ = db.DeleteByID[issues_model.Comment](f.ctx, closing.ID) }()
	setRepoReviews(t, f, map[string]any{"pull_reviews": true})
	assert.Equal(t, anorak_model.PullReviewWaiting, gate(fork, yes, opened), "a close ends the yes")
	yes.ClearedComment = closing.ID
	assert.Equal(t, anorak_model.PullReviewGo, gate(fork, yes, opened), "a yes after the close")

	setRepoReviews(t, f, map[string]any{"pull_reviews_since": timeutil.TimeStampNow()})
	assert.Equal(t, anorak_model.PullReviewNotReviewed, gate(pull(), nil, opened), "opened before reviews were switched on")
	assert.Equal(t, anorak_model.PullReviewGo, gate(pull(), nil, anorak_model.PullReviewCommand))
	setRepoReviews(t, f, map[string]any{"pull_reviews_since": 0, "review_new_commits_off": true})
	assert.Equal(t, anorak_model.PullReviewNotReviewed, gate(pull(), nil, anorak_model.PullReviewPushed), "Review new commits off")
	assert.Equal(t, anorak_model.PullReviewGo, gate(pull(), nil, anorak_model.PullReviewCommand), "a /review at the same head")
	answered := &anorak_model.PullReview{WantedHead: "b2", Reviewers: []anorak_model.PullReviewer{{ID: 1, Head: "a1"}}}
	assert.Equal(t, anorak_model.PullReviewNotReviewed, gate(pull(), answered, anorak_model.PullReviewReconcile), "the pass finds a missed push")
	answered.WantedHead = "a1"
	assert.Equal(t, anorak_model.PullReviewGo, gate(pull(), answered, anorak_model.PullReviewReconcile), "the pass finds a missed reopen")
	setRepoReviews(t, f, map[string]any{"review_new_commits_off": false})

	setRepoReviews(t, f, map[string]any{"review_run_as": 4})
	assert.Equal(t, anorak_model.PullReviewNoLogin, gate(pull(), nil, opened), "a person who can't run agents here")
	setRepoReviews(t, f, map[string]any{"review_run_as": 2})
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentConnection)))
	assert.Equal(t, anorak_model.PullReviewNoLogin, gate(pull(), nil, opened), "no login")
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: 1, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	undo := agent.MockPullReviewVersions("claude", nil)
	assert.Equal(t, anorak_model.PullReviewNoLogin, gate(pull(), nil, opened), "an engine without PullReviewVersions")
	undo()
	host := fixtureRunner(t, f)
	host.Capabilities.Extensions = nil
	_, err := db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.PullReviewHostUpdate, gate(pull(), nil, opened), "an older host")
	host.Capabilities.Extensions = []string{agent.ExtensionPullReviews}
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)

	busy := &anorak_model.PullReview{}
	now := timeutil.TimeStampNow()
	for i := range 19 {
		busy.Rounds = append(busy.Rounds, anorak_model.PullReviewRound{ID: fmt.Sprintf("comment:%d", i+1), Unix: now})
	}
	busy.Rounds = append(busy.Rounds, anorak_model.PullReviewRound{ID: "comment:99", Unix: now.AddDuration(-25 * time.Hour)})
	assert.Equal(t, anorak_model.PullReviewGo, gate(pull(), busy, anorak_model.PullReviewCommand), "19 rounds today, one yesterday")
	busy.Rounds = append(busy.Rounds, anorak_model.PullReviewRound{ID: "comment:20", Unix: now})
	assert.Equal(t, anorak_model.PullReviewLimited, gate(pull(), busy, anorak_model.PullReviewCommand), "20 rounds today")
}

// TestPullReviewTask: the pull request's task is made once per person, hidden and closed to people's commands; another
// person's reviews archive it, going back reopens it, and deleting it makes the next one new.
func TestPullReviewTask(t *testing.T) {
	f := newAgentsFixture(t)
	reviewer := pullReviewsOn(t, f)
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	ensure := func() *anorak_model.AgentTask {
		t.Helper()
		var task *anorak_model.AgentTask
		require.NoError(t, withPullReviewLocked(f.ctx, pr.ID, func(ctx context.Context) error {
			row, _, err := anorak_model.GetPullReview(ctx, pr.ID)
			if err != nil {
				return err
			}
			task, err = pullReviewTask(ctx, f.repo, pr, row)
			return err
		}))
		row, has, err := anorak_model.GetPullReview(f.ctx, pr.ID)
		require.NoError(t, err)
		require.True(t, has)
		assert.Equal(t, task.Index, row.TaskIndex)
		assert.Equal(t, task.DriverID, row.RunAsID)
		return task
	}

	first := ensure()
	assert.Equal(t, agent.StatusIdle, first.Status, "idle, without a turn")
	assert.Empty(t, first.TurnID)
	assert.Equal(t, pr.ID, first.PullID)
	assert.True(t, first.Unlisted)
	assert.Equal(t, "Reviews of pull request #3", first.Title)
	assert.Equal(t, []int64{reviewer.ID}, []int64{first.Reviewers[0].ID})
	assert.True(t, first.Reviews)
	assert.Equal(t, first.Index, ensure().Index, "made once")

	_, err := f.run(first.Index, AgentCommand{Op: OpRename, Title: "mine", IdempotencyKey: "rename"})
	assert.Equal(t, "pull_review_task", agentErrCode(err))
	_, err = f.run(first.Index, AgentCommand{Op: OpMessage, Text: "hi", Mode: agent.PhasePlan, AfterSeq: first.HeadSeq, IdempotencyKey: "message"})
	assert.Equal(t, "pull_review_task", agentErrCode(err))
	f.must(first.Index, AgentCommand{Op: OpStop, IdempotencyKey: "stop"})

	listed, err := ListAgentTasks(f.ctx, f.repo, AgentTaskFilter{WithUnlisted: true, Perm: &access_model.Permission{}})
	require.NoError(t, err)
	assert.Empty(t, listed, "hidden from someone who can't read pull requests")
	listed, err = ListAgentTasks(f.ctx, f.repo, AgentTaskFilter{})
	require.NoError(t, err)
	assert.Empty(t, listed, "in no list")
	assert.True(t, TaskHidden(access_model.Permission{}, first))
	assert.False(t, TaskHidden(f.perm, first))
	hide, err := UploadPackHideConfig(f.ctx, f.repo, access_model.Permission{})
	require.NoError(t, err)
	assert.Contains(t, hide, "transfer.hideRefs="+agent.TaskRef(first.Index))
	hide, err = UploadPackHideConfig(f.ctx, f.repo, f.perm)
	require.NoError(t, err)
	assert.Empty(t, hide)

	// reviews run as user 1 now, with a reviewer of theirs
	connectUser(t, f, 1)
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	theirs := f.agentProfile(1, "Theirs", "claude", "claude-sonnet-5-5", "", "")
	setRepoReviews(t, f, map[string]any{"review_run_as": 1, "review_reviewers": fmt.Sprintf("[%d]", theirs.ID)})
	second := ensure()
	assert.NotEqual(t, first.Index, second.Index)
	assert.Equal(t, admin.ID, second.DriverID)
	assert.True(t, f.task(first.Index).Archived, "the earlier person's task is archived")

	setRepoReviews(t, f, map[string]any{"review_run_as": 2, "review_reviewers": fmt.Sprintf("[%d]", reviewer.ID)})
	assert.Equal(t, first.Index, ensure().Index, "going back reopens it")
	assert.Equal(t, agent.StatusIdle, f.task(first.Index).Status)
	assert.True(t, f.task(second.Index).Archived)

	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, first.Index, false))
	row, _, err := anorak_model.GetPullReview(f.ctx, pr.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), row.TaskSeq)
	assert.Zero(t, row.TaskIndex)
	third := ensure()
	assert.NotEqual(t, first.Index, third.Index, "a deleted task isn't found again")
}
