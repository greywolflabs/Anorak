// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// due runs the hook's work for why, the pull request read afresh as a hook gets it.
func (p *pullRoundTest) due(why anorak_model.PullReviewWhy) {
	p.t.Helper()
	p.pr.Issue = nil
	require.NoError(p.t, pullReviewDue(p.ctx, p.pr, why))
}

// lastIDs are the request IDs of the task's latest round.
func (p *pullRoundTest) lastIDs() []string {
	r := p.requests()
	return r[len(r)-1].RequestIDs
}

// setTitle changes the pull request's title through the notifier, as the page does.
func (p *pullRoundTest) setTitle(title string) {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	old := issue.Title
	issue.Title = title
	require.NoError(p.t, issues_model.UpdateIssueCols(p.ctx, issue, "name"))
	(&Notifier{}).IssueChangeTitle(p.ctx, p.user, issue, old)
}

// setClosed closes or reopens the pull request through the notifier.
func (p *pullRoundTest) setClosed(closed bool) {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	issue.IsClosed = closed
	require.NoError(p.t, issues_model.UpdateIssueCols(p.ctx, issue, "is_closed"))
	(&Notifier{}).IssueChangeStatus(p.ctx, p.user, "", issue, nil, closed)
}

// TestPullReviewEvents: each transition of a pull request starts its automatic round through the gate once, a hook run
// again starts none, a close stops a running round, and nothing happens while the switch is off.
func TestPullReviewEvents(t *testing.T) {
	p := newPullRoundTest(t)
	onlyReviewer(t, p)
	opened, pushed := anorak_model.PullReviewOpened, anorak_model.PullReviewPushed
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)

	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	p.due(opened)
	_, has, err := anorak_model.GetPullReview(p.ctx, p.pr.ID)
	require.NoError(t, err)
	assert.False(t, has, "nothing while the switch is off")
	switchedOff()

	p.due(opened)
	p.due(opened)
	assert.Equal(t, []string{"auto:" + h0 + ":1"}, p.lastIDs())
	assert.Len(t, p.requests(), 1, "a hook run again starts nothing")
	p.due(anorak_model.PullReviewReconcile)
	assert.Len(t, p.requests(), 1, "nor the pass after it")
	assert.EqualValues(t, 1, p.row().AutoSeq)
	p.assertStatus(h0, "pending", "Reviewing…")
	p.answer(pullFine)

	h1 := p.commitFile(h0, "due.txt", "one\n")
	p.push(h1)
	p.due(pushed)
	assert.Equal(t, []string{"auto:" + h1 + ":2"}, p.lastIDs(), "Review new commits")
	p.answer(pullFine)

	setRepoReviews(t, p.agentsFixture, map[string]any{"review_new_commits_off": true})
	h2 := p.commitFile(h1, "due.txt", "two\n")
	p.push(h2)
	p.due(pushed)
	assert.Len(t, p.requests(), 2)
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State)
	p.assertStatus(h2, "pending", notReviewedText)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_new_commits_off": false})

	// a draft waits; marking it ready starts its round, once
	p.setTitle("WIP: due")
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State, "adding the prefix changes nothing")
	h3 := p.commitFile(h2, "due.txt", "three\n")
	p.push(h3)
	p.due(pushed)
	assert.Equal(t, anorak_model.PullReviewDraft, p.row().State)
	p.assertStatus(h3, "pending", "Draft: reviewed when marked ready")
	p.setTitle("due")
	assert.Equal(t, []string{"auto:" + h3 + ":5"}, p.lastIDs())
	p.answer(pullFine)
	p.setTitle("WIP: due")
	p.setTitle("due")
	assert.Len(t, p.requests(), 3, "ready again at a reviewed head starts nothing")

	// a pull request by someone without write access waits for a yes
	require.NoError(t, issues_model.UpdateIssueCols(p.ctx, &issues_model.Issue{ID: p.pr.IssueID, PosterID: 4}, "poster_id"))
	h4 := p.commitFile(h3, "due.txt", "four\n")
	p.push(h4)
	p.due(pushed)
	assert.Equal(t, anorak_model.PullReviewWaiting, p.row().State)
	p.assertStatus(h4, "pending", "Waiting for a yes from someone with write access")
	require.NoError(t, issues_model.UpdateIssueCols(p.ctx, &issues_model.Issue{ID: p.pr.IssueID, PosterID: 2}, "poster_id"))
	p.due(pushed)
	assert.Equal(t, []string{"auto:" + h4 + ":7"}, p.lastIDs(), "a writer's pull request no longer waits")

	// a close stops the running round; a reopen at the same head starts a new one, once
	p.lastStop(func() { p.setClosed(true) })
	p.setClosed(false)
	p.due(anorak_model.PullReviewReopened)
	assert.Equal(t, []string{"auto:" + h4 + ":8"}, p.lastIDs())
	assert.Len(t, p.requests(), 5, "the same reopen twice starts one round")
	p.answer(pullFine)
	p.setClosed(true)
	p.setClosed(false)
	assert.Equal(t, []string{"auto:" + h4 + ":9"}, p.lastIDs(), "a reopen after a finished round at this head")
	p.answer(pullFine)

	// a reopen whose close was missed still starts one round; the same reopen counts once, also when the gate stops it
	p.reopenMissedClose()
	assert.Equal(t, []string{"auto:" + h4 + ":10"}, p.lastIDs())
	assert.Len(t, p.requests(), 7)
	p.answer(pullFine)
	p.setTitle("WIP: due")
	p.reopenMissedClose()
	assert.EqualValues(t, 11, p.row().AutoSeq)
	assert.Equal(t, anorak_model.PullReviewDraft, p.row().State)
	p.setTitle("due")
	assert.Equal(t, []string{"auto:" + h4 + ":12"}, p.lastIDs())
	p.answer(pullFine)

	// a new base branch: the same merge base changes nothing, another one reviews the whole pull request again
	master, err := revParseCommit(p.ctx, p.repo, "refs/heads/master")
	require.NoError(t, err)
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/due-same", master).WithRepo(p.repo).Run(p.ctx))
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/due-other", h1).WithRepo(p.repo).Run(p.ctx))
	p.pr.BaseBranch = "due-same"
	p.due(anorak_model.PullReviewRetargeted)
	assert.Len(t, p.requests(), 8)
	assert.Equal(t, anorak_model.PullReviewBase{Branch: "due-same", MergeBase: p.row().Base.MergeBase}, p.row().Base)
	p.pr.BaseBranch = "due-other"
	p.due(anorak_model.PullReviewRetargeted)
	assert.Equal(t, []string{"auto:" + h4 + ":13"}, p.lastIDs())
	assert.Equal(t, anorak_model.PullReviewBase{Branch: "due-other", MergeBase: h1, Seq: 1}, p.row().Base)
	assert.Equal(t, h1, p.requests()[8].BaseSHA, "the whole pull request on its new base")

	// a merge and an auto-merge stop the running round too
	p.lastStop(func() { (&Notifier{}).MergePullRequest(p.ctx, p.user, p.pr) })
	p.start("comment:1", false, anorak_model.PullReviewCommand)
	p.lastStop(func() { (&Notifier{}).AutoMergePullRequest(p.ctx, p.user, p.pr) })
}

