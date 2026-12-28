// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"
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
	"xorm.io/builder"
)

// commitFile makes a commit on parent that writes content to path.
func (p *pullRoundTest) commitFile(parent, path, content string) string {
	p.t.Helper()
	git := func(cmd *gitcmd.Command) string {
		out, _, err := cmd.WithRepo(p.repo).RunStdString(p.ctx)
		require.NoError(p.t, err)
		return strings.TrimSpace(out)
	}
	blob := git(gitcmd.NewCommand("hash-object", "-w", "--stdin").WithStdinBytes([]byte(content)))
	entries := git(gitcmd.NewCommand("ls-tree").AddDynamicArguments(parent + "^{tree}"))
	var lines []string
	for line := range strings.SplitSeq(entries, "\n") {
		if line != "" && !strings.HasSuffix(line, "\t"+path) {
			lines = append(lines, line)
		}
	}
	lines = append(lines, "100644 blob "+blob+"\t"+path)
	tree := git(gitcmd.NewCommand("mktree").WithStdinBytes([]byte(strings.Join(lines, "\n") + "\n")))
	return git(gitcmd.NewCommand("commit-tree").AddOptionValues("-m", "write "+path).AddOptionValues("-p", parent).AddDynamicArguments(tree).
		AddConfig("user.name", "t").AddConfig("user.email", "t@t"))
}

// posted are the task's pull.review_posted, oldest first.
func (p *pullRoundTest) posted() (out []agent.PullReviewPosted) {
	for _, e := range p.events(agent.KindPullReviewPosted) {
		var d agent.PullReviewPosted
		require.NoError(p.t, json.Unmarshal(e.Data, &d))
		out = append(out, d)
	}
	return out
}

func (p *pullRoundTest) review(id int64) *issues_model.Review {
	return unittest.AssertExistsAndLoadBean(p.t, &issues_model.Review{ID: id})
}

// agentReviews counts the reviews a reviewer agent posted on the pull request.
func (p *pullRoundTest) agentReviews() int64 {
	n, err := db.GetEngine(p.ctx).Where(builder.Eq{"issue_id": p.pr.IssueID, "kind": anorak_model.MadeCommentReview}).Count(new(anorak_model.AgentMadeComment))
	require.NoError(p.t, err)
	return n
}

func onlyReviewer(t *testing.T, p *pullRoundTest) {
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_reviewers": fmt.Sprintf("[%d]", p.a.ID)})
}

var postLines = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"

