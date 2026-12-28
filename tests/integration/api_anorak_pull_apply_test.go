// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	files_service "gitea.dev/services/repository/files"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakPullApply: Apply commits exactly a suggested change's lines as the person who asks, once per click,
// refuses what is stale, protected, closed or not theirs to push, and recovers a crashed click by the commit's content.
func TestAPIAnorakPullApply(t *testing.T) {
	onGiteaRun(t, testAPIAnorakPullApply) // Apply pushes, and the push's hooks call the server
}

func testAPIAnorakPullApply(t *testing.T, _ *url.URL) {
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.PullSuggestion),
			new(anorak_model.AgentReceipt), new(anorak_model.PullReview)))
	})
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	enableAnorakAgents(t, 1)
	enableAnorakAgents(t, 10)
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	scopes := []auth_model.AccessTokenScope{auth_model.AccessTokenScopeWriteRepository}
	token := map[string]string{}
	for _, name := range []string{"user1", "user2", "user5", "user12"} {
		token[name] = getTokenForLoggedInUser(t, loginUser(t, name), scopes...)
	}

	git := func(repo *repo_model.Repository, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithRepo(repo).RunStdString(ctx)
		require.NoError(t, err)
		return strings.TrimSpace(out)
	}
	blob := func(repo *repo_model.Repository, rev, path string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand("cat-file", "blob").AddDynamicArguments(rev + ":" + path).WithRepo(repo).RunStdString(ctx)
		require.NoError(t, err)
		return out
	}
	push := func(repo *repo_model.Repository, branch, message string, files ...*files_service.ChangeRepoFile) string {
		t.Helper()
		resp, err := files_service.ChangeRepoFiles(ctx, repo, user2, &files_service.ChangeRepoFilesOptions{OldBranch: branch, Message: message, Files: files})
		require.NoError(t, err)
		return resp.Commit.SHA
	}
	file := func(op, path, content string) *files_service.ChangeRepoFile {
		return &files_service.ChangeRepoFile{Operation: op, TreePath: path, ContentReader: strings.NewReader(content)}
	}
	type pull struct {
		pr      *issues_model.PullRequest
		base    *repo_model.Repository
		head    *repo_model.Repository
		branch  string
		apiPath string
	}
	load := func(id int64) *pull {
		pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: id})
		require.NoError(t, pr.LoadIssue(ctx))
		require.NoError(t, pr.LoadBaseRepo(ctx))
		require.NoError(t, pr.LoadHeadRepo(ctx))
		return &pull{pr: pr, base: pr.BaseRepo, head: pr.HeadRepo, branch: pr.HeadBranch, apiPath: "/api/v1/repos/" + pr.BaseRepo.FullName() + "/pulls/comments/%d/apply"}
	}
	tip := func(p *pull) string { return git(p.head, "rev-parse", "refs/heads/"+p.branch) }
	suggest := func(p *pull, path string, line, end int, newLines ...string) *anorak_model.PullSuggestion {
		t.Helper()
		head := tip(p)
		lines := strings.Split(strings.TrimSuffix(blob(p.head, head, path), "\n"), "\n")
		at := func(from, to int) []string {
			from, to = max(from, 1), min(to, len(lines))
			if from > to {
				return []string{}
			}
			return lines[from-1 : to]
		}
		c, err := issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{
			Type: issues_model.CommentTypeCode, Doer: user2, Repo: p.base, Issue: p.pr.Issue, TreePath: path, LineNum: int64(line), Content: "Suggestion.",
		})
		require.NoError(t, err)
		s := &anorak_model.PullSuggestion{
			CommentID: c.ID, RepoID: p.base.ID, PullID: p.pr.ID, Path: path, Line: line, EndLine: end, CommitSHA: head,
			OldLines: at(line, end), BeforeLines: at(line-3, line-1), AfterLines: at(end+1, end+3), NewLines: append([]string{}, newLines...),
		}
		require.NoError(t, db.Insert(ctx, s))
		return s
	}
	apply := func(p *pull, user, key string, s *anorak_model.PullSuggestion, status int) (api.AgentSuggestionApplied, api.AgentError) {
		t.Helper()
		req := NewRequest(t, "POST", fmt.Sprintf(p.apiPath, s.CommentID)).AddTokenAuth(token[user])
		if key != "" {
			req.SetHeader("Idempotency-Key", key)
		}
		resp := MakeRequest(t, req, status)
		var ok api.AgentSuggestionApplied
		var refused api.AgentError
		if status == http.StatusOK {
			DecodeJSON(t, resp, &ok)
		} else if status != http.StatusNotFound {
			DecodeJSON(t, resp, &refused)
		}
		return ok, refused
	}
	refused := func(p *pull, user, key string, s *anorak_model.PullSuggestion, status int, code string) api.AgentError {
		t.Helper()
		_, e := apply(p, user, key, s, status)
		assert.Equal(t, code, e.Error)
		return e
	}
	row := func(s *anorak_model.PullSuggestion) *anorak_model.PullSuggestion {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.PullSuggestion{ID: s.ID})
	}
	p := load(2) // index 3 of user2/repo1, head branch2

	s := suggest(p, "README.md", 5, 5, "And a better change")
	switchedOff := test.MockVariableValue(&setting.AnorakAgents.PullReviews, false) // a server without the feature
	apply(p, "user2", "k0", s, http.StatusNotFound)
	switchedOff()

	{ // AppliedOnceAsThePersonWhoAsks
		refused(p, "user5", "k1", s, http.StatusForbidden, "forbidden")
		refused(p, "user2", "", s, http.StatusUnprocessableEntity, "invalid")
		before := tip(p)
		want := strings.Replace(blob(p.head, before, "README.md"), "And change for branch2\n", "And a better change\n", 1)
		got, _ := apply(p, "user2", "k1", s, http.StatusOK)
		assert.Equal(t, tip(p), got.SHA)
		assert.Equal(t, "user2", got.By)
		assert.Equal(t, before, git(p.head, "rev-parse", got.SHA+"^"))
		assert.Equal(t, want, blob(p.head, got.SHA, "README.md"))
		sig := user2.NewGitSig()
		assert.Equal(t, fmt.Sprintf("%s|%s|%s|%s", sig.Name, sig.Email, sig.Name, sig.Email), git(p.head, "log", "-1", "--format=%an|%ae|%cn|%ce", got.SHA))
		assert.Equal(t, fmt.Sprintf("Apply the review's suggestion on README.md line 5\n\nAnorak-Suggestion: %d", s.CommentID), git(p.head, "log", "-1", "--format=%B", got.SHA))

		again, _ := apply(p, "user2", "k1", s, http.StatusOK)
		assert.Equal(t, got, again)
		assert.Equal(t, got.SHA, tip(p))
		assert.Equal(t, got.SHA, refused(p, "user2", "k2", s, http.StatusConflict, "applied").Current["sha"])
	}

	{ // RangesAndLineEndings
		s := suggest(p, "README.md", 1, 3, "# Repo one", "", "Text", "More text")
		got, _ := apply(p, "user2", "k3", s, http.StatusOK)
		assert.True(t, strings.HasPrefix(blob(p.head, got.SHA, "README.md"), "# Repo one\n\nText\nMore text\n\nAnd a better change\n"))

		push(p.head, p.branch, "crlf", file("create", "crlf.txt", "a\r\nb\r\nc"))
		s = suggest(p, "crlf.txt", 2, 3, "B", "C")
		got, _ = apply(p, "user2", "k4", s, http.StatusOK)
		assert.Equal(t, "a\r\nB\r\nC", blob(p.head, got.SHA, "crlf.txt"))
	}

	{ // Stale
		changed := suggest(p, "README.md", 6, 6, "x")
		push(p.head, p.branch, "change", file("update", "README.md", strings.Replace(blob(p.head, tip(p), "README.md"), "And a better change", "Another change", 1)))
		refused(p, "user2", "k5", changed, http.StatusConflict, "stale")
		assert.Zero(t, row(changed).ClaimedBy)

		shifted := suggest(p, "README.md", 6, 6, "x")
		push(p.head, p.branch, "shift", file("update", "README.md", "A line above\n"+blob(p.head, tip(p), "README.md")))
		refused(p, "user2", "k6", shifted, http.StatusConflict, "stale")

		renamed := suggest(p, "crlf.txt", 1, 1, "x")
		push(p.head, p.branch, "rename", &files_service.ChangeRepoFile{Operation: "rename", FromTreePath: "crlf.txt", TreePath: "moved.txt", ContentReader: strings.NewReader(blob(p.head, tip(p), "crlf.txt"))})
		refused(p, "user2", "k7", renamed, http.StatusConflict, "stale")
	}

	{ // Protected
		s := suggest(p, "README.md", 1, 1, "x")
		rule := &git_model.ProtectedBranch{RepoID: repo1.ID, RuleName: p.branch}
		require.NoError(t, git_model.UpdateProtectBranch(ctx, repo1, rule, git_model.WhitelistOptions{}))
		head := tip(p)
		assert.Contains(t, refused(p, "user2", "k8", s, http.StatusConflict, "protected").Message, "protected branch")
		rule.CanPush, rule.RequireSignedCommits = true, true // the test server can't sign
		require.NoError(t, git_model.UpdateProtectBranch(ctx, repo1, rule, git_model.WhitelistOptions{}))
		refused(p, "user2", "k9", s, http.StatusConflict, "protected")
		require.NoError(t, git_model.DeleteProtectedBranch(ctx, repo1, rule.ID))
		assert.Equal(t, head, tip(p))
		assert.Zero(t, row(s).ClaimedBy)
	}

	{ // TwoAtOnce
		s := suggest(p, "README.md", 1, 1, "two at once")
		head := tip(p)
		entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		restore := anorak_service.MockApplyBeforeRecord(func(context.Context) error {
			close(entered)
			<-proceed
			return nil
		})
		var first *anorak_service.ApplyAnswer
		var firstErr error
		go func() {
			first, firstErr = anorak_service.ApplySuggestion(context.Background(), user2, repo1, s.CommentID, "k10")
			close(done)
		}()
		<-entered
		assert.Equal(t, "Someone is applying this right now", refused(p, "user2", "k11", s, http.StatusConflict, "applying").Message)
		close(proceed)
		<-done
		restore()
		require.NoError(t, firstErr)
		assert.Equal(t, head, git(p.head, "rev-parse", first.SHA+"^"))
		assert.Equal(t, first.SHA, tip(p))
	}

	{ // Crash
		s := suggest(p, "README.md", 1, 1, "after a crash")
		head := tip(p)
		restore := anorak_service.MockApplyBeforeRecord(func(context.Context) error { return errors.New("crash") })
		_, err := anorak_service.ApplySuggestion(ctx, user2, repo1, s.CommentID, "k12")
		restore()
		require.Error(t, err)
		pushed := tip(p)
		assert.Equal(t, head, git(p.head, "rev-parse", pushed+"^"))
		assert.Equal(t, user2.ID, row(s).ClaimedBy)
		got, _ := apply(p, "user2", "k13", s, http.StatusOK) // found by its content, no second commit
		assert.Equal(t, pushed, got.SHA)
		assert.Equal(t, pushed, tip(p))
		again, _ := apply(p, "user2", "k12", s, http.StatusOK) // the crashed request's own key answers as it would have
		assert.Equal(t, got, again)

		other := suggest(p, "README.md", 1, 1, "another crash")
		restore = anorak_service.MockApplyBeforeRecord(func(context.Context) error { return errors.New("crash") })
		_, err = anorak_service.ApplySuggestion(ctx, user2, repo1, other.CommentID, "k14")
		restore()
		require.Error(t, err)
		assert.Equal(t, tip(p), refused(p, "user1", "k15", other, http.StatusConflict, "applied").Current["sha"])
		assert.Equal(t, user2.ID, row(other).AppliedBy)
		mine, _ := apply(p, "user2", "k14", other, http.StatusOK)
		assert.Equal(t, tip(p), mine.SHA)
	}

	{ // ClaimsWithoutTheirCommit
		never := suggest(p, "README.md", 1, 1, "never pushed")
		head := tip(p)
		_, err := anorak_model.ClaimPullSuggestion(ctx, never.ID, user2.ID, head, "")
		require.NoError(t, err)
		got, _ := apply(p, "user2", "k16", never, http.StatusOK)
		assert.Equal(t, head, git(p.head, "rev-parse", got.SHA+"^"))

		forged := suggest(p, "README.md", 1, 1, "forged")
		head = tip(p)
		_, err = anorak_model.ClaimPullSuggestion(ctx, forged.ID, user2.ID, head, "")
		require.NoError(t, err)
		text := strings.Replace(blob(p.head, head, "README.md"), "never pushed", "forged", 1) + "and more\n"
		fake := push(p.head, p.branch, fmt.Sprintf("Apply the review's suggestion on README.md line 1\n\nAnorak-Suggestion: %d", forged.CommentID), file("update", "README.md", text))
		refused(p, "user2", "k17", forged, http.StatusConflict, "stale")
		assert.Empty(t, row(forged).AppliedSHA)
		assert.Zero(t, row(forged).ClaimedBy)
		assert.Equal(t, fake, tip(p))

		removed := suggest(p, "README.md", 1, 1, "force-pushed away")
		head = tip(p)
		_, err = anorak_model.ClaimPullSuggestion(ctx, removed.ID, user2.ID, head, "")
		require.NoError(t, err)
		push(p.head, p.branch, "the commit", file("update", "README.md", strings.Replace(blob(p.head, head, "README.md"), "forged", "force-pushed away", 1)))
		git(p.head, "update-ref", "refs/heads/"+p.branch, head)
		got, _ = apply(p, "user2", "k18", removed, http.StatusOK)
		assert.Equal(t, head, git(p.head, "rev-parse", got.SHA+"^"))
	}

	{ // NotReadable
		MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/api/v1/repos/user12/repo10/pulls/comments/%d/apply", s.CommentID)).
			AddTokenAuth(token["user2"]).SetHeader("Idempotency-Key", "k22"), http.StatusNotFound)
		enableAnorakAgents(t, 3)
		private := load(6) // index 2 of the private org3/repo3
		hidden := suggest(private, "README.md", 1, 1, "x")
		MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf(private.apiPath, hidden.CommentID)).AddTokenAuth(token["user5"]).SetHeader("Idempotency-Key", "k23"), http.StatusNotFound)
		assert.Zero(t, row(hidden).ClaimedBy)
	}

	{ // RequireLastCommit
		older := tip(p)
		newer := push(p.head, p.branch, "elsewhere", file("create", "elsewhere.txt", "x\n"))
		git(p.head, "update-ref", "refs/heads/"+p.branch, older) // moved back, README.md the same in both
		_, err := files_service.ChangeRepoFiles(ctx, p.head, user2, &files_service.ChangeRepoFilesOptions{
			OldBranch: p.branch, LastCommitID: newer, RequireLastCommit: true, Message: "on newer",
			Files: []*files_service.ChangeRepoFile{file("update", "README.md", "changed\n")},
		})
		assert.True(t, files_service.IsErrCommitIDDoesNotMatch(err), "%v", err)
		assert.Equal(t, older, tip(p))
	}

	{ // Fork
		fork := load(3)                                               // index 1 of user12/repo10, from user13/repo11's branch2
		_, err := repo_module.SyncRepoBranches(ctx, fork.head.ID, 13) // the fixtures hold only its master
		require.NoError(t, err)
		s := suggest(fork, "README.md", 1, 1, "# From a maintainer")
		refused(fork, "user12", "k19", s, http.StatusForbidden, "forbidden")
		_, err = db.GetEngine(ctx).ID(fork.pr.ID).Cols("allow_maintainer_edit").Update(&issues_model.PullRequest{AllowMaintainerEdit: true})
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).ID(fork.pr.IssueID).Cols("poster_id").Update(&issues_model.Issue{PosterID: 13}) // the fork's owner opened it
		require.NoError(t, err)
		got, _ := apply(fork, "user12", "k20", s, http.StatusOK)
		assert.Equal(t, got.SHA, tip(fork))
		assert.Equal(t, "user12", got.By)
	}

	{ // ThePass
		crashed := suggest(p, "README.md", 1, 1, "the pass records it")
		restore := anorak_service.MockApplyBeforeRecord(func(context.Context) error { return errors.New("crash") })
		_, err := anorak_service.ApplySuggestion(ctx, user2, repo1, crashed.CommentID, "k24")
		restore()
		require.Error(t, err)
		pushed := tip(p)
		require.NoError(t, anorak_service.ReconcileAgents(ctx))
		assert.Equal(t, pushed, row(crashed).AppliedSHA)
		assert.Zero(t, row(crashed).ClaimedBy)
		got, _ := apply(p, "user2", "k24", crashed, http.StatusOK) // the crashed request's key answers as it would have
		assert.Equal(t, pushed, got.SHA)
		assert.Equal(t, pushed, tip(p))

		never := suggest(p, "README.md", 1, 1, "never pushed again")
		_, err = anorak_model.ClaimPullSuggestion(ctx, never.ID, user2.ID, tip(p), "")
		require.NoError(t, err)
		require.NoError(t, anorak_service.ReconcileAgents(ctx))
		assert.Zero(t, row(never).ClaimedBy)
		assert.Empty(t, row(never).AppliedSHA)

		held := suggest(p, "README.md", 1, 1, "held")
		entered, proceed, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		restore = anorak_service.MockApplyBeforeRecord(func(context.Context) error {
			close(entered)
			<-proceed
			return nil
		})
		go func() {
			_, err = anorak_service.ApplySuggestion(context.Background(), user2, repo1, held.CommentID, "k25")
			close(done)
		}()
		<-entered
		require.NoError(t, anorak_service.ReconcileAgents(ctx)) // the request holds the lock: its claim is left alone
		assert.Equal(t, user2.ID, row(held).ClaimedBy)
		close(proceed)
		<-done
		restore()
		require.NoError(t, err)
		assert.Equal(t, tip(p), row(held).AppliedSHA)
	}

	{ // PageAndClosed
		s := suggest(p, "README.md", 1, 1, "from the page")
		session := loginUser(t, "user2")
		before := tip(p)
		session.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/user2/repo1/pulls/3/comments/%d/apply", s.CommentID), map[string]string{"idempotency_key": "page1"}), http.StatusOK)
		assert.Equal(t, tip(p), row(s).AppliedSHA)
		assert.Equal(t, before+" "+user2.GitName()+" / "+user2.GitName(), git(p.head, "log", "-1", "--format=%P %an / %cn", tip(p)), "one commit, as the person who clicked")
		doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/pulls/3/files"), http.StatusOK).Body)
		assert.Equal(t, "Applied in commit "+tip(p)[:10], strings.TrimSpace(doc.Find(".flash-message").Text()))
		session.MakeRequest(t, NewRequestWithValues(t, "POST", fmt.Sprintf("/user12/repo10/pulls/1/comments/%d/apply", s.CommentID), map[string]string{"idempotency_key": "page2"}), http.StatusNotFound)

		closed := suggest(p, "README.md", 1, 1, "closed")
		_, err := db.GetEngine(ctx).ID(p.pr.IssueID).Cols("is_closed").Update(&issues_model.Issue{IsClosed: true})
		require.NoError(t, err)
		refused(p, "user2", "k21", closed, http.StatusConflict, "closed")
	}
}
