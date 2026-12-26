// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	pull_service "gitea.dev/services/pull"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// newPullReplyTest is a pull request whose reviewer posted a review with two code comments, each starting a
// conversation; it gives them.
func newPullReplyTest(t *testing.T) (*pullRoundTest, *issues_model.Comment, *issues_model.Comment) {
	p := newPullPassTest(t)
	p.onlyPull()
	onlyReviewer(t, p)
	h0, err := pullHead(p.ctx, p.repo, p.pr)
	require.NoError(t, err)
	p.push(p.commitFile(h0, "post.txt", postLines))
	p.start("comment:1", false, anorak_model.PullReviewCommand)
	p.answer(&agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "Two.", Findings: []agent.ReviewFinding{
		{Severity: "high", File: "post.txt", Line: 2, Text: "Shout."},
		{Severity: "low", File: "post.txt", Line: 6, Text: "Quiet."},
	}})
	posted := p.posted()
	require.Len(t, posted, 1)
	require.Len(t, posted[0].Comments, 2)
	return p, unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: posted[0].Comments[0]}),
		unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: posted[0].Comments[1]})
}

// reply writes u's reply in first's conversation, as Gitea's Reply does, and runs its hook unless it is lost.
func (p *pullRoundTest) reply(u *user_model.User, first *issues_model.Comment, body string, hook bool) *issues_model.Comment {
	p.t.Helper()
	issue := unittest.AssertExistsAndLoadBean(p.t, &issues_model.Issue{ID: p.pr.IssueID})
	c, err := issues_model.CreateComment(p.ctx, &issues_model.CreateCommentOptions{
		Type: issues_model.CommentTypeCode, Doer: u, Repo: p.repo, Issue: issue, Content: body,
		TreePath: first.TreePath, LineNum: first.Line, ReviewID: first.ReviewID, CommitSHA: first.CommitSHA,
	})
	require.NoError(p.t, err)
	if hook {
		p.commentHook(c)
	}
	return c
}

func (p *pullRoundTest) replyAsks() (out []agent.PullReplyRequested) {
	for _, e := range p.events(agent.KindPullReplyRequested) {
		var d agent.PullReplyRequested
		require.NoError(p.t, json.Unmarshal(e.Data, &d))
		out = append(out, d)
	}
	return out
}

func (p *pullRoundTest) conv(first *issues_model.Comment) *anorak_model.PullConversation {
	c, has, err := anorak_model.GetPullConversation(p.ctx, p.pr.ID, first.ID)
	require.NoError(p.t, err)
	require.True(p.t, has)
	return c
}

// replyTurn runs the queued reply turn to its end with text, if any, and settles as the queue would.
func (p *pullRoundTest) replyTurn(text string) string {
	p.t.Helper()
	turn := p.replyTurnOnly(text)
	require.NoError(p.t, settlePullReview(p.ctx, p.pr.ID))
	return turn
}

// replyTurnOnly is replyTurn without the queue's settling, as when the queue lost it.
func (p *pullRoundTest) replyTurnOnly(text string) string {
	p.t.Helper()
	lease, err := DispatchAgentTurn(p.ctx, p.host)
	require.NoError(p.t, err)
	require.NotNil(p.t, lease)
	require.NotNil(p.t, lease.Review.Pull.Reply, "a reply turn")
	var batch []RunnerEvent
	if text != "" {
		batch = append(batch, runnerEvent(agent.KindPullReplied, lease.Turn, agent.PullReplied{Text: text}))
	}
	_, err = IngestRunnerBatch(p.ctx, p.repo, p.pullTask().Index, p.host.ID, lease.Attempt, lease.Gen, append(batch, runnerEvent(agent.KindTurnCompleted, lease.Turn, agent.TurnCompleted{})))
	require.NoError(p.t, err)
	return lease.Turn
}

func (p *pullRoundTest) repliesPosted() (out []agent.PullReplyPosted) {
	for _, e := range p.events(agent.KindPullReplyPosted) {
		var d agent.PullReplyPosted
		require.NoError(p.t, json.Unmarshal(e.Data, &d))
		out = append(out, d)
	}
	return out
}

// agentReplies counts the replies a reviewer agent posted on the pull request.
func (p *pullRoundTest) agentReplies() int64 {
	n, err := db.GetEngine(p.ctx).Where(builder.Eq{"issue_id": p.pr.IssueID, "kind": anorak_model.MadeCommentReply}).Count(new(anorak_model.AgentMadeComment))
	require.NoError(p.t, err)
	return n
}

