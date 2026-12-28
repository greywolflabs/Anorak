// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// newPullPassTest is a pullRoundTest whose pass starts from its first row.
func newPullPassTest(t *testing.T) *pullRoundTest {
	p := newPullRoundTest(t)
	pullReviewCursor.Store(0)
	pullSweepCursor.Store(0)
	t.Cleanup(func() { pullReviewCursor.Store(0); pullSweepCursor.Store(0) })
	return p
}

// onlyPull closes the repo's other open pull requests, whose rows and rounds the pass would make too.
func (p *pullRoundTest) onlyPull() {
	p.t.Helper()
	_, err := db.GetEngine(p.ctx).Where(builder.Eq{"repo_id": p.repo.ID, "is_pull": true, "is_closed": false}.And(builder.Neq{"id": p.pr.IssueID})).
		Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(p.t, err)
}

// setTitleUnseen and setClosedUnseen change the pull request as Gitea does, its hook lost.
func (p *pullRoundTest) setTitleUnseen(title string) {
	p.t.Helper()
	require.NoError(p.t, issues_model.UpdateIssueCols(p.ctx, &issues_model.Issue{ID: p.pr.IssueID, Title: title}, "name"))
}

func (p *pullRoundTest) setClosedUnseen(closed bool) {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	issue.IsClosed = closed
	require.NoError(p.t, issues_model.UpdateIssueCols(p.ctx, issue, "is_closed"))
	kind := issues_model.CommentTypeReopen
	if closed {
		kind = issues_model.CommentTypeClose
	}
	_, err := issues_model.CreateComment(p.ctx, &issues_model.CreateCommentOptions{Type: kind, Doer: p.user, Repo: p.repo, Issue: issue})
	require.NoError(p.t, err)
}

func (p *pullRoundTest) pass() {
	p.t.Helper()
	reconcilePullReviews(p.ctx)
}

// reviewStatuses counts the anorak-review statuses written on sha.
func (p *pullRoundTest) reviewStatuses(sha string) int64 {
	n, err := db.GetEngine(p.ctx).Where(builder.Eq{"repo_id": p.repo.ID, "sha": sha, "context": commitstatus_service.ReviewStatusContext}).Count(new(git_model.CommitStatus))
	require.NoError(p.t, err)
	return n
}

// TestPullReviewPassHeals: a request the journal never took starts once for all its IDs, answers the queue never
// posted are posted in order, a check whose write failed is written, and passes after that change nothing.
func TestPullReviewPassHeals(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)

	// a crash between the row's write and the journal's
	require.NoError(t, anorak_model.SavePullReview(p.ctx, &anorak_model.PullReview{
		RepoID: p.repo.ID, PullID: p.pr.ID, WantedHead: h0, State: anorak_model.PullReviewDue,
		Request: &anorak_model.PullReviewRequest{IDs: []string{"comment:1", "comment:2"}, Head: h0, Why: anorak_model.PullReviewCommand, Unix: timeutil.TimeStampNow()},
	}))
	p.pass()
	require.Len(t, p.requests(), 1)
	assert.Equal(t, []string{"comment:1", "comment:2"}, p.lastIDs())
	assert.Nil(t, p.row().Request)

	// two answers the queue never settled: both posted, in order
	turn1, _ := p.answerOnly(pullFine)
	p.start("comment:3", false, anorak_model.PullReviewCommand)
	turn2, _ := p.answerOnly(pullFine)
	assert.True(t, p.row().AnswersDue)
	p.pass()
	posted := p.posted()
	require.Len(t, posted, 2)
	assert.Equal(t, []string{turn1, turn2}, []string{posted[0].Turn, posted[1].Turn})
	row := p.row()
	assert.False(t, row.AnswersDue)
	assert.Equal(t, anorak_model.PullReviewIdle, row.State)
	p.assertStatus(h0, "success", "Looks good · no High findings open")

	// a check whose write failed
	mock := test.MockVariableValue(&createReviewStatus, func(context.Context, *repo_model.Repository, *user_model.User, string, *git_model.CommitStatus) error {
		return errors.New("down")
	})
	p.start("comment:4", false, anorak_model.PullReviewCommand)
	p.answer(pullChanges)
	mock()
	assert.True(t, p.row().StatusDue)
	p.assertStatus(h0, "success", "Looks good · no High findings open")
	p.pass()
	assert.False(t, p.row().StatusDue)
	p.assertStatus(h0, "failure", "Changes needed · 1 High finding open")

	rounds, reviews, statuses := len(p.requests()), p.agentReviews(), p.reviewStatuses(h0)
	p.pass()
	p.pass()
	assert.Len(t, p.requests(), rounds)
	assert.Equal(t, reviews, p.agentReviews())
	assert.Equal(t, statuses, p.reviewStatuses(h0))
	assert.Zero(t, p.row().Failures)
}

