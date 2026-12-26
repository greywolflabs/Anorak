// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	pull_service "gitea.dev/services/pull"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPullReviewPage: the reviewer's review on both tabs of the pull request page, with its label, verdict,
// counts, range, severities and the foot under each reviewer's first review only; Review again for those who may ask;
// a pipeline's review labelled as such; and none of it while reviews are off.
func TestAnorakPullReviewPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentMadeComment), new(anorak_model.PullReview),
			new(anorak_model.PullSuggestion)))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: 2})
	require.NoError(t, pr.LoadIssue(ctx))
	require.NoError(t, pr.Issue.LoadRepo(ctx))
	pr.Issue.PullRequest = pr
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	gitRepo, err := git.OpenRepository(ctx, pr.Issue.Repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	const base, head = "65f1bf27bc3bf70f64657658635e66094edbcb4d", "985f0301dba5e7b34be866819cd15ad3d8f508ee"
	marker := func(source, kind string) *anorak_model.AgentMadeComment {
		return &anorak_model.AgentMadeComment{IssueID: pr.IssueID, RepoID: pr.Issue.RepoID, Source: source, Engine: "claude", Kind: kind}
	}
	post := func(r *anorak_model.AgentMadeComment, comments ...pull_service.AgentCodeComment) {
		r.BaseSHA, r.HeadSHA = base, head
		_, _, err := pull_service.PostAgentReview(ctx, gitRepo, &pull_service.AgentReview{
			Doer: user2, Issue: pr.Issue, Type: issues_model.ReviewTypeComment, Content: "Summary.", BaseSHA: base, HeadSHA: head, Marker: r, Comments: comments,
		})
		require.NoError(t, err)
	}
	code := func(line int64, severity string) pull_service.AgentCodeComment {
		m := marker(anorak_model.MadeCommentReviewer, anorak_model.MadeCommentCode)
		m.Severity = severity
		return pull_service.AgentCodeComment{TreePath: "README.md", Line: line, Content: "Finding " + severity + ".", Marker: m}
	}
	first := marker(anorak_model.MadeCommentReviewer, anorak_model.MadeCommentReview)
	first.TurnID, first.Verdict, first.High, first.Low, first.Commits, first.Full = "turn-1", "changes_needed", 1, 1, 2, true
	suggested := code(4, "high")
	suggested.Suggestion = &anorak_model.PullSuggestion{
		RepoID: 1, PullID: pr.ID, Path: "README.md", Line: 4, EndLine: 5, CommitSHA: head,
		OldLines: []string{"Description for repo1", ""}, NewLines: []string{"<b>Described</b>\r"},
	}
	post(first, suggested, code(5, "low"))
	again := marker(anorak_model.MadeCommentReviewer, anorak_model.MadeCommentReview)
	again.TurnID, again.Verdict, again.Commits = "turn-2", "sign_off", 1
	post(again)
	piped := marker(anorak_model.MadeCommentPipeline, anorak_model.MadeCommentReview)
	piped.Engine, piped.Pipeline = "", "lint"
	post(piped)

	const conv, files = "/user2/repo1/pulls/3", "/user2/repo1/pulls/3/files"
	page := func(session *TestSession, path string) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
	}
	texts := func(s *goquery.Selection) (out []string) {
		s.Each(func(_ int, e *goquery.Selection) { out = append(out, strings.Join(strings.Fields(e.Text()), " ")) })
		return out
	}
	session2 := loginUser(t, "user2")
	for _, path := range []string{conv, files} {
		doc := page(session2, path)
		assert.Zero(t, doc.Find(".agent-made-issue, .ai-review-verdict, .agent-severity").Length(), "switched off: %s", path)
	}

	defer test.MockVariableValue(&setting.AnorakAgents.PullReviews, true)()
	doc := page(session2, conv)
	assert.Equal(t, []string{"Made by agent · Claude", "Made by agent · Claude", "Made by agent · Claude", "Made by agent · Claude", "Made by pipeline · lint"},
		texts(doc.Find(".agent-made-issue")), "the first review, its two code comments, the second review, the pipeline's")
	assert.Equal(t, "Anorak's reviewer wrote this on user2's AI login", doc.Find(".agent-made-issue").First().AttrOr("data-tooltip-content", ""))
	assert.Equal(t, []string{"Changes needed 1 High 1 Low", "Looks good"}, texts(doc.Find(".ai-review-verdict")))
	assert.Equal(t, []string{"Reviewed 2 commits, 65f1bf2 to 985f030", "Reviewed 1 new commit, 65f1bf2 to 985f030"}, texts(doc.Find(".ai-review-range")))
	assert.Equal(t, "/user2/repo1/commit/"+head, doc.Find(".ai-review-range a").Last().AttrOr("href", ""))
	assert.Equal(t, []string{"High", "Low"}, texts(doc.Find(".agent-severity")))
	assert.Equal(t, 1, doc.Find(".ai-review-foot").Length(), "under the reviewer's first review only")
	form := doc.Find(`.ai-review-foot form[action="/user2/repo1/pulls/3/agent-review"]`)
	assert.Equal(t, []string{"review", head}, []string{form.Find(`[name="action"]`).AttrOr("value", ""), form.Find(`[name="head"]`).AttrOr("value", "")})

	doc = page(session2, files)
	assert.Equal(t, []string{"High", "Low"}, texts(doc.Find(".agent-severity")))
	assert.Equal(t, []string{"Made by agent · Claude", "Made by agent · Claude"}, texts(doc.Find(".agent-made-issue")))

	// the suggested change box on both tabs, Apply for those who may push to the head branch, the applied line for all
	box := func(session *TestSession, path string) *goquery.Selection {
		t.Helper()
		b := page(session, path).Find(".ai-suggest")
		require.Equal(t, 1, b.Length(), path)
		return b
	}
	applyAt := fmt.Sprintf("/user2/repo1/pulls/3/comments/%d/apply", suggested.Marker.CommentID)
	for _, path := range []string{conv, files} {
		b := box(session2, path)
		assert.Equal(t, "Suggested change · lines 4–5", texts(b.Find(".ai-suggest-head"))[0], path)
		var rows []string
		b.Find("tbody tr").Each(func(_ int, tr *goquery.Selection) {
			rows = append(rows, tr.AttrOr("data-line-type", "")+" "+tr.Find(".lines-num-old").AttrOr("data-line-num", "")+"/"+
				tr.Find(".lines-num-new").AttrOr("data-line-num", "")+" "+strings.TrimSuffix(tr.Find(".lines-code").Text(), "\n"))
		})
		assert.Equal(t, []string{"del 4/ Description for repo1", "del 5/ ", "add /4 <b>Described</b>"}, rows, path)
		assert.Equal(t, applyAt, b.Find("form.ai-suggest-foot").AttrOr("action", ""), path)
		assert.Equal(t, "Apply adds one commit with these lines to branch2.", texts(b.Find(".ai-suggest-hint"))[0], path)
	}
	for name, session := range map[string]*TestSession{"signed out": emptyTestSession(t), "a reader": loginUser(t, "user5")} {
		assert.Zero(t, box(session, conv).Find(".ai-suggest-foot").Length(), name)
	}
	_, err = db.GetEngine(ctx).ID(pr.IssueID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
	require.NoError(t, err)
	assert.Zero(t, box(session2, conv).Find(".ai-suggest-foot").Length(), "closed")
	_, err = db.GetEngine(ctx).ID(pr.IssueID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: false})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).Where("comment_id = ?", suggested.Marker.CommentID).Cols("applied_sha", "applied_by").
		Update(&anorak_model.PullSuggestion{AppliedSHA: head, AppliedBy: 2})
	require.NoError(t, err)
	for _, path := range []string{conv, files} {
		done := box(loginUser(t, "user5"), path).Find(".ai-suggest-done")
		assert.Equal(t, "Applied in commit 985f030 by user2", texts(done)[0], path)
		assert.Equal(t, "/user2/repo1/commit/"+head, done.Find("a").AttrOr("href", ""), path)
	}

	// signed out and a reader may not ask; the pull request's author may once a writer said yes
	doc = page(emptyTestSession(t), conv)
	assert.Equal(t, []int{1, 0}, []int{doc.Find(".ai-review-foot").Length(), doc.Find(".ai-review-foot form").Length()}, "signed out")
	session5 := loginUser(t, "user5")
	assert.Equal(t, 1, page(session5, conv).Find(".ai-review-foot").Length())
	assert.Zero(t, page(session5, conv).Find(".ai-review-foot form").Length(), "a reader")
	_, err = db.GetEngine(ctx).ID(pr.IssueID).Cols("poster_id").Update(&issues_model.Issue{PosterID: 5})
	require.NoError(t, err)
	assert.Zero(t, page(session5, conv).Find(".ai-review-foot form").Length(), "the author before a yes")
	require.NoError(t, db.Insert(ctx, &anorak_model.PullReview{RepoID: 1, PullID: pr.ID, ClearedBy: 2, ClearedHead: head}))
	assert.Equal(t, 1, page(session5, conv).Find(".ai-review-foot form").Length(), "the author after a yes")
}