// TestPullReviewReplies: a writer's reply in the reviewer's conversation gets one reply turn on that reviewer with the
// thread; a reader's reply, a reply in a person's conversation and an agent-made one start nothing; replies and a
// /review written while a reply turn runs are all recorded at once, the round goes first, then each conversation gets
// its own turn, one at a time, the newer replies answered next; the reviewer's own reply seen before its marker starts
// nothing.
func TestPullReviewReplies(t *testing.T) {
	p, first, second := newPullReplyTest(t)
	reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	review := p.requests()[0]

	r1 := p.reply(p.user, first, "Why?", true)
	asks := p.replyAsks()
	require.Len(t, asks, 1)
	assert.Equal(t, r1.ID, asks[0].CommentID)
	assert.Equal(t, r1.ID, asks[0].Through)
	assert.Equal(t, "post.txt", asks[0].Path)
	assert.Equal(t, 2, asks[0].Line)
	require.Len(t, asks[0].Thread, 2)
	assert.Equal(t, agent.PullThreadComment{Author: p.user.Name + " (agent)", Text: "Shout."}, asks[0].Thread[0])
	assert.Equal(t, agent.PullThreadComment{Author: p.user.Name, Text: "Why?"}, asks[0].Thread[1])
	turns, err := pullReplyTurns(p.ctx, p.pullTask())
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, review.BaseSHA, turns[0].Review.BaseSHA, "the range the conversation was posted at")
	assert.Equal(t, review.HeadSHA, turns[0].Review.HeadSHA)
	assert.Equal(t, p.a.ID, reviewerOf(turns[0]).ID)
	assert.Equal(t, anorak_model.PullConversation{
		ID: p.conv(first).ID, RepoID: p.repo.ID, PullID: p.pr.ID, FirstCommentID: first.ID, ReviewerID: p.a.ID,
		DueCommentID: r1.ID, Through: r1.ID, TurnID: turns[0].TurnID,
	}, *p.conv(first))

	// none of these is a reply that asks; the bookmark moves past each
	p.reply(reader, second, "Mine?", true)
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: p.pr.IssueID})
	own, err := issues_model.CreateReview(p.ctx, issues_model.CreateReviewOptions{Type: issues_model.ReviewTypeComment, Issue: issue, Reviewer: p.user})
	require.NoError(t, err)
	mine := p.reply(p.user, &issues_model.Comment{TreePath: "post.txt", Line: 7, ReviewID: own.ID}, "Note.", true)
	p.reply(p.user, mine, "Reply to my note.", true)
	made := p.reply(p.user, second, "Agent text.", false)
	require.NoError(t, db.Insert(p.ctx, &anorak_model.AgentMadeComment{CommentID: made.ID, IssueID: p.pr.IssueID, RepoID: p.repo.ID, Source: "reviewer", Kind: anorak_model.MadeCommentReply}))
	p.commentHook(made)
	assert.Equal(t, made.ID, p.row().CommentsThrough)
	_, has, err := anorak_model.GetPullConversation(p.ctx, p.pr.ID, second.ID)
	require.NoError(t, err)
	assert.False(t, has)

	// while the reply turn runs: two replies and a /review, all recorded at once
	r2 := p.reply(p.user, first, "And?", true)
	r3 := p.reply(p.user, second, "Hm?", true)
	ask := p.comment(p.user, "/review", true)
	assert.Equal(t, ask.ID, p.row().CommentsThrough)
	assert.Equal(t, r2.ID, p.conv(first).DueCommentID)
	assert.Equal(t, r3.ID, p.conv(second).DueCommentID)
	assert.Len(t, p.replyAsks(), 1)
	assert.Len(t, p.requests(), 1, "the round waits for the reply turn")
	assert.Equal(t, anorak_model.PullReviewDue, p.row().State)

	// the answer is posted once, marked, in its conversation; the round goes first
	p.replyTurn("Because.")
	posted := p.repliesPosted()
	require.Len(t, posted, 1)
	assert.Equal(t, turns[0].TurnID, posted[0].Turn)
	answer := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: posted[0].CommentID})
	assert.Equal(t, issues_model.CommentTypeCode, answer.Type)
	assert.Equal(t, "Because.", answer.Content)
	assert.Equal(t, p.user.ID, answer.PosterID)
	assert.Equal(t, []any{first.ReviewID, first.TreePath, first.Line}, []any{answer.ReviewID, answer.TreePath, answer.Line})
	assert.Equal(t, anorak_model.MadeCommentReply, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentMadeComment{CommentID: answer.ID}).Kind)
	assert.Equal(t, anorak_model.PullConversation{
		ID: p.conv(first).ID, RepoID: p.repo.ID, PullID: p.pr.ID, FirstCommentID: first.ID, ReviewerID: p.a.ID, DueCommentID: r2.ID, Through: r1.ID,
	}, *p.conv(first))
	require.Len(t, p.requests(), 2)
	assert.Equal(t, []string{pullCommentID(ask.ID)}, p.lastIDs())
	p.commentHook(answer)
	assert.Equal(t, r2.ID, p.conv(first).DueCommentID, "an agent's reply starts nothing")

	// after the round, the oldest due reply goes first, with the newer thread, then the other conversation's
	p.answer(pullFine)
	asks = p.replyAsks()
	require.Len(t, asks, 2)
	assert.Equal(t, r2.ID, asks[1].CommentID)
	assert.Equal(t, []agent.PullThreadComment{{Author: p.user.Name, Text: "And?"}, {Author: p.user.Name + " (agent)", Text: "Because."}}, asks[1].Thread[2:])
	p.replyTurn("")
	asks = p.replyAsks()
	require.Len(t, asks, 3)
	assert.Equal(t, r3.ID, asks[2].CommentID)
	p.replyTurn("")
	assert.Zero(t, p.conv(first).DueCommentID)
	assert.Zero(t, p.conv(second).DueCommentID)
	assert.Equal(t, r3.ID, p.conv(second).Through)
	assert.Equal(t, int64(2), p.agentReplies(), "the one posted and the agent-made one written above")
}