// TestPullReviewPassOwedStatuses: a switch whose save did only part of the open pull requests is finished by the pass,
// also while reviews are off, and its flag cleared.
func TestPullReviewPassOwedStatuses(t *testing.T) {
	p := newPullPassTest(t)
	t.Cleanup(test.MockVariableValue(&reviewStatusBatch, 1))
	sweep := func() string {
		s, err := anorak_model.GetAgentRepoSetting(p.ctx, p.repo.ID)
		require.NoError(t, err)
		return s.ReviewStatusSweep
	}
	for _, on := range []bool{false, true} {
		require.NoError(t, SetRepoPullReviews(p.ctx, p.user, p.repo, &PullReviewChange{Enabled: &on}))
		require.NotEmpty(t, sweep(), "the save stops part way")
		p.pass()
		assert.Empty(t, sweep())
	}
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State)
}

// TestPullReviewPassFair: rows that fail every time back off, a minute doubled per failure, and can't keep a flagged
// row from its turn within two passes; with the switch off the pass touches nothing.
func TestPullReviewPassFair(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	failing := make([]*anorak_model.PullReview, 250)
	for i := range failing {
		failing[i] = &anorak_model.PullReview{RepoID: p.repo.ID, PullID: int64(1_000_000 + i), StatusDue: true} // no such pull request
	}
	require.NoError(t, db.Insert(p.ctx, failing))
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SavePullReview(p.ctx, &anorak_model.PullReview{RepoID: p.repo.ID, PullID: p.pr.ID, WantedHead: h0, State: anorak_model.PullReviewNotReviewed}))
	var start timeutil.TimeStamp
	first := func() *anorak_model.PullReview {
		r, has, err := anorak_model.GetPullReview(p.ctx, failing[0].PullID)
		require.NoError(t, err)
		require.True(t, has)
		return r
	}
	waits := func(seconds int64) { // the row waited from its handling, somewhere in the pass just run
		t.Helper()
		before, after := int64(start), int64(timeutil.TimeStampNow())
		retry := int64(first().RetryAfter)
		assert.True(t, retry >= before+seconds && retry <= after+seconds, "waits %d s: %d not in [%d, %d]", seconds, retry, before+seconds, after+seconds)
	}

	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	p.pass()
	switchedOff()
	assert.Zero(t, first().Failures, "nothing while the switch is off")

	start = timeutil.TimeStampNow()
	p.pass()
	assert.True(t, p.row().StatusDue, "200 rows a pass")
	assert.Equal(t, 1, first().Failures)
	waits(60)
	p.pass()
	assert.False(t, p.row().StatusDue, "its turn in the second pass")
	p.assertStatus(h0, "pending", notReviewedText)

	_, err = db.GetEngine(p.ctx).Where(builder.Gt{"failures": 0}).Cols("retry_after").Update(&anorak_model.PullReview{})
	require.NoError(t, err)
	start = timeutil.TimeStampNow()
	p.pass()
	assert.Equal(t, 2, first().Failures)
	waits(120)

	// the rows flagged still, and an open pull request without a row: it gets one in the next pass
	_, err = db.GetEngine(p.ctx).Where(builder.Gt{"failures": 0}).Cols("retry_after").Update(&anorak_model.PullReview{})
	require.NoError(t, err)
	require.NoError(t, anorak_model.DeletePullReview(p.ctx, p.pr.ID))
	p.pass()
	assert.Equal(t, []string{"auto:" + h0 + ":1"}, p.lastIDs())
}

