// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoSettingsPipelines(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	const repoID = 1 // user2/repo1
	pageURL := "/user2/repo1/settings/pipelines"

	t.Run("NonAdminDenied", func(t *testing.T) {
		sess := loginUser(t, "user4") // not an admin of user2/repo1
		sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusNotFound)
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/repo", map[string]string{"pipeline_repo": "on"}), http.StatusNotFound)
		isPipelineRepo, err := anorak_model.IsPipelineRepo(t.Context(), repoID)
		require.NoError(t, err)
		assert.False(t, isPipelineRepo)
	})

	t.Run("AdminTogglePipelineRepo", func(t *testing.T) {
		sess := loginUser(t, "user2")
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/repo", map[string]string{"pipeline_repo": "on"}), http.StatusOK)
		isPipelineRepo, err := anorak_model.IsPipelineRepo(t.Context(), repoID)
		require.NoError(t, err)
		assert.True(t, isPipelineRepo)
		resp := sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusOK)
		assert.Contains(t, resp.Body.String(), `name="pipeline_repo" type="checkbox" checked`)
		assert.Contains(t, resp.Body.String(), "anywhere in this repo, like build.yaml", "the page explains what a pipeline repo holds")

		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/repo", map[string]string{}), http.StatusOK)
		isPipelineRepo, err = anorak_model.IsPipelineRepo(t.Context(), repoID)
		require.NoError(t, err)
		assert.False(t, isPipelineRepo)
	})

	t.Run("CreateAsCIRepo", func(t *testing.T) {
		sess := loginUser(t, "user2")
		body := sess.MakeRequest(t, NewRequest(t, "GET", "/repo/create"), http.StatusOK).Body.String()
		assert.Contains(t, body, `name="repo_type" value="code" checked`, "a new repo is a code repo unless picked otherwise")
		for name, repoType := range map[string]string{"new-ci": "pipeline", "new-code": "code"} {
			sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/repo/create", map[string]string{"uid": "2", "repo_name": name, "repo_type": repoType}), http.StatusSeeOther)
			repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, Name: name})
			isPipelineRepo, err := anorak_model.IsPipelineRepo(t.Context(), repo.ID)
			require.NoError(t, err)
			assert.Equal(t, repoType == "pipeline", isPipelineRepo, name)
		}
	})
}
