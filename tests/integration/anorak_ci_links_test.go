// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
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
		assert.NotContains(t, body, "/links/add", "links are kept by Anorak: no list to manage")
		assert.Contains(t, body, "No pipelines yet. The store is made when the first one is saved.")
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", pageURL+"/links/add", map[string]string{"ci_repo_id": "2"}), http.StatusNotFound)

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
		first, second := use("one"), use("two")
		assert.Equal(t, []string{"repo2"}, linked(), "using a shared pipeline links its repo")
		require.NoError(t, anorak_service.DeleteTrigger(t.Context(), code, anorak_service.TriggerChangeBy{Doer: user2}, first.ID))
		assert.Equal(t, []string{"repo2"}, linked(), "another use keeps the link")
		require.NoError(t, anorak_service.DeleteTrigger(t.Context(), code, anorak_service.TriggerChangeBy{Doer: user2}, second.ID))
		assert.Empty(t, linked(), "the last use's Stop using unlinks it")

		store, _, err := anorak_service.EnsureOwnStore(t.Context(), user2, code)
		require.NoError(t, err)
		assert.Equal(t, []string{"repo1-ci"}, linked())
		readme := MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci/raw/branch/master/README.md"), http.StatusOK).Body.String()
		assert.True(t, strings.HasPrefix(readme, "# repo1-ci\n"))
		assert.Contains(t, readme, "pipeline store of user2/repo1")
		body = sess.MakeRequest(t, NewRequest(t, "GET", pageURL), http.StatusOK).Body.String()
		assert.Contains(t, body, `href="/user2/repo1-ci">Open as a repository</a>`)
		assert.Regexp(t, `data-clipboard-text="[^"]*/user2/repo1-ci\.git"`, body)
		require.Error(t, anorak_service.UnlinkCIRepo(t.Context(), user2, code, store.ID), "the store stays linked")
		require.NoError(t, anorak_service.LinkCIRepo(t.Context(), user2, code, ci)) // REST and agents still link by hand
		assert.Equal(t, []string{"repo1-ci", "repo2"}, linked())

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

		_, _, err = anorak_service.EnsureOwnStore(t.Context(), user2, app)
		require.NoError(t, err)
		appCI := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, Name: "app1-ci"})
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
		assert.NotContains(t, body, fmt.Sprintf(`<option value="%d"`, appCI.ID), "the repo's own store is never offered: its pipelines say what starts them")
	})
}