// reopenMissedClose writes a reopen's comment, as Gitea does, and runs its hook twice, its close never seen.
func (p *pullRoundTest) reopenMissedClose() {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	_, err := issues_model.CreateComment(p.ctx, &issues_model.CreateCommentOptions{Type: issues_model.CommentTypeReopen, Doer: p.user, Repo: p.repo, Issue: issue})
	require.NoError(p.t, err)
	p.due(anorak_model.PullReviewReopened)
	p.due(anorak_model.PullReviewReopened)
}

// lastStop runs a hook over a running round and checks it stopped it as closed.
func (p *pullRoundTest) lastStop(hook func()) {
	p.t.Helper()
	require.True(p.t, pullRoundRuns(p.pullTask()))
	hook()
	stops := p.events(agent.KindTaskStopped)
	require.NotEmpty(p.t, stops)
	var stop agent.TaskStopped
	require.NoError(p.t, json.Unmarshal(stops[len(stops)-1].Data, &stop))
	assert.Equal(p.t, "pull_closed", stop.Reason)
	assert.False(p.t, pullRoundRuns(p.pullTask()))
	assert.Equal(p.t, anorak_model.PullReviewClosed, p.row().State)
}

// TestPullReviewPushWithdraws: a push withdraws the approvals the reviewer gave, also while the repo's reviews are off,
// and leaves a person's own; with reviews off the row and the new head's check stay as they were.
func TestPullReviewPushWithdraws(t *testing.T) {
	p := newPullRoundTest(t)
	onlyReviewer(t, p)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_approves": true})
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)
	p.due(anorak_model.PullReviewOpened)
	p.answer(pullFine)
	approved := p.posted()[0]
	require.True(t, approved.Approved)
	require.NoError(t, p.pr.LoadIssue(p.ctx))
	own, err := issues_model.CreateReview(p.ctx, issues_model.CreateReviewOptions{
		Type: issues_model.ReviewTypeApprove, Issue: p.pr.Issue, Reviewer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 40}), CommitID: h0,
	})
	require.NoError(t, err)

	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews": false})
	h1 := p.commitFile(h0, "due.txt", "one\n")
	p.push(h1)
	p.due(anorak_model.PullReviewPushed)
	assert.True(t, p.review(approved.ReviewID).Dismissed)
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: approved.ReviewID, Type: issues_model.CommentTypeDismissReview, Content: "New commits arrived after this approval"})
	assert.False(t, p.review(own.ID).Dismissed, "a person's own approval stays")
	assert.Equal(t, h0, p.row().WantedHead)
	s, err := latestReviewStatus(p.ctx, p.repo.ID, h1)
	require.NoError(t, err)
	assert.Nil(t, s, "no status on a new head while reviews are off")
	n, err := db.GetEngine(p.ctx).Where("pull_id = ?", p.pr.ID).Count(new(anorak_model.PullReview))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
}