// TestPullReviewPassMissedHooks: each lost hook at an unchanged head is healed by the pass once, and the hook coming late
// after it counts nothing again: an open pull request without a row, a draft marked ready, a close and a reopen during
// a round, a close and a merge of a running round, and an automatic round the gate held back until the host updated.
func TestPullReviewPassMissedHooks(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)

	p.pass()
	assert.Equal(t, []string{"auto:" + h0 + ":1"}, p.lastIDs(), "opened")
	p.due(anorak_model.PullReviewOpened)
	p.pass()
	assert.Len(t, p.requests(), 1)
	p.answer(pullFine)

	p.setTitleUnseen("WIP: pass")
	h1 := p.commitFile(h0, "pass.txt", "one\n")
	p.push(h1)
	p.due(anorak_model.PullReviewPushed)
	require.Equal(t, anorak_model.PullReviewDraft, p.row().State)
	p.setTitleUnseen("pass")
	p.pass()
	assert.Equal(t, []string{"auto:" + h1 + ":3"}, p.lastIDs(), "marked ready")
	p.due(anorak_model.PullReviewReady)
	p.pass()
	assert.Len(t, p.requests(), 2)
	assert.EqualValues(t, 3, p.row().AutoSeq)

	// closed and reopened at the same head during the round: one new round after it
	p.setClosedUnseen(true)
	p.setClosedUnseen(false)
	p.pass()
	assert.Len(t, p.requests(), 2, "it waits for the round at this head")
	p.answer(pullFine)
	assert.Equal(t, []string{"auto:" + h1 + ":4"}, p.lastIDs())
	p.due(anorak_model.PullReviewReopened)
	p.pass()
	assert.Len(t, p.requests(), 3)
	assert.EqualValues(t, 4, p.row().AutoSeq)

	// a close and a merge stop the running round
	p.lastStop(func() { p.setClosedUnseen(true); p.pass() })
	p.setClosedUnseen(false)
	p.pass()
	assert.Equal(t, []string{"auto:" + h1 + ":5"}, p.lastIDs())
	p.lastStop(func() {
		_, err := db.GetEngine(p.ctx).ID(p.pr.ID).Cols("has_merged").Update(&issues_model.PullRequest{HasMerged: true})
		require.NoError(t, err)
		p.pass()
	})
	_, err = db.GetEngine(p.ctx).ID(p.pr.ID).Cols("has_merged").Update(&issues_model.PullRequest{})
	require.NoError(t, err)

	// held back by a host that needs an update, then started once it has it
	p.setHost("2.1.0", agent.ExtensionReviewTurns)
	p.setClosedUnseen(false) // a reopen, the row closed
	p.pass()
	assert.Equal(t, anorak_model.PullReviewHostUpdate, p.row().State)
	n := len(p.requests())
	p.pass()
	assert.Len(t, p.requests(), n)
	p.setHost("2.1.0", agent.ExtensionReviewTurns, agent.ExtensionPullReviews)
	p.pass()
	p.pass()
	assert.Len(t, p.requests(), n+1)
	assert.Equal(t, []string{fmt.Sprintf("auto:%s:%d", h1, p.row().AutoSeq)}, p.lastIDs())
}

// TestPullReviewPassBeforeSwitch: an open pull request from before reviews were switched on gets a row from the pass but
// no review; a draft stays a draft.
func TestPullReviewPassBeforeSwitch(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews_since": timeutil.TimeStampNow() + 60})
	p.pass()
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State)
	assert.Zero(t, p.row().TaskIndex)
	require.NoError(t, anorak_model.DeletePullReview(p.ctx, p.pr.ID))
	p.setTitleUnseen("WIP: early")
	p.pass()
	assert.Equal(t, anorak_model.PullReviewDraft, p.row().State)
}

// TestPullReviewPassApprovals: an approval on a commit that isn't the head after a push whose hook was lost is withdrawn
// and the round at the new head starts; the late hook adds nothing; a head that can't be resolved backs the row off.
func TestPullReviewPassApprovals(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_approves": true})
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)
	p.due(anorak_model.PullReviewOpened)
	p.answer(pullFine)
	approved := p.posted()[0]
	require.True(t, approved.Approved)
	p.pass()
	assert.False(t, p.review(approved.ReviewID).Dismissed, "an approval on the head stands")

	h1 := p.commitFile(h0, "pass.txt", "one\n")
	p.push(h1)
	p.pass()
	assert.True(t, p.review(approved.ReviewID).Dismissed)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: approved.ReviewID, Type: issues_model.CommentTypeDismissReview, Content: "New commits arrived after this approval"})
	assert.Equal(t, []string{"auto:" + h1 + ":2"}, p.lastIDs())
	p.due(anorak_model.PullReviewPushed)
	assert.Len(t, p.requests(), 2)

	require.NoError(t, gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(p.pr.GetGitHeadRefName()).WithRepo(p.repo).Run(p.ctx))
	defer p.push(h1) // the repo outlives the test
	p.pass()
	assert.Equal(t, 1, p.row().Failures)
	assert.Greater(t, p.row().RetryAfter, timeutil.TimeStampNow())
}
