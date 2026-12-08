// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/convert"
	pull_service "gitea.dev/services/pull"
	files_service "gitea.dev/services/repository/files"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakSelfWorkflows(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		session := loginUser(t, user2.Name)
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: createActionsTestRepo(t, token, "anorak-self-workflows", false).ID})
		require.NoError(t, anorak_service.SetPipelineRepo(t.Context(), repo, true))

		const schedule = "  schedule:\n    - cron: '0 0 1 1 *'\n"
		workflow := func(name, schedule string) string {
			return "on:\n  push:\n  pull_request_target:\n  workflow_dispatch:\n" + schedule + "jobs:\n  job:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo " + name + "\n"
		}
		scheduled := func(t *testing.T) []string {
			rows, err := db.Find[actions_model.ActionSchedule](t.Context(), actions_model.FindScheduleOptions{RepoID: repo.ID})
			require.NoError(t, err)
			ids := make([]string, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.WorkflowID)
			}
			slices.Sort(ids)
			return ids
		}
		dispatch := func(t *testing.T, workflowID string, status int) {
			req := NewRequestWithURLValues(t, "POST", fmt.Sprintf("/api/v1/repos/%s/actions/workflows/%s/dispatches", repo.FullName(), workflowID), url.Values{"ref": {"main"}}).
				AddTokenAuth(token)
			MakeRequest(t, req, status)
		}
		storeSchedule := func(t *testing.T, from *actions_model.ActionSchedule, workflowID string) *actions_model.ActionSchedule {
			row := *from
			row.ID, row.WorkflowID, row.Specs = 0, workflowID, []string{"0 0 1 1 *"}
			require.NoError(t, actions_model.CreateScheduleTaskBySchedules(t.Context(), []*actions_model.ActionSchedule{&row}))
			return &row
		}

		t.Run("Push", func(t *testing.T) {
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
				".gitea/workflows/self-lint.yml": workflow("lint", schedule),
				".gitea/workflows/build.yml":     workflow("build", schedule),
			})
			assert.Equal(t, 1, unittest.GetCount(t, &actions_model.ActionRun{RepoID: repo.ID}))
			unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "self-lint.yml"})
			assert.Equal(t, []string{"self-lint.yml"}, scheduled(t))
		})

		t.Run("PullRequestTarget", func(t *testing.T) {
			testCreateFileInBranch(t, user2, repo, createFileInBranchOptions{OldBranch: "main", NewBranch: "pr"}, map[string]string{"pr.txt": "pr"})
			require.NoError(t, pull_service.NewPullRequest(t.Context(), &pull_service.NewPullRequestOptions{
				Repo:        repo,
				Issue:       &issues_model.Issue{RepoID: repo.ID, Title: "pr", PosterID: user2.ID, Poster: user2, IsPull: true},
				PullRequest: &issues_model.PullRequest{HeadRepoID: repo.ID, BaseRepoID: repo.ID, HeadBranch: "pr", BaseBranch: "main", HeadRepo: repo, BaseRepo: repo, Type: issues_model.PullRequestGitea},
			}))
			unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, TriggerEvent: "pull_request_target", WorkflowID: "self-lint.yml"})
			unittest.AssertNotExistsBean(t, &actions_model.ActionRun{RepoID: repo.ID, TriggerEvent: "pull_request_target", WorkflowID: "build.yml"})
		})

		t.Run("UnmarkRestoresSchedules", func(t *testing.T) {
			require.NoError(t, anorak_service.SetPipelineRepo(t.Context(), repo, false))
			assert.Equal(t, []string{"build.yml", "self-lint.yml"}, scheduled(t))
			dispatch(t, "build.yml", http.StatusNoContent)
		})
		oldBuild := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, WorkflowID: "build.yml"})

		t.Run("MarkRemovesSchedules", func(t *testing.T) {
			require.NoError(t, anorak_service.SetPipelineRepo(t.Context(), repo, true))
			assert.Equal(t, []string{"self-lint.yml"}, scheduled(t))

			req := NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/%s/actions/workflows", repo.FullName())).AddTokenAuth(token)
			list := DecodeJSON(t, MakeRequest(t, req, http.StatusOK), &api.ActionWorkflowResponse{})
			require.Len(t, list.Workflows, 1)
			assert.Equal(t, ".gitea/workflows/self-lint.yml", list.Workflows[0].Path)

			doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/"+repo.FullName()+"/pipelines"), http.StatusOK).Body)
			listed := doc.doc.Find(`.pb-wf-list .pb-f`).Map(func(_ int, s *goquery.Selection) string { return s.AttrOr("data-workflow", "") })
			assert.Equal(t, []string{"self-lint.yml"}, listed, "Files lists only the self- workflows")
		})

		t.Run("Dispatch", func(t *testing.T) {
			dispatch(t, "build.yml", http.StatusForbidden)
			dispatch(t, "self-lint.yml", http.StatusNoContent)
		})

		t.Run("Rerun", func(t *testing.T) {
			oldBuild.Status = actions_model.StatusSuccess
			require.NoError(t, actions_model.UpdateRun(t.Context(), oldBuild, "status"))
			_, err := actions_service.RerunWorkflowRunJobs(t.Context(), repo, oldBuild, user2, nil)
			assert.ErrorContains(t, err, "only self- workflows")

			sourceID := oldBuild.WorkflowRepoID
			oldBuild.IsScopedRun, oldBuild.WorkflowRepoID = true, repo.ID // as a scoped workflow of the CI repo ran before
			require.NoError(t, actions_model.UpdateRun(t.Context(), oldBuild, "is_scoped_run", "workflow_repo_id"))
			_, err = actions_service.RerunWorkflowRunJobs(t.Context(), repo, oldBuild, user2, nil)
			assert.ErrorContains(t, err, "a pipeline repository's files run only from triggers")
			oldBuild.IsScopedRun, oldBuild.WorkflowRepoID = false, sourceID
			require.NoError(t, actions_model.UpdateRun(t.Context(), oldBuild, "is_scoped_run", "workflow_repo_id"))
		})

		t.Run("EarlierRunStillCompletes", func(t *testing.T) {
			wf, err := convert.ResolveActionWorkflowForRun(t.Context(), repo, oldBuild)
			require.NoError(t, err)
			assert.Equal(t, ".gitea/workflows/build.yml", wf.Path)
		})

		selfSchedule := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionSchedule{RepoID: repo.ID, WorkflowID: "self-lint.yml"})
		t.Run("StartTaskSkipsStoredRow", func(t *testing.T) {
			stored := storeSchedule(t, selfSchedule, "build.yml")
			_, err := db.GetEngine(t.Context()).Where("repo_id = ?", repo.ID).Cols("next").
				Update(&actions_model.ActionScheduleSpec{Next: timeutil.TimeStamp(time.Now().Add(-time.Minute).Unix())})
			require.NoError(t, err)
			require.NoError(t, actions_service.StartScheduleTasks(t.Context()))
			unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{RepoID: repo.ID, ScheduleID: selfSchedule.ID})
			unittest.AssertNotExistsBean(t, &actions_model.ActionRun{RepoID: repo.ID, ScheduleID: stored.ID})
		})

		t.Run("UnmarkWithoutSchedules", func(t *testing.T) {
			_, err := files_service.ChangeRepoFiles(t.Context(), repo, user2, &files_service.ChangeRepoFilesOptions{
				OldBranch: "main",
				Message:   "drop the schedules",
				Files: []*files_service.ChangeRepoFile{
					{Operation: "update", TreePath: ".gitea/workflows/self-lint.yml", ContentReader: strings.NewReader(workflow("lint", ""))},
					{Operation: "update", TreePath: ".gitea/workflows/build.yml", ContentReader: strings.NewReader(workflow("build", ""))},
				},
			})
			require.NoError(t, err)
			assert.Empty(t, scheduled(t))

			storeSchedule(t, selfSchedule, "build.yml")
			require.NoError(t, anorak_service.SetPipelineRepo(t.Context(), repo, false))
			assert.Empty(t, scheduled(t))
		})
	})
}