// TestPullReviewPost: an answer becomes the person's review once, its findings on the reviewed lines with marker and
// suggestion rows, the rest in the summary, the person's own draft untouched; an answer for an older head is a plain
// review with its comments outdated; one for a closed pull request is dropped; nothing is posted while the switch is off.
func TestPullReviewPost(t *testing.T) {
	p := newPullRoundTest(t)
	onlyReviewer(t, p)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_approves": true})
	h0, _ := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	h1 := p.commitFile(h0, "post.txt", postLines)
	p.push(h1)
	person := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	require.NoError(t, p.pr.LoadIssue(p.ctx))
	draft, err := issues_model.CreateReview(p.ctx, issues_model.CreateReviewOptions{Type: issues_model.ReviewTypePending, Issue: p.pr.Issue, Reviewer: person, CommitID: h1})
	require.NoError(t, err)

	p.start("comment:1", false, anorak_model.PullReviewCommand)
	suggestion := "TWO\nTHREE"
	turn, _ := p.answer(&agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "Two things.", Findings: []agent.ReviewFinding{
		{Severity: "high", File: "post.txt", Line: 2, EndLine: 3, Text: "Shout.", Suggestion: &suggestion},
		{Severity: "medium", File: "post.txt", Line: 40, Text: "Past the end."},
		{Severity: "low", Text: "Docs."},
	}})
	posted := p.posted()
	require.Len(t, posted, 1)
	d := posted[0]
	assert.Equal(t, turn, d.Turn)
	assert.Equal(t, h1, d.Head)
	assert.False(t, d.Approved, "Changes needed is never an approval")
	review := p.review(d.ReviewID)
	assert.Equal(t, issues_model.ReviewTypeComment, review.Type)
	assert.Equal(t, int64(2), review.ReviewerID)
	assert.Equal(t, h1, review.CommitID)
	assert.Equal(t, issues_model.ReviewTypePending, p.review(draft.ID).Type, "the person's draft stays theirs")
	timeline := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: review.ID, Type: issues_model.CommentTypeReview})
	assert.Contains(t, timeline.Content, "Two things.\n\nAlso:\n- **Medium** `post.txt:40`: Past the end.\n- **Low**: Docs.")
	require.Len(t, d.Comments, 1)
	code := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: d.Comments[0]})
	assert.Equal(t, "post.txt", code.TreePath)
	assert.Equal(t, int64(3), code.Line, "on the range's last line")
	assert.Equal(t, "Shout.", code.Content)
	assert.False(t, code.Invalidated)
	assert.Contains(t, code.Patch, "+three")
	markers, err := anorak_model.AgentMadeCommentsOfTurn(p.ctx, p.pullTask().ID, turn)
	require.NoError(t, err)
	require.Len(t, markers, 2)
	commits, err := countCommits(p.ctx, p.repo, p.requests()[0].BaseSHA, h1)
	require.NoError(t, err)
	assert.Equal(t, &anorak_model.AgentMadeComment{
		ID: markers[0].ID, CommentID: timeline.ID, ReviewID: review.ID, IssueID: p.pr.IssueID, RepoID: p.repo.ID, Source: "reviewer",
		TaskID: p.pullTask().ID, TaskIndex: p.pullTask().Index, TurnID: turn, Engine: "claude", Kind: "review",
		Verdict: "changes_needed", High: 1, Medium: 1, Low: 1, BaseSHA: p.requests()[0].BaseSHA, HeadSHA: h1, Commits: commits, CreatedUnix: markers[0].CreatedUnix,
	}, markers[0])
	assert.Equal(t, "high", markers[1].Severity)
	s := unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{CommentID: code.ID})
	assert.Equal(t, []string{"two", "three"}, s.OldLines)
	assert.Equal(t, []string{"one"}, s.BeforeLines)
	assert.Equal(t, []string{"four", "five", "six"}, s.AfterLines)
	assert.Equal(t, []string{"TWO", "THREE"}, s.NewLines)
	assert.Equal(t, h1, s.CommitSHA)
	row := p.row()
	assert.False(t, row.AnswersDue)
	assert.False(t, row.StatusDue, "its check is written")
	p.assertStatus(h1, "failure", "Changes needed · 1 High finding open")
	assert.Equal(t, []anorak_model.PullReviewer{{ID: p.a.ID, Head: h1, Turn: turn}}, row.Reviewers)

	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	assert.Len(t, p.posted(), 1, "posted once")
	assert.Equal(t, int64(1), p.agentReviews())

	// two answers wait while the switch is off, then a push came; posted in order, as plain reviews of their commits
	p.start("comment:2", false, anorak_model.PullReviewCommand)
	mock := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	turn1, _ := p.answer(pullFine)
	mock()
	assert.Len(t, p.posted(), 1, "nothing while the switch is off")
	assert.True(t, p.row().AnswersDue)
	h2 := p.commitFile(h1, "post.txt", strings.Replace(postLines, "three", "3", 1))
	p.push(h2)
	p.start("comment:3", false, anorak_model.PullReviewCommand)
	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	turn2, _ := p.answer(&agent.ReviewCompleted{Verdict: agent.VerdictSignOff, Summary: "Fine.", Findings: []agent.ReviewFinding{{Severity: "low", File: "post.txt", Line: 3, Text: "Still loud."}}, StillOpen: []string{}})
	switchedOff()
	h3 := p.commitFile(h2, "post.txt", strings.Replace(postLines, "three", "drei", 1))
	p.push(h3)
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	posted = p.posted()
	require.Len(t, posted, 3)
	assert.Equal(t, []string{turn1, turn2}, []string{posted[1].Turn, posted[2].Turn}, "in order")
	assert.False(t, posted[1].Approved || posted[2].Approved, "the head moved on: plain reviews")
	assert.Equal(t, h2, p.review(posted[2].ReviewID).CommitID)
	outdated := unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ID: posted[2].Comments[0]})
	assert.True(t, outdated.Invalidated, "its line changed since")
	assert.Contains(t, outdated.Patch, "+3", "cut from the reviewed commits")

	// a posting that committed before a crash: only journaled
	p.start("comment:4", false, anorak_model.PullReviewCommand)
	switchedOff = test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	turn4, _ := p.answer(pullFine)
	switchedOff()
	task := p.pullTask()
	turnRow, _, err := anorak_model.GetAgentTurn(p.ctx, turn4)
	require.NoError(t, err)
	_, err = postPullReview(p.ctx, p.repo, p.pr, p.row(), task, turnRow, person)
	require.NoError(t, err)
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	assert.Equal(t, int64(4), p.agentReviews(), "nothing posted twice")
	assert.Equal(t, turn4, p.posted()[3].Turn)

	// a close between the answer and its posting
	p.start("comment:5", false, anorak_model.PullReviewCommand)
	switchedOff = test.MockVariableValue(&setting.AnorakAgents.PullReviews, false)
	turn5, _ := p.answer(pullFine)
	switchedOff()
	require.NoError(t, issues_model.UpdateIssueCols(p.ctx, &issues_model.Issue{ID: p.pr.IssueID, IsClosed: true}, "is_closed"))
	p.pr.Issue = nil
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	drops := p.events(agent.KindPullReviewDropped)
	require.Len(t, drops, 1)
	assert.JSONEq(t, fmt.Sprintf(`{"turn":%q,"reason":"closed"}`, turn5), string(drops[0].Data))
	assert.Equal(t, anorak_model.PullReviewClosed, p.row().State)
	require.NoError(t, settlePullReview(p.ctx, p.pr.ID))
	assert.Len(t, p.events(agent.KindPullReviewDropped), 1, "never tried again")
	assert.Equal(t, int64(4), p.agentReviews())
}

