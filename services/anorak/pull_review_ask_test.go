// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// comment writes a plain comment by u on the pull request and runs its hook, unless the hook is lost.
func (p *pullRoundTest) comment(u *user_model.User, body string, hook bool) *issues_model.Comment {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	c, err := issues_model.CreateComment(p.ctx, &issues_model.CreateCommentOptions{Type: issues_model.CommentTypeComment, Doer: u, Repo: p.repo, Issue: issue, Content: body})
	require.NoError(p.t, err)
	if hook {
		p.commentHook(c)
	}
	return c
}

// commentHook runs the comment hook's work for c, the pull request read afresh as a hook gets it.
func (p *pullRoundTest) commentHook(c *issues_model.Comment) {
	p.t.Helper()
	p.pr.Issue = nil
	require.NoError(p.t, pullReviewComments(p.ctx, p.pr, c.ID))
}

// TestPullReviewCommand: a writer's /review asks for a full round once, a reader's and the reviewer's own do nothing,
// requests during a round are answered by one round after it, and the bookmark moves past every comment it read.
func TestPullReviewCommand(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)

	// opened before reviews were on: not reviewed, and the hook's own comment makes the row and asks
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: p.pr.IssueID})
	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews_since": issue.CreatedUnix + 1})
	c := p.comment(p.user, "/review", false)
	(&Notifier{}).CreateIssueComment(p.ctx, p.user, p.repo, issue, c, nil)
	require.Len(t, p.requests(), 1)
	assert.Equal(t, []string{pullCommentID(c.ID)}, p.lastIDs())
	assert.True(t, p.requests()[0].Pull.Full)
	assert.Equal(t, c.ID, p.row().CommentsThrough)
	p.answer(pullFine)

	// passed over: a reader's, the reviewer's own, a lookalike word, and a plain comment
	p.comment(reader, "/review please", true)
	marked := p.comment(p.user, "/review", false)
	require.NoError(t, db.Insert(p.ctx, &anorak_model.AgentMadeComment{CommentID: marked.ID, IssueID: p.pr.IssueID, RepoID: p.repo.ID, Source: "reviewer", Kind: anorak_model.MadeCommentCode}))
	last := p.comment(p.user, "/reviewing\n/review", true)
	assert.Len(t, p.requests(), 1)
	assert.Equal(t, last.ID, p.row().CommentsThrough, "past every comment it read")

	// two while a round runs: one round after it, standing for both, the bookmark past both in one call
	p.comment(p.user, "/review", true)
	require.Len(t, p.requests(), 2)
	first := p.comment(p.user, "/review", false)
	second := p.comment(p.user, "/review again", true)
	row := p.row()
	assert.Equal(t, second.ID, row.CommentsThrough)
	assert.Equal(t, []string{pullCommentID(first.ID), pullCommentID(second.ID)}, row.Request.IDs)
	p.answer(pullFine)
	require.Len(t, p.requests(), 3)
	assert.Equal(t, []string{pullCommentID(first.ID), pullCommentID(second.ID)}, p.lastIDs())
	p.answer(pullFine)

	// a push and a /review while a round runs: one full round at the new head, the push's late hook adding none
	p.comment(p.user, "/review", true)
	require.Len(t, p.requests(), 4)
	h1 := p.commitFile(h0, "command.txt", "one\n")
	p.push(h1)
	p.comment(p.user, "/review", true)
	p.due(anorak_model.PullReviewPushed)
	require.Len(t, p.requests(), 5)
	assert.Equal(t, h1, p.requests()[4].HeadSHA)
	assert.True(t, p.requests()[4].Pull.Full)
	p.answer(pullFine)

	// its hook lost: the pass answers it once
	lost := p.comment(p.user, "/review", false)
	p.pass()
	require.Len(t, p.requests(), 6)
	assert.Equal(t, []string{pullCommentID(lost.ID)}, p.lastIDs())
	p.answer(pullFine)
	p.pass()
	assert.Len(t, p.requests(), 6)

	// a comment that commits after a higher one's hook moved the bookmark past it: its own hook still asks, once
	late := p.comment(p.user, "/review", false)
	row = p.row()
	row.CommentsThrough = late.ID + 1
	require.NoError(t, anorak_model.SavePullReview(p.ctx, row, "comments_through"))
	p.commentHook(late)
	require.Len(t, p.requests(), 7)
	p.answer(pullFine)
	p.commentHook(late)
	assert.Len(t, p.requests(), 7, "once per ID")

	// a closed pull request's is passed over
	p.setClosed(true)
	closed := p.comment(p.user, "/review", true)
	assert.Nil(t, p.row().Request)
	assert.Equal(t, closed.ID, p.row().CommentsThrough)
}

// ask is Review again (review) or the yes (yes) by u for head under key, the pull request read afresh.
func (p *pullRoundTest) ask(u *user_model.User, action, head, key string) (*PullReviewAnswer, error) {
	p.t.Helper()
	p.pr.Issue = nil
	return AskPullReviewAs(p.ctx, u, p.repo, p.pr, action, head, key)
}

