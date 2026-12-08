// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	api "gitea.dev/modules/structs"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakEverydayExtra: the API of the everyday and pipeline pages Gitea had none for (label templates, release
// notes, deleted branches, time estimates, watch options, approving every waiting run of a commit) does what the pages
// do, and an agent's token meets each route's group.
func TestAPIAnorakEverydayExtra(t *testing.T) {
	onGiteaRun(t, testAPIAnorakEverydayExtra) // restoring a branch pushes, which needs the server's hooks
}

func testAPIAnorakEverydayExtra(t *testing.T, _ *url.URL) {
	owner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue, auth_model.AccessTokenScopeWriteOrganization)
	other := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteIssue)
	repo1 := "/api/v1/repos/user2/repo1"

	t.Run("LabelTemplate", func(t *testing.T) {
		var labels []*api.Label
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", repo1+"/labels/templates/Default").AddTokenAuth(owner), http.StatusCreated), &labels)
		assert.NotEmpty(t, labels)
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", repo1+"/labels/templates/Default").AddTokenAuth(owner), http.StatusCreated), &labels)
		assert.Empty(t, labels, "loading twice adds nothing")
		MakeRequest(t, NewRequest(t, "POST", repo1+"/labels/templates/Nope").AddTokenAuth(owner), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "POST", "/api/v1/orgs/org3/labels/templates/Default").AddTokenAuth(owner), http.StatusCreated)
	})

	t.Run("ReleaseNotes", func(t *testing.T) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/releases/generate-notes", api.GenerateReleaseNotesOption{TagName: "v9.9", Target: "master"}).AddTokenAuth(owner), http.StatusUnprocessableEntity) // the repository has releases: name the previous tag
		notes := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/releases/generate-notes", api.GenerateReleaseNotesOption{TagName: "v9.9", Target: "master", PreviousTag: "master"}).AddTokenAuth(owner), http.StatusOK), &api.ReleaseNotes{})
		assert.NotEmpty(t, notes.Content)
	})

	t.Run("DeletedBranch", func(t *testing.T) {
		MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/branches", api.CreateBranchRepoOption{BranchName: "gone", OldRefName: "master"}).AddTokenAuth(owner), http.StatusCreated)
		MakeRequest(t, NewRequest(t, "DELETE", repo1+"/branches/gone").AddTokenAuth(owner), http.StatusNoContent)
		var deleted []*api.DeletedBranch
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", repo1+"/deleted_branches").AddTokenAuth(owner), http.StatusOK), &deleted)
		require.NotEmpty(t, deleted)
		assert.Equal(t, "gone", deleted[0].Name, "newest first")
		restore := fmt.Sprintf("%s/deleted_branches/%d/restore", repo1, deleted[0].ID)
		MakeRequest(t, NewRequest(t, "POST", restore).AddTokenAuth(other), http.StatusForbidden)
		branch := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", restore).AddTokenAuth(owner), http.StatusCreated), &api.Branch{})
		assert.Equal(t, deleted[0].CommitSHA, branch.Commit.ID)
		MakeRequest(t, NewRequest(t, "POST", restore).AddTokenAuth(owner), http.StatusNotFound) // no longer deleted
	})

	t.Run("TimeEstimate", func(t *testing.T) {
		issue := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/issues/1/time_estimate", api.EditTimeEstimateOption{Seconds: 5400}).AddTokenAuth(owner), http.StatusOK), &api.Issue{})
		assert.EqualValues(t, 5400, issue.TimeEstimate)
		MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/issues/1/time_estimate", api.EditTimeEstimateOption{Seconds: 60}).AddTokenAuth(other), http.StatusForbidden)
		issue = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/issues/1/time_estimate", api.EditTimeEstimateOption{}).AddTokenAuth(owner), http.StatusOK), &api.Issue{})
		assert.Zero(t, issue.TimeEstimate)
	})

	t.Run("WatchOptions", func(t *testing.T) {
		w := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", repo1+"/subscription/options", api.RepoWatchOptions{Mode: "custom", Issues: true}).AddTokenAuth(owner), http.StatusOK), &api.RepoWatchOptions{})
		assert.Equal(t, api.RepoWatchOptions{Mode: "custom", Issues: true}, *w)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", repo1+"/subscription/options", api.RepoWatchOptions{Mode: "watch", Issues: true}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		w = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", repo1+"/subscription/options", api.RepoWatchOptions{Mode: "ignore"}).AddTokenAuth(owner), http.StatusOK), &api.RepoWatchOptions{})
		assert.Equal(t, "ignore", w.Mode)
		w = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", repo1+"/subscription/options").AddTokenAuth(owner), http.StatusOK), &api.RepoWatchOptions{})
		assert.Equal(t, "ignore", w.Mode)
	})

	t.Run("ApproveAllChecks", func(t *testing.T) {
		repo4 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 4}) // user5's, user4 writes to it
		sha := "c2d72f548424103f01ee1dc02889c1e2bff816b0"
		run := &actions_model.ActionRun{
			Title: "needs approval", RepoID: repo4.ID, OwnerID: repo4.OwnerID, WorkflowID: "test.yaml", Index: 2101,
			TriggerUserID: 2, Ref: "refs/heads/main", CommitSHA: sha, Event: "pull_request", TriggerEvent: "pull_request",
			Status: actions_model.StatusBlocked, NeedApproval: true,
		}
		require.NoError(t, db.Insert(t.Context(), run))
		require.NoError(t, db.Insert(t.Context(), &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: run.RepoID, OwnerID: run.OwnerID, CommitSHA: sha, Name: "job1", Attempt: 1, JobID: "job1",
			Status: actions_model.StatusBlocked, RunsOn: []string{"ubuntu-latest"}, WorkflowPayload: minimalConcurrentWorkflowPayload("job1"),
		}))
		writer := getTokenForLoggedInUser(t, loginUser(t, "user4"), auth_model.AccessTokenScopeWriteRepository)
		approve := "/api/v1/repos/user5/repo4/actions/approve-all-checks"
		MakeRequest(t, NewRequestWithJSON(t, "POST", approve, api.ApproveChecksOption{CommitSHA: sha, RunIDs: []int64{run.ID + 1}}).AddTokenAuth(writer), http.StatusConflict)
		runs := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", approve, api.ApproveChecksOption{CommitSHA: sha, RunIDs: []int64{run.ID}}).AddTokenAuth(writer), http.StatusOK), &api.ActionWorkflowRunsResponse{})
		require.Len(t, runs.Entries, 1)
		assert.Equal(t, run.ID, runs.Entries[0].ID)
		assert.EqualValues(t, 4, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}).ApprovedBy)
		runs = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", approve, api.ApproveChecksOption{CommitSHA: sha}).AddTokenAuth(writer), http.StatusOK), &api.ActionWorkflowRunsResponse{})
		assert.Empty(t, runs.Entries)
	})

	t.Run("AgentToken", func(t *testing.T) {
		token := anorakAPITaskToken(t)
		MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/releases/generate-notes", api.GenerateReleaseNotesOption{TagName: "v9.9", Target: "master", PreviousTag: "master"}).AddTokenAuth(token), http.StatusOK) // a read sent as POST
		MakeRequest(t, NewRequestWithJSON(t, "PUT", repo1+"/subscription/options", api.RepoWatchOptions{Mode: "participate"}).AddTokenAuth(token), http.StatusOK)                                                    // everyday: Do it
		r := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", repo1+"/actions/approve-all-checks", api.ApproveChecksOption{CommitSHA: "abc"}).AddTokenAuth(token), http.StatusForbidden), &struct{ Error, Group string }{})
		assert.Equal(t, []string{"needs_approval", "pipelines"}, []string{r.Error, r.Group})
	})
}
