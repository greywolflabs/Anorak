// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/test"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// assertStatus checks the anorak-review status standing on sha.
func (p *pullRoundTest) assertStatus(sha string, state commitstatus.CommitStatusState, text string) {
	p.t.Helper()
	s, err := latestReviewStatus(p.ctx, p.repo.ID, sha)
	require.NoError(p.t, err)
	require.NotNil(p.t, s, "no anorak-review status on %s", sha)
	assert.Equal(p.t, state, s.State)
	assert.Equal(p.t, text, s.Description)
	assert.Equal(p.t, user_model.GunterUserID, s.CreatorID)
}

// TestPullReviewStatus: the head's check follows the row: pending while a round runs, error naming a reviewer that
// couldn't answer, success only once every reviewer's Looks good is posted, failure with the High findings, and a
// newer head pending, never green, until its own round ends.
func TestPullReviewStatus(t *testing.T) {
	p := newPullRoundTest(t)
	h0, err := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	require.NoError(t, err)

	p.start("comment:1", false, anorak_model.PullReviewCommand)
	p.assertStatus(h0, "pending", "Reviewing…")
	p.answer(pullFine) // b, on Codex, isn't signed in
	p.assertStatus(h0, "error", "The review could not finish: Second: not signed in")
	assert.False(t, p.row().StatusDue)
	skipped := *p.pullTask().PullRound // as a round whose every reviewer was skipped leaves it: no head read
	skipped.Head = ""
	_, err = db.GetEngine(p.ctx).ID(p.pullTask().ID).Cols("pull_round").Update(&anorak_model.AgentTask{PullRound: &skipped})
	require.NoError(t, err)
	row := p.row()
	row.State, row.StateDetail = anorak_model.PullReviewFailed, &anorak_model.PullReviewDetail{Reviewer: p.a.ID, Reason: agent.ReviewHostUnsupported}
	require.NoError(t, anorak_model.SavePullReview(p.ctx, row, "state", "state_detail"))
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	p.assertStatus(h0, "error", "The review could not finish: Reviewer: the agent host needs an update")

	onlyReviewer(t, p)
	p.start("comment:2", true, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	p.assertStatus(h0, "success", "Looks good · no High findings open")

	p.start("comment:3", true, anorak_model.PullReviewCommand)
	p.answer(pullChanges)
	p.assertStatus(h0, "failure", "Changes needed · 1 High finding open")

	p.start("comment:4", true, anorak_model.PullReviewCommand)
	p.answer(nil)
	p.assertStatus(h0, "error", "The review could not finish: Reviewer: it ended without an answer")

	p.start("comment:5", true, anorak_model.PullReviewCommand)
	h1 := p.commitFile(h0, "status.txt", "new\n")
	p.push(h1)
	p.start("auto:"+h1+":1", false, anorak_model.PullReviewPushed) // the push stops the round at h0
	p.assertStatus(h1, "pending", "Reviewing…")
	p.answer(pullFine)
	p.assertStatus(h1, "success", "Looks good · no High findings open")
}

// TestPullReviewStatusSharedHead: pull requests at one commit share its check, the worst result naming its pull
// request; a row that changes while the check is being written stays due, and the next write carries it, waiting for
// the commit's lock.
func TestPullReviewStatusSharedHead(t *testing.T) {
	p := newPullRoundTest(t)
	onlyReviewer(t, p)
	h0, err := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	require.NoError(t, err)
	p.start("comment:1", false, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	p.assertStatus(h0, "success", "Looks good · no High findings open")

	other := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 5})
	row := &anorak_model.PullReview{RepoID: p.repo.ID, PullID: other.ID, WantedHead: h0, State: anorak_model.PullReviewNotReviewed}
	require.NoError(t, anorak_model.SavePullReview(p.ctx, row))
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	p.assertStatus(h0, "pending", "Not reviewed yet. Write /review to ask for a review. · #5")

	var once sync.Once
	second := make(chan error, 1)
	t.Cleanup(test.MockVariableValue(&beforeReviewStatusWrite, func(ctx context.Context) {
		once.Do(func() { // the first write read the rows: the other pull request turns limited and writes too
			row.State = anorak_model.PullReviewLimited
			require.NoError(t, anorak_model.SavePullReview(ctx, row, "state"))
			go func() { second <- postReviewStatus(p.ctx, p.repo, h0) }()
		})
	}))
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	require.NoError(t, <-second)
	p.assertStatus(h0, "error", "Review limit reached for today. It starts again tomorrow. · #5")
	assert.False(t, p.row().StatusDue)
	after, _, err := anorak_model.GetPullReview(p.ctx, other.ID)
	require.NoError(t, err)
	assert.False(t, after.StatusDue)
}

