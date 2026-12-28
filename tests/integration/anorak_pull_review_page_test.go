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
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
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
			new(anorak_model.PullSuggestion), new(anorak_model.AgentTask)))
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
	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	for _, path := range []string{conv, files} {
		doc := page(session2, path)
		assert.Zero(t, doc.Find(".agent-made-issue, .ai-review-verdict, .agent-severity").Length(), "switched off: %s", path)
	}
	switchedOff()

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
		assert.Equal(t, applyAt, b.Find(".ai-suggest-foot form").AttrOr("action", ""), path)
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

	// Fix with an agent, while it is on: the button after Apply for those who may ask, a line for each state, no buttons
	// while it works or once it landed, both again after held, failed and stopped
	fixAt := fmt.Sprintf("/user2/repo1/pulls/3/comments/%d/fix", suggested.Marker.CommentID)
	fixForm := `form[action="` + fixAt + `"]`
	fixesOff := test.MockVariableValue(&setting.AnorakAgents.PullReviewFixes, false) // a server without it
	assert.Zero(t, page(session2, files).Find(fixForm).Length(), "switched off")
	fixesOff()
	for _, path := range []string{conv, files} {
		assert.Equal(t, []string{"Apply", "Fix with an agent"}, texts(box(session2, path).Find(".ai-suggest-foot button")), path)
		assert.Equal(t, 1, page(session2, path).Find(fixForm).Length(), "only in the suggested change box: %s", path)
	}
	assert.Zero(t, box(loginUser(t, "user5"), files).Find(".ai-suggest-foot").Length(), "a reader")
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 2, 1, anorak_model.AgentPolicyOwner))
	assert.Equal(t, []string{"Apply"}, texts(box(session2, files).Find(".ai-suggest-foot button")), "may push, may not run agents")
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 1, 2, anorak_model.AgentPolicyWriters))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: 42, Title: "Stop retrying a <b>refused</b> upload"}))
	fix := func(state, reason, sha string) *goquery.Selection {
		t.Helper()
		_, err := db.GetEngine(ctx).Where("comment_id = ?", suggested.Marker.CommentID).Cols("fix_task_index", "fix_state", "fix_reason", "fixed_sha").
			Update(&anorak_model.PullSuggestion{FixTaskIndex: 42, FixState: state, FixReason: reason, FixedSHA: sha})
		require.NoError(t, err)
		return box(session2, files)
	}
	b := fix(anorak_model.FixWorking, "", "")
	assert.Equal(t, []string{"An agent is fixing this · Task #42: Stop retrying a <b>refused</b> upload"}, texts(b.Find(".ai-suggest-done")), "the title is text")
	assert.Equal(t, "/user2/repo1/agents/42", b.Find(".ai-suggest-done a").AttrOr("href", ""))
	assert.Equal(t, 1, b.Find(".ai-suggest-done .rotate-clockwise").Length())
	assert.Zero(t, b.Find("form").Length(), "working")
	b = box(emptyTestSession(t), conv)
	assert.Equal(t, []string{"An agent is fixing this · Task #42: Stop retrying a <b>refused</b> upload"}, texts(b.Find(".ai-suggest-done")), "signed out")
	fixesOff = test.MockVariableValue(&setting.AnorakAgents.PullReviewFixes, false)
	assert.Zero(t, box(session2, files).Find(".ai-suggest-done").Length(), "a working fix while switched off")
	fixesOff()
	codeUnit := unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeCode})
	_, err = db.DeleteByID[repo_model.RepoUnit](ctx, codeUnit.ID)
	require.NoError(t, err)
	restored := false
	restoreCode := func() {
		if !restored {
			restored, codeUnit.ID = true, 0
			require.NoError(t, db.Insert(context.Background(), codeUnit))
		}
	}
	t.Cleanup(restoreCode)
	b = box(session2, conv)
	assert.Equal(t, []string{"An agent is fixing this · Task #42"}, texts(b.Find(".ai-suggest-done")), "tasks are read with Code read")
	assert.Zero(t, b.Find(".ai-suggest-done a").Length(), "tasks are read with Code read")
	restoreCode()
	b = fix(anorak_model.FixFixed, "", head)
	assert.Equal(t, []string{"Fixed in commit 985f030 by an agent · Task #42"}, texts(b.Find(".ai-suggest-done")))
	assert.Equal(t, []string{"/user2/repo1/commit/" + head, "/user2/repo1/agents/42"}, []string{b.Find(".ai-suggest-done a").First().AttrOr("href", ""), b.Find(".ai-suggest-done a").Last().AttrOr("href", "")})
	assert.Zero(t, b.Find("form").Length(), "fixed")
	for _, c := range []struct{ state, reason, line string }{
		{anorak_model.FixHeld, "moved", "The agent's fix wasn't pushed: the pull request moved on · Task #42"},
		{anorak_model.FixHeld, "rewritten", "The agent's fix wasn't pushed: the task's branch was rewritten · Task #42"},
		{anorak_model.FixHeld, "closed", "The agent's fix wasn't pushed: the pull request was closed · Task #42"},
		{anorak_model.FixHeld, "no_push", "The agent's fix wasn't pushed: you can no longer push to its branch · Task #42"},
		{anorak_model.FixHeld, "protected", "The agent's fix wasn't pushed: branch protection refused it · Task #42"},
		{anorak_model.FixFailed, "no_change", "The agent made no change · Task #42"},
		{anorak_model.FixFailed, "turn_failed", "The agent couldn't fix this · Task #42"},
		{anorak_model.FixStopped, "", "The fix was stopped · Task #42"},
	} {
		b = fix(c.state, c.reason, "")
		assert.Equal(t, []string{c.line}, texts(b.Find(".ai-suggest-done")), c.reason)
		assert.Zero(t, b.Find(".ai-suggest-done svg").Length(), c.reason)
		assert.Equal(t, []string{"Apply", "Fix with an agent"}, texts(b.Find(".ai-suggest-foot button")), c.reason)
	}
	fix("", "", "")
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
	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	assert.Zero(t, row(admin).Length(), "switched off")
	switchedOff()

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
