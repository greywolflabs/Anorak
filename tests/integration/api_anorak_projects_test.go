// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

// TestAPIAnorakProjects: a person makes a project from a name through REST, and every answer about it says what it is
// and who sees its chats, to whoever may read it.
func TestAPIAnorakProjects(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))
	user2 := loginUser(t, "user2")
	token := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
	userOnly := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteUser)
	publicOnly := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopePublicOnly, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
	token4 := getTokenForLoggedInUser(t, loginUser(t, "user4"), auth_model.AccessTokenScopeReadRepository)
	call := func(token, method, path string, body any, status int) *httptest.ResponseRecorder {
		t.Helper()
		return MakeRequest(t, NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token), status)
	}
	option := api.CreateAgentProjectOption{Name: "Home lab plans", Color: "blue"}

	call(userOnly, "POST", "/user/agents/projects", option, http.StatusForbidden)
	call(publicOnly, "POST", "/user/agents/projects", option, http.StatusForbidden)

	project := DecodeJSON(t, call(token, "POST", "/user/agents/projects", option, http.StatusCreated), &api.Repository{})
	assert.Equal(t, "user2/home-lab-plans", project.FullName)
	assert.True(t, project.Private)
	assert.False(t, project.Empty)
	assert.True(t, project.HasCode)
	assert.False(t, project.HasIssues || project.HasPullRequests || project.HasProjects || project.HasActions || project.HasWiki || project.HasReleases || project.HasPackages)
	is := func(r *api.Repository, seenBy string) {
		t.Helper()
		assert.Equal(t, []any{true, "Home lab plans", seenBy}, []any{*r.Project, r.ProjectName, r.SeenBy})
	}
	is(project, "only_you")
	resp := call(token, "POST", "/user/agents/projects", option, http.StatusConflict)
	assert.Equal(t, "name_taken", DecodeJSON(t, resp, &api.AgentError{}).Error)

	is(DecodeJSON(t, call(token, "GET", "/repos/user2/home-lab-plans", nil, http.StatusOK), &api.Repository{}), "only_you")
	code := DecodeJSON(t, call(token, "GET", "/repos/user2/repo1", nil, http.StatusOK), &api.Repository{})
	assert.Equal(t, []any{false, "", ""}, []any{*code.Project, code.ProjectName, code.SeenBy})
	for _, r := range DecodeJSON(t, call(token, "GET", "/user/repos?limit=50", nil, http.StatusOK), []*api.Repository{}) {
		assert.Equal(t, r.ID == project.ID, *r.Project, r.FullName)
	}

	call(token4, "GET", "/repos/user2/home-lab-plans", nil, http.StatusNotFound)
	call(token, "PUT", "/repos/user2/home-lab-plans/collaborators/user4", api.AddCollaboratorOption{Permission: new(api.RepoWritePermissionRead)}, http.StatusNoContent)
	is(DecodeJSON(t, call(token4, "GET", "/repos/user2/home-lab-plans", nil, http.StatusOK), &api.Repository{}), "others")
	is(DecodeJSON(t, call(token, "GET", "/repos/user2/home-lab-plans", nil, http.StatusOK), &api.Repository{}), "others")

	// whoever reads a fork may not read the project it is of
	org := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
	call(org, "POST", "/repos/user2/home-lab-plans/forks", api.CreateForkOption{Organization: new("org3")}, http.StatusAccepted)
	fork := DecodeJSON(t, call(token, "GET", "/repos/org3/home-lab-plans", nil, http.StatusOK), &api.Repository{})
	assert.False(t, *fork.Project, "a fork is a code repository")
	assert.Nil(t, fork.Parent.Project)
	assert.Empty(t, fork.Parent.ProjectName+fork.Parent.SeenBy)

	// Add code: its admin only, once; the parts come on and the name stays as the description
	call(token4, "POST", "/repos/user2/home-lab-plans/agents/project/code", nil, http.StatusForbidden)
	added := DecodeJSON(t, call(token, "POST", "/repos/user2/home-lab-plans/agents/project/code", nil, http.StatusOK), &api.Repository{})
	assert.Equal(t, []any{false, "", "", "Home lab plans"}, []any{*added.Project, added.ProjectName, added.SeenBy, added.Description})
	assert.True(t, added.HasIssues && added.HasPullRequests && added.HasActions && added.HasCode)
	resp = call(token, "POST", "/repos/user2/home-lab-plans/agents/project/code", nil, http.StatusNotFound)
	assert.Equal(t, "not_a_project", DecodeJSON(t, resp, &api.AgentError{}).Error)
}