// TestPullReviewYes: a writer's yes, for the head they saw, lets a fork's pull request by a reader be reviewed until it
// is closed, its later pushes included, and its author ask for reviews; Review again and the yes answer once per key,
// refuse a moved head, a reused key and the wrong state, and a request the gate holds waits until it can start.
func TestPullReviewYes(t *testing.T) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	author := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	_, err := db.GetEngine(p.ctx).ID(p.pr.ID).Cols("head_repo_id").Update(&issues_model.PullRequest{HeadRepoID: 4})
	require.NoError(t, err)
	_, err = db.GetEngine(p.ctx).ID(p.pr.IssueID).Cols("poster_id").Update(&issues_model.Issue{PosterID: author.ID})
	require.NoError(t, err)
	p.pr = unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: p.pr.ID})
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)
	p.due(anorak_model.PullReviewOpened)
	require.Equal(t, anorak_model.PullReviewWaiting, p.row().State)
	code := agentErrCode

	// before the yes: its author can't give it, nor ask, and their /review is ignored
	_, err = p.ask(author, PullReviewYes, h0, "a1")
	assert.Equal(t, "forbidden", code(err))
	_, err = p.ask(author, PullReviewAgain, h0, "a2")
	assert.Equal(t, "state", code(err))
	p.comment(author, "/review", true)
	assert.Nil(t, p.row().Request)

	// a yes for the head before a push is refused and records nothing
	h1 := p.commitFile(h0, "yes.txt", "one\n")
	p.push(h1)
	_, err = p.ask(p.user, PullReviewYes, h0, "w1")
	assert.Equal(t, "moved", code(err))
	assert.Zero(t, p.row().ClearedBy)

	// at the head: recorded and reviewed, the round standing for the key and the transition
	yes, err := p.ask(p.user, PullReviewYes, h1, "w2")
	require.NoError(t, err)
	assert.Equal(t, &PullReviewAnswer{State: anorak_model.PullReviewRunning}, yes)
	row := p.row()
	assert.Equal(t, p.user.ID, row.ClearedBy)
	assert.Equal(t, h1, row.ClearedHead)
	ids := p.lastIDs()
	require.Len(t, ids, 2)
	assert.Regexp(t, `^key:[0-9a-f]{64}$`, ids[0])
	assert.Equal(t, fmt.Sprintf("auto:%s:%d", h1, row.AutoSeq), ids[1])

	// a retry answers the same and starts nothing; the key with another action is refused; the pass adds no round
	again, err := p.ask(p.user, PullReviewYes, h1, "w2")
	require.NoError(t, err)
	assert.Equal(t, yes, again)
	_, err = p.ask(p.user, PullReviewAgain, h1, "w2")
	assert.Equal(t, "idempotency_key_reused", code(err))
	_, err = p.ask(p.user, PullReviewYes, h1, "w3")
	assert.Equal(t, "state", code(err), "it isn't waiting any more")
	p.answer(pullFine)
	p.pass()
	require.Len(t, p.requests(), 1)

	// the yes covers its author's /review and later pushes: not reviewed with Review new commits off, else reviewed
	p.comment(author, "/review", true)
	require.Len(t, p.requests(), 2)
	p.answer(pullFine)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_new_commits_off": true})
	h2 := p.commitFile(h1, "yes.txt", "two\n")
	p.push(h2)
	p.due(anorak_model.PullReviewPushed)
	assert.Equal(t, anorak_model.PullReviewNotReviewed, p.row().State)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_new_commits_off": false})
	h3 := p.commitFile(h2, "yes.txt", "three\n")
	p.push(h3)
	p.due(anorak_model.PullReviewPushed)
	require.Len(t, p.requests(), 3)
	p.answer(pullFine)

	// two Review again during one round: one round after it, the second already queued, a retry of either starting none
	p.comment(p.user, "/review", true)
	require.Len(t, p.requests(), 4)
	first, err := p.ask(p.user, PullReviewAgain, h3, "r1")
	require.NoError(t, err)
	assert.Equal(t, &PullReviewAnswer{State: anorak_model.PullReviewRunning, Queued: true}, first)
	second, err := p.ask(p.user, PullReviewAgain, h3, "r2")
	require.NoError(t, err)
	assert.True(t, second.AlreadyQueued)
	p.answer(pullFine)
	require.Len(t, p.requests(), 5)
	assert.Len(t, p.lastIDs(), 2)
	p.answer(pullFine)
	replay, err := p.ask(p.user, PullReviewAgain, h3, "r1")
	require.NoError(t, err)
	assert.Equal(t, first, replay)
	assert.Len(t, p.requests(), 5)

	// closed and reopened while reviews were off, both hooks lost: waiting again, its author's /review ignored
	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews": false})
	p.setClosedUnseen(true)
	p.setClosedUnseen(false)
	setRepoReviews(t, p.agentsFixture, map[string]any{"pull_reviews": true})
	p.comment(author, "/review", true)
	p.pass()
	assert.Equal(t, anorak_model.PullReviewWaiting, p.row().State)
	assert.Nil(t, p.row().Request)
	assert.Len(t, p.requests(), 5)

	// an older host: the yes waits as host_update, and the pass starts it once the host is updated
	p.setHost("2.1.0", agent.ExtensionReviewTurns)
	held, err := p.ask(p.user, PullReviewYes, h3, "w4")
	require.NoError(t, err)
	assert.Equal(t, &PullReviewAnswer{State: anorak_model.PullReviewHostUpdate, Queued: true}, held)
	p.setHost("2.1.0", agent.ExtensionReviewTurns, agent.ExtensionPullReviews)
	p.pass()
	assert.Len(t, p.requests(), 6)
}
