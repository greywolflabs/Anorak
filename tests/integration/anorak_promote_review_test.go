// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"gitea.dev/models/anorak/putlive"
	audit_model "gitea.dev/models/audit"
	auth_model "gitea.dev/models/auth"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	pull_model "gitea.dev/models/pull"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPromoteReview promotes drafts in rp/app-ci, rp/app's pipeline repository, under "Before changes go live":
// user4 and user5 write there through a team and may put changes live, user2 owns rp.
func TestAnorakPromoteReview(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		apiAs := func(token, method, path string, body any, status int) {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(token)
			}
			MakeRequest(t, req, status)
		}
		apiAs(ownerToken, "POST", "/api/v1/orgs", map[string]any{"username": "rp"}, http.StatusCreated)
		apiAs(ownerToken, "POST", "/api/v1/orgs/rp/repos", map[string]any{"name": "app", "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		req := NewRequestWithJSON(t, "POST", "/api/v1/orgs/rp/teams", map[string]any{"name": "writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}).AddTokenAuth(ownerToken)
		require.NoError(t, json.Unmarshal(MakeRequest(t, req, http.StatusCreated).Body.Bytes(), &team))
		for _, name := range []string{"user4", "user5"} {
			apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, name), nil, http.StatusNoContent)
		}
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/rp/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "rp", LowerName: "app"})
		store := linkedPipelineRepo(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), code)
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/rp/app-ci", team.ID), nil, http.StatusNoContent)
		adminsPutLive(t, store, false)
		user4, user5 := loginUser(t, "user4"), loginUser(t, "user5")
		token5 := getTokenForLoggedInUser(t, user5, auth_model.AccessTokenScopeWriteRepository)
		const valid = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		apiAs(ownerToken, "POST", "/api/v1/repos/rp/app-ci/contents/pipelines/live.yaml", map[string]any{"content": base64.StdEncoding.EncodeToString([]byte(valid))}, http.StatusCreated)
		gitRepo, err := git.OpenRepository(ctx, store)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func(branch string) string {
			id, err := gitRepo.GetBranchCommitID(ctx, branch)
			if err != nil {
				return ""
			}
			return id
		}
		blob := func(branch, p string) string {
			b, err := anorak_service.PipelineFileBlobID(ctx, store, head(branch), p)
			require.NoError(t, err)
			return b
		}
		post := func(s *TestSession, path string, body map[string]any, status int) map[string]any {
			resp := s.MakeRequest(t, NewRequestWithJSON(t, "POST", path, body), status)
			out := map[string]any{}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &out))
			return out
		}
		n := 0
		saveDraft := func() {
			n++
			branch, files := "main", map[string]any{"path": fmt.Sprintf("pipelines/p%d.yaml", n), "op": "create", "content": valid}
			if head("drafts/4") != "" {
				branch = "drafts/4"
			}
			post(user4, "/rp/app-ci/pipelines/draft", map[string]any{"branch": branch, "files": []any{files}}, http.StatusOK)
		}
		setReview := func(v string) {
			user2Req := NewRequestWithValues(t, "POST", "/rp/app-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false", "review_approvals": v})
			owner.MakeRequest(t, user2Req, http.StatusOK)
		}
		draftPull := func() *issues_model.PullRequest {
			pr, has, err := anorak_service.DraftPull(ctx, store, putlive.DraftBranch(4))
			require.NoError(t, err)
			require.True(t, has)
			return pr
		}
		approve := func(token string, pr *issues_model.PullRequest) {
			apiAs(token, "POST", fmt.Sprintf("/api/v1/repos/rp/app-ci/pulls/%d/reviews", pr.Index), map[string]any{"event": "APPROVED", "body": "ok"}, http.StatusOK)
		}
		merged := func(pr *issues_model.PullRequest) {
			assert.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged
			}, 10*time.Second, 100*time.Millisecond, "it goes live by itself once approved")
		}
		barReview := func() *anorak_service.DraftReview {
			pr, has, err := anorak_service.DraftPull(ctx, store, putlive.DraftBranch(4))
			require.NoError(t, err)
			if !has {
				return nil
			}
			r, err := anorak_service.ReadDraftReview(ctx, store, pr)
			require.NoError(t, err)
			return r
		}

		t.Run("Setting", func(t *testing.T) {
			rule := func() *anorak_service.ReviewRule {
				r, err := anorak_service.ReadReviewRule(ctx, store)
				require.NoError(t, err)
				return r
			}
			setReview("1")
			pb := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"})
			assert.EqualValues(t, 1, pb.RequiredApprovals)
			assert.False(t, pb.CanPush, "no pushing straight to production")
			assert.True(t, pb.DismissStaleApprovals)
			assert.Equal(t, &anorak_service.ReviewRule{Approvals: 1}, rule())
			setReview("2")
			assert.Equal(t, &anorak_service.ReviewRule{Approvals: 2}, rule())
			setReview("0")
			unittest.AssertNotExistsBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"})
			require.NoError(t, git_model.UpdateProtectBranch(ctx, store, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "ma*", EnableStatusCheck: true, StatusCheckContexts: []string{"x"}}, git_model.WhitelistOptions{}))
			assert.True(t, rule().Custom, "a rule set by hand")
			hand := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "ma*"})
			require.NoError(t, git_model.DeleteProtectedBranch(ctx, store, hand.ID))
			assert.Equal(t, &anorak_service.ReviewRule{}, rule())
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/rp/app-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false", "review_approvals": "3"}), http.StatusBadRequest)
		})

		t.Run("API", func(t *testing.T) {
			defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
			const path = "/api/v1/repos/rp/app-ci/pipelines/settings"
			patch := func(token string, body any, status int) *api.PipelineRepoSettings {
				resp := MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, body).AddTokenAuth(token), status)
				return DecodeJSON(t, resp, &api.PipelineRepoSettings{})
			}
			read := func() *api.PipelineRepoSettings {
				return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token5), http.StatusOK), &api.PipelineRepoSettings{})
			}
			assert.Equal(t, &api.PipelineRepoSettings{ReviewApprovals: new(int64(0)), MembersOwnRepos: new(false)}, read(), "a writer reads them")
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, map[string]any{"review_approvals": 1}).AddTokenAuth(token5), http.StatusForbidden)
			readOnly := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeReadRepository)
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, map[string]any{"review_approvals": 1}).AddTokenAuth(readOnly), http.StatusForbidden)

			all := &api.PipelineRepoSettings{AdminsPutLive: true, ReviewApprovals: new(int64(2)), MembersOwnRepos: new(true)}
			assert.Equal(t, all, patch(ownerToken, map[string]any{"admins_put_live": true, "review_approvals": 2, "members_own_repos": true}, http.StatusOK))
			assert.Equal(t, all, read())
			assert.EqualValues(t, 2, unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"}).RequiredApprovals)
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, map[string]any{"admins_put_live": false, "review_approvals": 3}).AddTokenAuth(ownerToken), http.StatusUnprocessableEntity)
			assert.Equal(t, all, patch(ownerToken, map[string]any{"members_own_repos": nil}, http.StatusOK), "nothing saved from a refused body, null keeps")
			assert.Equal(t, all, patch(ownerToken, map[string]any{}, http.StatusOK), "{} changes nothing")
			patch(ownerToken, map[string]any{"review_approvals": 2}, http.StatusOK)

			require.NoError(t, git_model.UpdateProtectBranch(ctx, store, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "ma*", EnableStatusCheck: true, StatusCheckContexts: []string{"x"}}, git_model.WhitelistOptions{}))
			custom := patch(ownerToken, map[string]any{"review_approvals": 1}, http.StatusOK)
			assert.True(t, custom.ReviewCustom)
			assert.Nil(t, custom.ReviewApprovals, "no count to send back while rules set by hand cover production")
			assert.EqualValues(t, 1, unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"}).RequiredApprovals)
			require.NoError(t, git_model.DeleteProtectedBranch(ctx, store, unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "ma*"}).ID))
			patch(ownerToken, map[string]any{"review_approvals": 0}, http.StatusOK)
			require.NoError(t, git_model.UpdateProtectBranch(ctx, store, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main", EnableStatusCheck: true, StatusCheckContexts: []string{"x"}}, git_model.WhitelistOptions{}))
			assert.True(t, read().ReviewCustom, "a hand-made rule named after production")
			assert.Equal(t, new(int64(1)), patch(ownerToken, map[string]any{"review_approvals": 1}, http.StatusOK).ReviewApprovals, "replaced by the managed one")
			patch(ownerToken, map[string]any{"admins_put_live": false, "review_approvals": 0, "members_own_repos": false}, http.StatusOK)
			events, _, err := audit_model.FindEvents(ctx, &audit_model.EventSearchOptions{ScopeType: audit_model.ScopeRepository, ScopeID: store.ID, ActionPrefix: "repository:branch:protection", Sort: audit_model.SortTimestampAsc})
			require.NoError(t, err)
			var actions []audit_model.Action
			for _, e := range events {
				actions = append(actions, e.Action)
			}
			assert.Equal(t, []audit_model.Action{audit_model.RepositoryBranchProtectionAdd, audit_model.RepositoryBranchProtectionUpdate, audit_model.RepositoryBranchProtectionRemove, audit_model.RepositoryBranchProtectionUpdate, audit_model.RepositoryBranchProtectionRemove}, actions, "the same count again saves nothing")

			apiAs(ownerToken, "PATCH", "/api/v1/repos/rp/app-ci", map[string]any{"archived": true}, http.StatusOK)
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", path, map[string]any{"admins_put_live": true}).AddTokenAuth(ownerToken), http.StatusLocked)
			apiAs(ownerToken, "PATCH", "/api/v1/repos/rp/app-ci", map[string]any{"archived": false}, http.StatusOK)
			MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/rp/app/pipelines/settings").AddTokenAuth(ownerToken), http.StatusNotFound)

			userToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
			apiAs(userToken, "POST", "/api/v1/user/repos", map[string]any{"name": "solo-ci", "auto_init": true}, http.StatusCreated)
			require.NoError(t, anorak_service.SetPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "solo-ci"}), true))
			resp := MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/solo-ci/pipelines/settings"), http.StatusOK)
			assert.JSONEq(t, `{"admins_put_live":false,"review_approvals":0,"review_custom":false}`, resp.Body.String(), "anyone reads a public one; a person's has no members' sharing")
			MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/solo-ci/pipelines/settings", map[string]any{"members_own_repos": true}).AddTokenAuth(ownerToken), http.StatusUnprocessableEntity)
		})

		t.Run("WhoseApprovalsCount", func(t *testing.T) {
			writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
			writers := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: team.ID})
			official := func(repo *repo_model.Repository) bool {
				ok, err := git_model.IsUserOfficialReviewer(ctx, &git_model.ProtectedBranch{RepoID: repo.ID}, writer)
				require.NoError(t, err)
				return ok
			}
			teamOfficial := func(repo *repo_model.Repository) bool {
				ok, err := access_model.TeamCanPromote(ctx, writers, repo)
				require.NoError(t, err)
				return ok
			}
			assert.True(t, official(code), "a code writer counts in an ordinary repository, as before")
			assert.True(t, teamOfficial(code))
			adminsPutLive(t, store, true)
			assert.False(t, official(store), "where only admins put changes live, someone who only saves drafts doesn't count")
			assert.False(t, teamOfficial(store))
			assert.True(t, official(code))
			adminsPutLive(t, store, false)
			assert.True(t, official(store))
			assert.True(t, teamOfficial(store))
		})

		t.Run("AskForReview", func(t *testing.T) {
			setReview("1")
			saveDraft()
			var check anorak_service.ProposalCheck
			resp := user4.MakeRequest(t, NewRequestWithJSON(t, "POST", "/rp/app-ci/pipelines/promote", map[string]any{"check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			require.NotNil(t, check.Review)
			assert.EqualValues(t, 1, check.Review.Approvals)
			names := map[string]bool{}
			for _, c := range check.Review.Candidates {
				names[c.Name] = true
			}
			assert.True(t, names["user5"])
			assert.False(t, names["user4"], "not the person promoting")
			out := post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"head": check.Head}, http.StatusUnprocessableEntity)
			assert.Equal(t, "ask", out["field"])
			production := head("main")
			out = post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"head": check.Head, "note": "First", "reviewers": []int64{5}}, http.StatusOK)
			assert.Equal(t, true, out["waiting"])
			assert.Equal(t, production, head("main"), "nothing live yet")
			pr := draftPull()
			exists, _, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
			require.NoError(t, err)
			assert.True(t, exists, "set to merge by itself")
			assert.Equal(t, &anorak_service.DraftReview{State: "waiting", Names: []string{"user5"}, Auto: true}, barReview())

			approve(token5, pr)
			merged(pr)
			assert.Eventually(t, func() bool { return head("drafts/4") == "" }, 10*time.Second, 100*time.Millisecond, "the draft is gone")
			commit, err := gitRepo.GetCommit(ctx, head("main"))
			require.NoError(t, err)
			assert.Equal(t, "First", commit.MessageTitle())
		})

		t.Run("SaveWhileWaiting", func(t *testing.T) {
			setReview("2")
			saveDraft()
			check := post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"check": true}, http.StatusOK)
			post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"head": check["head"], "reviewers": []int64{2, 5}}, http.StatusOK)
			pr := draftPull()
			approve(token5, pr)
			pb := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"})
			assert.EqualValues(t, 1, issues_model.GetGrantedApprovalsCount(ctx, pb, pr))
			post(user4, "/rp/app-ci/pipelines/draft", map[string]any{"branch": "drafts/4", "files": []any{map[string]any{"path": fmt.Sprintf("pipelines/p%d.yaml", n), "op": "update", "content": valid + "# more\n", "blob": blob("drafts/4", fmt.Sprintf("pipelines/p%d.yaml", n))}}}, http.StatusOK)
			assert.Eventually(t, func() bool { return issues_model.GetGrantedApprovalsCount(ctx, pb, pr) == 0 }, 10*time.Second, 100*time.Millisecond, "a newer save cancels the earlier approval")
			assert.Equal(t, "waiting", barReview().State)
		})

		t.Run("TakeBack", func(t *testing.T) {
			pr := draftPull()
			draft := head("drafts/4")
			post(user4, "/rp/app-ci/pipelines/promote/take-back", map[string]any{}, http.StatusOK)
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.Issue{ID: pr.IssueID}).IsClosed)
			exists, _, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
			require.NoError(t, err)
			assert.False(t, exists)
			assert.Equal(t, draft, head("drafts/4"), "the draft stays")
			assert.Nil(t, barReview())
			post(user4, "/rp/app-ci/pipelines/promote/take-back", map[string]any{}, http.StatusNotFound)
		})

		t.Run("DraftSaversDontApprove", func(t *testing.T) {
			setReview("1")
			check := post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"check": true}, http.StatusOK)
			post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"head": check["head"], "reviewers": []int64{5}}, http.StatusOK)
			pr := draftPull()
			adminsPutLive(t, store, true)
			approve(token5, pr)
			review := unittest.AssertExistsAndLoadBean(t, &issues_model.Review{IssueID: pr.IssueID, ReviewerID: 5, Type: issues_model.ReviewTypeApprove})
			assert.False(t, review.Official, "submitted, but not official")
			pb := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"})
			assert.EqualValues(t, 0, issues_model.GetGrantedApprovalsCount(ctx, pb, pr), "someone who only saves drafts doesn't count")
			assert.False(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged)
			adminsPutLive(t, store, false)
			post(user4, "/rp/app-ci/pipelines/promote/take-back", map[string]any{}, http.StatusOK)
		})

		t.Run("WaitsForACheck", func(t *testing.T) {
			setReview("0")
			require.NoError(t, git_model.UpdateProtectBranch(ctx, store, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main", CanPush: true, EnableStatusCheck: true, StatusCheckContexts: []string{"ci"}}, git_model.WhitelistOptions{}))
			check := post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"check": true}, http.StatusOK)
			assert.Nil(t, check["review"], "no approvals asked")
			out := post(user4, "/rp/app-ci/pipelines/promote", map[string]any{"head": check["head"]}, http.StatusOK)
			assert.Equal(t, true, out["waiting"])
			assert.NotEmpty(t, out["why"], "says what it waits for")
			pr := draftPull()
			apiAs(ownerToken, "POST", "/api/v1/repos/rp/app-ci/statuses/"+head("drafts/4"), map[string]any{"state": "success", "context": "ci"}, http.StatusCreated)
			merged(pr)
			rule := unittest.AssertExistsAndLoadBean(t, &git_model.ProtectedBranch{RepoID: store.ID, RuleName: "main"})
			require.NoError(t, git_model.DeleteProtectedBranch(ctx, store, rule.ID))
		})

		ask := func(status int) map[string]any {
			files := map[string]any{"path": fmt.Sprintf("pipelines/a%d.yaml", n), "op": "create", "content": valid}
			n++
			post(user5, "/rp/app-ci/pipelines/draft", map[string]any{"branch": "main", "files": []any{files}}, http.StatusOK)
			check := post(user5, "/rp/app-ci/pipelines/promote", map[string]any{"check": true}, http.StatusOK)
			assert.Equal(t, true, check["ask"])
			return post(user5, "/rp/app-ci/pipelines/promote", map[string]any{"head": check["head"], "reviewers": []int64{2}}, status)
		}
		asked := func() *issues_model.PullRequest {
			pr, has, err := anorak_service.DraftPull(ctx, store, putlive.DraftBranch(5))
			require.NoError(t, err)
			require.True(t, has)
			return pr
		}
		promoteAsk := func() map[string]any {
			check := post(owner, "/rp/app-ci/pipelines/promote", map[string]any{"check": true, "owner": 5}, http.StatusOK)
			return post(owner, "/rp/app-ci/pipelines/promote", map[string]any{"head": check["head"], "owner": 5}, http.StatusOK)
		}

		t.Run("AskToPromote", func(t *testing.T) {
			adminsPutLive(t, store, true)
			defer func() { adminsPutLive(t, store, false) }()
			production := head("main")
			assert.Equal(t, true, ask(http.StatusOK)["waiting"])
			assert.Equal(t, production, head("main"), "nothing goes live by itself")
			pr := asked()
			exists, _, err := pull_model.GetScheduledMergeByPullID(ctx, pr.ID)
			require.NoError(t, err)
			assert.False(t, exists, "someone who can't promote can't merge")
			post(user5, "/rp/app-ci/pipelines/promote", map[string]any{"check": true, "owner": 4}, http.StatusNotFound)
			post(owner, "/rp/app-ci/pipelines/promote", map[string]any{"check": true, "owner": 4}, http.StatusForbidden) // user4 asks nothing

			list := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/rp/app/pipelines"), http.StatusOK).Body)
			assert.Contains(t, list.Find(`[data-testid="pipeline-ask"]`).Text(), "user5 asks to promote 1 change")
			assert.Equal(t, 0, NewHTMLParser(t, user5.MakeRequest(t, NewRequest(t, "GET", "/rp/app/pipelines"), http.StatusOK).Body).Find(`[data-testid="pipeline-ask"]`).Length())
			graph := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/rp/app-ci/pulls/%d", pr.Index)), http.StatusOK).Body)
			link, _ := graph.Find(`[data-testid="pull-draft-graph"]`).Attr("href")
			assert.Contains(t, link, "ref=drafts%2F5")

			review := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/rp/app/pipelines?ref_type=branch&ref=drafts/5&file=pipelines/live.yaml"), http.StatusOK).Body)
			raw, ok := review.Find("#pb-ask-bar").Attr("data-bar")
			require.True(t, ok, "the promoter gets the ask bar on the read-only draft")
			var bar struct {
				Source struct {
					Draft struct {
						On    string `json:"on"`
						Owner int64  `json:"owner"`
					} `json:"draft"`
				} `json:"source"`
			}
			require.NoError(t, json.Unmarshal([]byte(raw), &bar))
			assert.Equal(t, "others", bar.Source.Draft.On)
			assert.EqualValues(t, 5, bar.Source.Draft.Owner)
			out := promoteAsk()
			assert.NotEqual(t, true, out["waiting"])
			assert.True(t, unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{ID: pr.ID}).HasMerged)
			assert.Empty(t, head("drafts/5"), "promoted by someone who can")
		})

		t.Run("PromoteAnAskThatNeedsApproval", func(t *testing.T) {
			setReview("1")
			adminsPutLive(t, store, true)
			defer func() { adminsPutLive(t, store, false) }()
			ask(http.StatusOK)
			pr := asked()
			promoteAsk() // approves as the promoter, which is the one approval asked
			merged(pr)
		})
	})
}