// TestPullReviewApprovals: Looks good approves only when its posting completes a round at the head now, never on the
// person's own pull request; a new round, a later Changes needed and a head that moved while posting withdraw it.
func TestPullReviewApprovals(t *testing.T) {
	p := newPullRoundTest(t)
	setRepoReviews(t, p.agentsFixture, map[string]any{"review_approves": true})
	require.NoError(t, db.Insert(p.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: p.host.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	h0, _ := revParseCommit(p.ctx, p.repo, p.pr.GetGitHeadRefName())
	h1 := p.commitFile(h0, "post.txt", postLines)
	p.push(h1)

	p.start("comment:1", false, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	assert.False(t, p.posted()[0].Approved, "the round isn't complete")
	p.answer(pullFine)
	second := p.posted()[1]
	require.True(t, second.Approved, "the second completes the round")
	approval := p.review(second.ReviewID)
	assert.Equal(t, issues_model.ReviewTypeApprove, approval.Type)
	assert.True(t, approval.Official)
	assert.False(t, approval.Stale)

	// a new round at the same head withdraws it; its second reviewer skipped leaves none
	_, err := db.GetEngine(p.ctx).Where("owner_id = 2 AND engine = 'codex'").Delete(new(anorak_model.AgentConnection))
	require.NoError(t, err)
	p.start("comment:2", true, anorak_model.PullReviewCommand)
	assert.True(t, p.review(second.ReviewID).Dismissed, "withdrawn when the round started")
	unittest.AssertExistsAndLoadBean(t, &issues_model.Comment{ReviewID: second.ReviewID, Type: issues_model.CommentTypeDismissReview, Content: "A new review started at " + shortSHA(h1)})
	p.answer(pullFine)
	assert.False(t, p.posted()[2].Approved, "b was skipped")
	assert.Equal(t, anorak_model.PullReviewFailed, p.row().State)

	// one reviewer: Looks good approves; a later Changes needed withdraws it
	onlyReviewer(t, p)
	p.start("comment:3", true, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	approved := p.posted()[3]
	require.True(t, approved.Approved)
	p.start("comment:4", true, anorak_model.PullReviewCommand) // its own withdrawal is tested above: give it back
	require.NoError(t, issues_model.DismissReview(p.ctx, p.review(approved.ReviewID), false))
	p.answer(pullChanges)
	changes := p.posted()[4]
	assert.Equal(t, []int64{approved.ReviewID}, changes.Dismissed)
	assert.True(t, p.review(approved.ReviewID).Dismissed)

	// the head moves between the head check and the approval's commit
	h2 := p.commitFile(h1, "other.txt", "x\n")
	t.Cleanup(test.MockVariableValue(&afterPullReviewCommit, func(context.Context) { p.push(h2) }))
	p.start("comment:5", true, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	moved := p.posted()[5]
	assert.True(t, moved.Approved)
	assert.Equal(t, []int64{moved.ReviewID}, moved.Dismissed, "withdrawn at once")
	assert.True(t, p.review(moved.ReviewID).Dismissed)
	afterPullReviewCommit = nil

	// the person's own pull request
	require.NoError(t, issues_model.UpdateIssueCols(p.ctx, &issues_model.Issue{ID: p.pr.IssueID, PosterID: 2}, "poster_id"))
	p.pr.Issue = nil
	p.start("comment:6", true, anorak_model.PullReviewCommand)
	p.answer(pullFine)
	assert.False(t, p.posted()[6].Approved, "nobody approves their own")
}