// TestPullReviewStatusOlderWrite: a write that read a row before it changed leaves the row due, and the next write
// gives the newer status.
func TestPullReviewStatusOlderWrite(t *testing.T) {
	p := newPullRoundTest(t)
	h0, err := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	require.NoError(t, err)
	row := &anorak_model.PullReview{RepoID: p.repo.ID, PullID: p.pr.ID, WantedHead: h0, State: anorak_model.PullReviewDraft}
	require.NoError(t, anorak_model.SavePullReview(p.ctx, row))
	var once sync.Once
	t.Cleanup(test.MockVariableValue(&beforeReviewStatusWrite, func(ctx context.Context) {
		once.Do(func() {
			row.State = anorak_model.PullReviewWaiting
			require.NoError(t, anorak_model.SavePullReview(ctx, row, "state"))
		})
	}))
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	p.assertStatus(h0, "pending", "Draft: reviewed when marked ready")
	assert.True(t, p.row().StatusDue)
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	p.assertStatus(h0, "pending", "Waiting for a yes from someone with write access")
	assert.False(t, p.row().StatusDue)

	count := func() int64 {
		n, err := db.GetEngine(p.ctx).Count(&git_model.CommitStatus{RepoID: p.repo.ID, SHA: h0, Context: commitstatus_service.ReviewStatusContext})
		require.NoError(t, err)
		return n
	}
	written := count()
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	assert.Equal(t, written, count(), "the same status again adds none")
	require.NoError(t, git_model.NewCommitStatus(p.ctx, git_model.NewCommitStatusOptions{
		Repo: p.repo, Creator: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), SHA: git.MustIDFromString(h0),
		CommitStatus: &git_model.CommitStatus{
			State: commitstatus.CommitStatusPending, Context: commitstatus_service.ReviewStatusContext,
			Description: "Waiting for a yes from someone with write access", TargetURL: p.repo.Link() + "/pulls/3",
		},
	}))
	require.NoError(t, postReviewStatus(p.ctx, p.repo, h0))
	p.assertStatus(h0, "pending", "Waiting for a yes from someone with write access") // Gunter's again
}

// TestPullReviewStatusSwitch: switching reviews on replaces a status written by hand, switching them off fails the
// check closed, and what a save leaves undone stays owed until the pass finishes it.
func TestPullReviewStatusSwitch(t *testing.T) {
	p := newPullRoundTest(t)
	t.Cleanup(test.MockVariableValue(&reviewStatusBatch, 1))
	setting := func() *anorak_model.AgentRepoSetting {
		s, err := anorak_model.GetAgentRepoSetting(p.ctx, p.repo.ID)
		require.NoError(t, err)
		return s
	}
	switchTo := func(on bool) {
		require.NoError(t, SetRepoPullReviews(p.ctx, p.user, p.repo, &PullReviewChange{Enabled: &on}))
	}
	switchTo(false)
	_, err := SweepReviewStatuses(p.ctx, p.repo, 100)
	require.NoError(t, err)
	assert.Empty(t, setting().ReviewStatusSweep)

	h0, err := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	require.NoError(t, err)
	writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	require.NoError(t, git_model.NewCommitStatus(p.ctx, git_model.NewCommitStatusOptions{
		Repo: p.repo, Creator: writer, SHA: git.MustIDFromString(h0),
		CommitStatus: &git_model.CommitStatus{State: commitstatus.CommitStatusSuccess, Context: commitstatus_service.ReviewStatusContext},
	})) // standing for one posted before the check was reserved

	switchTo(true)
	s := setting()
	assert.Equal(t, anorak_model.ReviewStatusSweepOn, s.ReviewStatusSweep, "one pull request done, the rest owed")
	assert.NotZero(t, s.ReviewStatusSweepAfter)
	_, err = SweepReviewStatuses(p.ctx, p.repo, 100)
	require.NoError(t, err)
	assert.Empty(t, setting().ReviewStatusSweep)
	p.assertStatus(h0, "pending", "Not reviewed yet. Write /review to ask for a review.")
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State)
	assert.Zero(t, p.row().TaskIndex, "no review starts")

	switchTo(false)
	assert.Equal(t, anorak_model.ReviewStatusSweepOff, setting().ReviewStatusSweep)
	_, err = SweepReviewStatuses(p.ctx, p.repo, 100)
	require.NoError(t, err)
	assert.Empty(t, setting().ReviewStatusSweep)
	p.assertStatus(h0, "error", "Pull request reviews are off.")
	assert.Equal(t, anorak_model.PullReviewOff, p.row().State)
}