// TestPullReviewReplyRecovery: an answer the queue never posted is posted by the pass once, and while it waits the
// reviewer's own reply seen before its marker is passed over; a reply posted before a crash lost its event is only
// journaled; a dropped reply changes no state.
func TestPullReviewReplyRecovery(t *testing.T) {
	p, first, _ := newPullReplyTest(t)
	r := p.reply(p.user, first, "Why?", true)
	p.replyTurnOnly("Because.")
	p.reply(p.user, first, "Because.", true)
	assert.Equal(t, r.ID, p.conv(first).DueCommentID)
	p.pass()
	p.pass()
	require.Len(t, p.repliesPosted(), 1)
	assert.Equal(t, int64(1), p.agentReplies())

	p.reply(p.user, first, "Sure?", true)
	turn := p.replyTurnOnly("Yes.")
	issue := unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: p.pr.IssueID})
	require.NoError(t, issue.LoadRepo(p.ctx))
	c, err := pull_service.PostAgentReply(p.ctx, &pull_service.AgentReply{Doer: p.user, Issue: issue, First: first, Content: "Yes.", Marker: &anorak_model.AgentMadeComment{
		IssueID: p.pr.IssueID, RepoID: p.repo.ID, Source: anorak_model.MadeCommentReviewer, TaskID: p.pullTask().ID, TaskIndex: p.pullTask().Index, TurnID: turn, Kind: anorak_model.MadeCommentReply,
	}})
	require.NoError(t, err)
	p.pass()
	posted := p.repliesPosted()
	require.Len(t, posted, 2)
	assert.Equal(t, agent.PullReplyPosted{Turn: turn, CommentID: c.ID}, posted[1])
	assert.Equal(t, int64(2), p.agentReplies())

	p.reply(p.user, first, "Bye?", true)
	turn = p.replyTurnOnly("Bye.")
	state := p.row().State
	p.setClosedUnseen(true)
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	assert.Equal(t, agent.PullReplyPosted{Turn: turn, Reason: agent.PullDropClosed}, p.repliesPosted()[2])
	assert.Equal(t, state, p.row().State, "a dropped reply changes no state")
	assert.Equal(t, int64(2), p.agentReplies())
}

// TestPullReviewReplyPass: a reply whose hook was lost is recorded and answered by the pass once; at the day's limit a
// reply stays due.
func TestPullReviewReplyPass(t *testing.T) {
	p, first, _ := newPullReplyTest(t)
	r := p.reply(p.user, first, "Lost?", false)
	p.pass()
	asks := p.replyAsks()
	require.Len(t, asks, 1)
	assert.Equal(t, r.ID, asks[0].CommentID)
	p.pass()
	assert.Len(t, p.replyAsks(), 1)
	p.replyTurn("")

	task := p.pullTask()
	turn := &anorak_model.AgentTurn{
		OwnerID: p.repo.OwnerID, RepoID: p.repo.ID, TaskID: task.ID, Mode: agent.PhaseReview, StartedUnix: time.Now().Unix(), EndedUnix: time.Now().Unix(),
		Review: &agent.ReviewRange{Pull: &agent.PullReview{Reply: &agent.PullReply{CommentID: 1}}},
	}
	for range maxPullRepliesPerDay - 1 {
		turn.ID, turn.TurnID = 0, newAgentID()
		require.NoError(t, db.Insert(p.ctx, turn))
	}
	late := p.reply(p.user, first, "Over the limit?", true)
	assert.Len(t, p.replyAsks(), 1)
	assert.Equal(t, late.ID, p.conv(first).DueCommentID)
	assert.Empty(t, p.conv(first).TurnID)
}
