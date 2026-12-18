// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	repo_module "gitea.dev/modules/repository"
	"gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnorakCILinks(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) { // creating a CI repo commits through the hooks
		const repoID = 1 // user2/repo1
		pageURL := "/user2/repo1/settings/pipelines"

		sess := loginUser(t, "user2")
		ci := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2
		require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), ci))
		org := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // org3/repo3
		require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), org))
		linked := func() []string {
			repos, err := anorak_model.ListCILinks(t.Context(), repoID)
			require.NoError(t, err)
			names := make([]string, 0, len(repos))
			for _, r := range repos {
				names = append(names, r.Name)
			}
			return names
		}

		body := sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusOK).Body.String()
		assert.Contains(t, body, pageURL+"/link?ci_repo_id=2", "a pipeline repository it may use is offered")
		assert.Contains(t, body, "People who can change user2/repo2 can change what runs here, with this repository&#39;s secrets.")
		assert.NotContains(t, body, "data-pipeline-store", "no store card: nothing makes one")

		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
		use := func(name string) *anorak_model.Trigger {
			t.Helper()
			tr, err := anorak_service.CreateTrigger(t.Context(), code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
				Name: name, CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "x.yaml", Enabled: true,
				Events: []*anorak_model.EventConfig{{Type: "workflow_dispatch"}},
			})
			require.NoError(t, err)
			return tr
		}
		_, err := repo_module.SyncRepoBranches(t.Context(), ci.ID, user2.ID) // the fixture has no branch rows for repo2
		require.NoError(t, err)
		testCreateFileInBranch(t, user2, ci, createFileInBranchOptions{OldBranch: ci.DefaultBranch}, map[string]string{"x.yaml": "on: workflow_call\njobs:\n  b:\n    runs-on: x\n    steps: [{run: make}]\n"})
		first := use("one")
		assert.Empty(t, linked(), "using a shared pipeline links nothing")
		require.NoError(t, anorak_service.DeleteTrigger(t.Context(), code, anorak_service.TriggerChangeBy{Doer: user2}, first.ID))

		rows := func() []*anorak_model.Trigger {
			all, err := anorak_model.ListTriggers(t.Context(), repoID)
			require.NoError(t, err)
			return slices.DeleteFunc(all, func(tr *anorak_model.Trigger) bool { return !tr.IsFileOwned() || tr.CIRepoID != ci.ID })
		}
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/link?ci_repo_id=2", map[string]string{}), http.StatusOK)
		assert.Equal(t, []string{"repo2"}, linked())
		got := rows()
		require.Len(t, got, 1, "linking makes a row for each pipeline, one called by others too")
		assert.Equal(t, "x.yaml", got[0].File)
		assert.Equal(t, []*anorak_model.EventConfig{{Type: "workflow_dispatch"}}, got[0].Events, "only ▶ Run now starts it")
		assert.True(t, got[0].Enabled)
		assert.EqualValues(t, 2, got[0].CreatedBy, "the admin who linked")
		body = sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusOK).Body.String()
		assert.Contains(t, body, pageURL+"/unlink?ci_repo_id=2")
		assert.Contains(t, body, "1 pipeline")
		loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/unlink?ci_repo_id=2", map[string]string{}), http.StatusNotFound) // settings are admins'
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/unlink?ci_repo_id=2", map[string]string{}), http.StatusOK)
		assert.Empty(t, linked())
		assert.Empty(t, rows(), "unlinking removes its rows")

		store := linkedPipelineRepo(t, user2, code)
		require.NoError(t, anorak_service.LinkCIRepo(t.Context(), user2, code, ci)) // REST and agents still link by hand
		assert.Equal(t, []string{"repo1-ci", "repo2"}, linked())
		require.NoError(t, anorak_service.UnlinkCIRepo(t.Context(), user2, code, store.ID))
		assert.Equal(t, []string{"repo2"}, linked(), "every link unlinks")

		create := func(fields map[string]string) *repo_model.Repository {
			fields["uid"] = "2"
			sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/repo/create", fields), http.StatusSeeOther)
			return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, Name: fields["repo_name"]})
		}
		linksOf := func(repo *repo_model.Repository) []string {
			repos, err := anorak_model.ListCILinks(t.Context(), repo.ID)
			require.NoError(t, err)
			names := make([]string, 0, len(repos))
			for _, r := range repos {
				names = append(names, r.Name)
			}
			return names
		}

		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/repo/create"), http.StatusOK).Body.String(), `name="ci_link"`, "the create page asks nothing about pipelines")
		app := create(map[string]string{"repo_name": "app1"})
		assert.Empty(t, linksOf(app))
		unittest.AssertNotExistsBean(t, &repo_model.Repository{OwnerID: 2, Name: "app1-ci"})
		typed := create(map[string]string{"repo_name": "shared-ci", "repo_type": "pipeline"})
		isCI, err := anorak_model.IsPipelineRepo(t.Context(), typed.ID)
		require.NoError(t, err)
		assert.True(t, isCI, "Pipeline repository still makes a shared one")

		resp := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/repo/migrate", map[string]string{
			"service":    strconv.Itoa(int(structs.PlainGitService)),
			"clone_addr": u.String() + "user2/repo1.git",
			"repo_name":  "imported",
			"uid":        "2",
			// "Offer to move workflows to pipelines" unticked
			"move_offer_shown": "1",
		}), http.StatusSeeOther)
		assert.Equal(t, "/user2/imported", resp.Header().Get("Location"))
		imported := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, Name: "imported"})
		assert.Empty(t, linksOf(imported))
		move, err := anorak_model.GetWorkflowMove(t.Context(), imported.ID)
		require.NoError(t, err)
		assert.True(t, move.Dismissed, "no move offer")

		appCI := linkedPipelineRepo(t, user2, app)
		assert.Equal(t, "/user2/app1/pipelines", sess.MakeRequest(t, NewRequest(t, "GET", "/user2/app1/triggers"), http.StatusFound).Header().Get("Location"), "the Triggers page went")
		shared, err := repo_service.CreateRepositoryDirectly(t.Context(), user2, user2, repo_service.CreateRepoOptions{Name: "team-ci", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), shared))
		testCreateFileInBranch(t, user2, shared, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"team-a/build.yml": "on: workflow_call\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n"})
		useLink := fmt.Sprintf("/user2/app1/triggers/new?ci_repo=%d&pipelines=team-a%%2fbuild.yml", shared.ID)
		useLink = sess.MakeRequest(t, NewRequest(t, "GET", useLink), http.StatusFound).Header().Get("Location")
		assert.True(t, strings.HasPrefix(useLink, "/user2/app1/pipelines/shared/new?"), "Add Trigger's address opens Use a shared pipeline, prefill kept")
		body = sess.MakeRequest(t, NewRequest(t, "GET", useLink), http.StatusOK).Body.String()
		assert.Contains(t, body, fmt.Sprintf(`<option value="%d" selected>team-ci</option>`, shared.ID))
		assert.Contains(t, body, `<optgroup label="team-a/"><option value="team-a/build.yml" selected>`, "the picker groups files by folder")
		assert.Contains(t, body, fmt.Sprintf(`<option value="%d">app1-ci</option>`, appCI.ID), "a linked pipeline repository's files can be used one by one too")
	})
}
