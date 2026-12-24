// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakMemberPipelineUse: user2's own repo uses org3's pipeline repo, which team1 (user2 in it) can read, while
// its admins let members' own repos use it.
func TestAnorakMemberPipelineUse(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		org3 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
		code, _, _ := newAnorakRepos(t, user2, "member", map[string]string{"unused.yaml": "on: push\njobs: {}\n"})
		ci, err := repo_service.CreateRepositoryDirectly(ctx, user2, org3, repo_service.CreateRepoOptions{Name: "member-ci", AutoInit: true, Readme: "Default", DefaultBranch: "main"}, true)
		require.NoError(t, err)
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, ci))
		require.NoError(t, db.Insert(ctx, &organization.TeamRepo{OrgID: 3, TeamID: 2, RepoID: ci.ID}))
		testCreateFileInBranch(t, user2, ci, createFileInBranchOptions{OldBranch: "main"}, map[string]string{
			"build.yaml": "on:\n  workflow_call:\njobs:\n  build:\n    runs-on: x\n    steps: [{run: make}]\n",
			"test.yaml":  "on: push\njobs:\n  test:\n    runs-on: x\n    steps: [{run: make test}]\n",
		})
		sess := loginUser(t, "user2")
		settings := "/" + ci.FullName() + "/settings/pipelines"
		share := func(on bool) {
			values := map[string]string{}
			if on {
				values["members_own_repos"] = "on"
			}
			sess.MakeRequest(t, NewRequestWithValues(t, "POST", settings+"/members", values), http.StatusOK)
		}
		newUse := "/" + code.FullName() + "/pipelines/shared/new"
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", newUse), http.StatusOK).Body.String(), ci.FullName(), "off by default")

		share(true)
		doc := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", settings), http.StatusOK).Body).doc
		_, checked := doc.Find("#members_own_repos").Attr("checked")
		assert.True(t, checked)
		doc = NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", newUse), http.StatusOK).Body).doc
		assert.Equal(t, ci.FullName(), doc.Find(fmt.Sprintf(`#ci_repo option[value="%d"]`, ci.ID)).Text(), "named with its owner")
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		links := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/"+code.FullName()+"/pipelines/links").AddTokenAuth(token), http.StatusOK), &api.PipelineLinks{})
		assert.Contains(t, links.Linkable, ci.FullName())

		use, err := anorak_service.CreateTrigger(ctx, code, anorak_service.TriggerChangeBy{Doer: user2}, anorak_service.TriggerOptions{
			Name: "build", CIRepoID: ci.ID, CIRefType: anorak_model.CIRefBranch, Pipelines: "build.yaml", Enabled: true,
			Events: []*anorak_model.EventConfig{{Type: "push"}},
		})
		require.NoError(t, err)
		linked, err := anorak_model.IsCILinked(ctx, code.ID, ci.ID)
		require.NoError(t, err)
		assert.False(t, linked, "using one pipeline links nothing")
		require.NoError(t, anorak_service.LinkCIRepo(ctx, user2, code, ci))
		rows, err := anorak_model.ListFileTriggers(ctx, code.ID, ci.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1, "build.yaml is used by hand, so only test.yaml gets a linked row")
		assert.True(t, rows[0].Enabled)

		share(false)
		page := fmt.Sprintf("/%s/pipelines/shared/%d", code.FullName(), use.ID)
		doc = NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body).doc
		assert.Contains(t, doc.Find(`[data-testid="shared-use-off"]`).Text(), "stopped sharing with members' own repositories")
		assert.Equal(t, "off", doc.Find(fmt.Sprintf(`.pb-f[data-use="%d"] .pb-ftag`, use.ID)).Text())
		assert.Equal(t, 0, doc.Find(fmt.Sprintf(`a[href$="/triggers/%d/run"]`, use.ID)).Length(), "nothing to run")
		sess.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/%s/triggers/%d/enable", code.FullName(), use.ID)), http.StatusOK)
		flash := sess.GetCookieFlashMessage()
		assert.Contains(t, flash.ErrorMsg, "can't be turned on")
		got, err := anorak_model.GetTrigger(ctx, code.ID, use.ID)
		require.NoError(t, err)
		assert.False(t, got.Enabled)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.Trigger{ID: rows[0].ID}).Enabled, "the linked pipeline turns off too")
	})
}