// TestAnorakPullReviewRow: the row above the merge box says each state in its words, with Review this pull request
// for writers, Open settings for a repo admin and the person, Review again on failed and stopped for those who may
// ask, and no row for idle, closed and off, or while reviews are off.
func TestAnorakPullReviewRow(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.PullReview)))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	const path = "/user2/repo1/pulls/3"
	set := func(state anorak_model.PullReviewState, detail *anorak_model.PullReviewDetail) {
		t.Helper()
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.PullReview)))
		now := timeutil.TimeStampNow()
		require.NoError(t, db.Insert(ctx, &anorak_model.PullReview{
			RepoID: 1, PullID: 2, RunAsID: 40, State: state, StateDetail: detail,
			Request: &anorak_model.PullReviewRequest{Unix: now}, Rounds: []anorak_model.PullReviewRound{{ID: "r", Unix: now}},
		}))
	}
	admin, person, reader := loginUser(t, "user2"), loginUser(t, "user40"), loginUser(t, "user5")
	row := func(session *TestSession) *goquery.Selection {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body).Find("#agent-pull-review-row")
	}
	text := func(s *goquery.Selection) string {
		return strings.Join(strings.Fields(s.Find(".comment-text-line").Text()), " ")
	}
	action := func(s *goquery.Selection) string { return s.Find(`form [name="action"]`).AttrOr("value", "") }

	set(anorak_model.PullReviewDraft, nil)
	assert.Zero(t, row(admin).Length(), "switched off")
	defer test.MockVariableValue(&setting.AnorakAgents.PullReviews, true)()

	for _, state := range []anorak_model.PullReviewState{anorak_model.PullReviewDue, anorak_model.PullReviewRunning} {
		set(state, nil)
		r := row(admin)
		assert.True(t, strings.HasPrefix(text(r), "user40 Made by agent Reviewing… started "), state)
		assert.Equal(t, 1, r.Find("relative-time").Length(), state)
	}
	for _, c := range []struct {
		state  anorak_model.PullReviewState
		detail *anorak_model.PullReviewDetail
		want   string
	}{
		{anorak_model.PullReviewDraft, nil, "Draft. The review starts when this is marked ready."},
		{anorak_model.PullReviewHostUpdate, nil, "No review: this repository's agent host needs an update."},
		{anorak_model.PullReviewLimited, nil, "Review limit reached for today. It starts again tomorrow."},
		{anorak_model.PullReviewNotReviewed, nil, "Not reviewed yet. Write /review to ask for a review."},
		{anorak_model.PullReviewDropped, &anorak_model.PullReviewDetail{Reason: "cannot_post", UserID: 40}, "The review wasn't posted: user40 can't comment on this pull request."},
	} {
		set(c.state, c.detail)
		r := row(admin)
		assert.Equal(t, c.want, text(r), c.state)
		assert.Zero(t, r.Find("form, a.tw-text-primary").Length(), c.state)
	}

	set(anorak_model.PullReviewWaiting, nil)
	r := row(admin)
	assert.Equal(t, "This pull request comes from a fork. The review runs on user40's AI login once someone with write access says yes.", text(r))
	assert.Equal(t, "yes", action(r))
	assert.Equal(t, "Also reviews later pushes to this pull request, until it is closed.", r.Find("button").AttrOr("data-tooltip-content", ""))
	assert.Equal(t, "yes", action(row(person)), "a writer")
	assert.Zero(t, row(reader).Find("form").Length(), "a reader")

	set(anorak_model.PullReviewNoLogin, &anorak_model.PullReviewDetail{UserID: 40})
	r = row(admin)
	assert.Equal(t, "No review: user40 is not signed in to an AI engine on this repository's agent host. Open settings", text(r))
	assert.Equal(t, "/user2/repo1/settings/agents", r.Find("a.tw-text-primary").AttrOr("href", ""))
	assert.Equal(t, "/user/settings/agents", row(person).Find("a.tw-text-primary").AttrOr("href", ""))
	assert.Zero(t, row(reader).Find("a.tw-text-primary").Length())

	set(anorak_model.PullReviewFailed, &anorak_model.PullReviewDetail{Reviewer: 999, Reason: "no_verdict"})
	r = row(admin)
	assert.Equal(t, "The review could not finish: a reviewer: it ended without an answer.", text(r))
	assert.Equal(t, "review", action(r))
	assert.Zero(t, row(reader).Find("form").Length())
	set(anorak_model.PullReviewStopped, &anorak_model.PullReviewDetail{UserID: 2})
	r = row(person)
	assert.Equal(t, "The review was stopped by user2.", text(r))
	assert.Equal(t, "review", action(r))

	for _, state := range []anorak_model.PullReviewState{anorak_model.PullReviewIdle, anorak_model.PullReviewClosed, anorak_model.PullReviewOff} {
		set(state, nil)
		assert.Zero(t, row(admin).Length(), state)
	}
}
