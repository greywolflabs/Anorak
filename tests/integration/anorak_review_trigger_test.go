// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	pull_service "gitea.dev/services/pull"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPullRequestReview: an approval, an admin's dismissal and a push dismissing stale approvals each run the
// trigger taking approved reviews, on the pull request's head; a comment review doesn't.
func TestAnorakPullRequestReview(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		codeRepo, ciRepo, _ := newAnorakRepos(t, user2, "anorak-review", map[string]string{
			"slow.yaml": "on: push\njobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo slow\n",
		})
		_, err := anorak_service.CreateTrigger(t.Context(), codeRepo, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "slow", CIRepoID: ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "slow.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "pull_request_review", ActivityTypes: []string{"submitted", "dismissed"}, ReviewStates: []string{"approved"}}},
		})
		require.NoError(t, err)
		head := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "main", NewBranch: "feature"}, map[string]string{"app.txt": "x"}).Commit.SHA
		pr := &issues_model.PullRequest{HeadRepoID: codeRepo.ID, BaseRepoID: codeRepo.ID, HeadBranch: "feature", BaseBranch: "main", HeadRepo: codeRepo, BaseRepo: codeRepo, Type: issues_model.PullRequestGitea}
		require.NoError(t, pull_service.NewPullRequest(t.Context(), &pull_service.NewPullRequestOptions{
			Repo: codeRepo, Issue: &issues_model.Issue{RepoID: codeRepo.ID, Title: "feature", PosterID: user2.ID, Poster: user2, IsPull: true}, PullRequest: pr,
		}))

		runs := func() (out []*anorak_model.Run) {
			require.NoError(t, db.GetEngine(t.Context()).Where("repo_id = ? AND trigger_event = ?", codeRepo.ID, "pull_request_review").Asc("id").Find(&out))
			return out
		}
		action := func(run *anorak_model.Run) string {
			var payload struct {
				Action string `json:"action"`
			}
			require.NoError(t, json.Unmarshal([]byte(run.EventPayload), &payload))
			return payload.Action
		}
		reviews := fmt.Sprintf("/api/v1/repos/%s/pulls/%d/reviews", codeRepo.FullName(), pr.Index)
		token4 := getUserToken(t, user4.Name, auth_model.AccessTokenScopeWriteRepository)
		review := func(event api.ReviewStateType) *api.PullReview {
			req := NewRequestWithJSON(t, "POST", reviews, &api.CreatePullReviewOptions{Event: event, Body: "looked"}).AddTokenAuth(token4)
			return DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.PullReview{})
		}

		approval := review(api.ReviewStateApproved)
		got := runs()
		require.Len(t, got, 1)
		assert.Equal(t, head, got[0].CommitSHA)
		assert.Equal(t, fmt.Sprintf("refs/pull/%d/head", pr.Index), got[0].Ref)
		assert.Equal(t, "submitted", action(got[0]))
		assert.Equal(t, string(api.ReviewStateApproved), string(approval.State))

		review(api.ReviewStateComment)
		assert.Len(t, runs(), 1, "a comment review isn't an approval")

		token2 := getUserToken(t, user2.Name, auth_model.AccessTokenScopeWriteRepository)
		req := NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/%d/dismissals", reviews, approval.ID), &api.DismissPullReviewOptions{Message: "stale"}).AddTokenAuth(token2)
		MakeRequest(t, req, http.StatusOK)
		got = runs()
		require.Len(t, got, 2)
		assert.Equal(t, "dismissed", action(got[1]))
		assert.Equal(t, head, got[1].CommitSHA)

		review(api.ReviewStateApproved)
		require.Len(t, runs(), 3)
		req = NewRequestWithJSON(t, "POST", fmt.Sprintf("/api/v1/repos/%s/branch_protections", codeRepo.FullName()), &api.CreateBranchProtectionOption{RuleName: "main", DismissStaleApprovals: true}).AddTokenAuth(token2)
		MakeRequest(t, req, http.StatusCreated)
		pushed := testCreateFileInBranch(t, user2, codeRepo, createFileInBranchOptions{OldBranch: "feature"}, map[string]string{"more.txt": "y"}).Commit.SHA
		require.Eventually(t, func() bool { return len(runs()) == 4 }, 10*time.Second, 50*time.Millisecond, "the push dismisses the approval")
		got = runs()
		assert.Equal(t, "dismissed", action(got[3]))
		assert.Equal(t, pushed, got[3].CommitSHA, "on the push's commit")
	})
}
