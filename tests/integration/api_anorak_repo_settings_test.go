// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakRepoSettings: the API of the settings pages Gitea had none for (public access, Actions token
// permissions, collaborative owners, LFS objects) does what the pages do, for repository admins, and an agent's token
// meets each route's group.
func TestAPIAnorakRepoSettings(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	owner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteOrganization)
	other := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	private := "/api/v1/repos/user2/repo2"
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", private, api.EditRepoOption{HasActions: new(true)}).AddTokenAuth(owner), http.StatusOK)

	t.Run("PublicAccess", func(t *testing.T) {
		access := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", private+"/public_access").AddTokenAuth(owner), http.StatusOK), &api.RepoPublicAccess{})
		assert.Equal(t, "not-set", (*access)["repo.code"])
		anonymousCode := func() perm.AccessMode {
			p, err := access_model.GetDoerRepoPermission(t.Context(), unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}), nil)
			require.NoError(t, err)
			return p.UnitAccessMode(unit.TypeCode)
		}
		assert.Equal(t, perm.AccessModeNone, anonymousCode())
		access = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", private+"/public_access", api.RepoPublicAccess{"repo.code": "anonymous-read"}).AddTokenAuth(owner), http.StatusOK), &api.RepoPublicAccess{})
		assert.Equal(t, "anonymous-read", (*access)["repo.code"])
		assert.Equal(t, "not-set", (*access)["repo.issues"], "units left out keep their value")
		assert.Equal(t, perm.AccessModeRead, anonymousCode(), "a private repository shows its code to everyone now")
		MakeRequest(t, NewRequestWithJSON(t, "PUT", private+"/public_access", api.RepoPublicAccess{"repo.code": "everyone-write"}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", private+"/public_access", api.RepoPublicAccess{"repo.nope": "not-set"}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", "/api/v1/repos/user2/repo1/public_access", api.RepoPublicAccess{"repo.code": "not-set"}).AddTokenAuth(other), http.StatusForbidden)
		MakeRequest(t, NewRequestWithJSON(t, "PUT", private+"/public_access", api.RepoPublicAccess{"repo.code": "not-set"}).AddTokenAuth(owner), http.StatusOK)
		assert.Equal(t, perm.AccessModeNone, anonymousCode())
	})

	t.Run("ActionsPermissions", func(t *testing.T) {
		perms := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", private+"/actions/permissions").AddTokenAuth(owner), http.StatusOK), &api.ActionsTokenPermissions{})
		assert.False(t, *perms.OverrideOwnerConfig)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", private+"/actions/permissions", map[string]any{"token_permission_mode": "restricted"}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		perms = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", private+"/actions/permissions", map[string]any{
			"override_owner_config": true, "token_permission_mode": "restricted", "max_token_permissions": map[string]string{"repo.code": "read"},
		}).AddTokenAuth(owner), http.StatusOK), &api.ActionsTokenPermissions{})
		assert.Equal(t, "restricted", perms.TokenPermissionMode)
		assert.Equal(t, "read", perms.MaxTokenPermissions["repo.code"])
		assert.Equal(t, "none", perms.MaxTokenPermissions["repo.issues"], "a unit left out of the limit is none")
		perms = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", private+"/actions/permissions", map[string]any{"max_token_permissions": nil}).AddTokenAuth(owner), http.StatusOK), &api.ActionsTokenPermissions{})
		assert.Nil(t, perms.MaxTokenPermissions)
		assert.Equal(t, "restricted", perms.TokenPermissionMode, "fields left out keep their value")

		perms = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/orgs/org3/actions/permissions", map[string]any{
			"token_permission_mode": "restricted", "allowed_cross_repos": []string{"repo3"},
		}).AddTokenAuth(owner), http.StatusOK), &api.ActionsTokenPermissions{})
		assert.Equal(t, []string{"repo3"}, perms.AllowedCrossRepos)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/orgs/org3/actions/permissions", map[string]any{"allowed_cross_repos": []string{"nope"}}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/actions/permissions").AddTokenAuth(owner), http.StatusOK)
	})

	t.Run("CollaborativeOwners", func(t *testing.T) {
		MakeRequest(t, NewRequest(t, "PUT", private+"/actions/collaborative_owners/user4").AddTokenAuth(owner), http.StatusNoContent)
		var owners []*api.User
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", private+"/actions/collaborative_owners").AddTokenAuth(owner), http.StatusOK), &owners)
		require.Len(t, owners, 1)
		assert.Equal(t, "user4", owners[0].UserName)
		MakeRequest(t, NewRequest(t, "DELETE", private+"/actions/collaborative_owners/user4").AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", private+"/actions/collaborative_owners/user4").AddTokenAuth(owner), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "PUT", "/api/v1/repos/user2/repo1/actions/collaborative_owners/user4").AddTokenAuth(owner), http.StatusUnprocessableEntity)
	})

	t.Run("LFS", func(t *testing.T) {
		oid := storeObjectInRepo(t, 1, "an LFS object for the API")
		objects := "/api/v1/repos/user2/repo1/lfs/objects"
		var list []*api.LFSObject
		resp := MakeRequest(t, NewRequest(t, "GET", objects).AddTokenAuth(owner), http.StatusOK)
		DecodeJSON(t, resp, &list)
		require.NotEmpty(t, list)
		assert.Equal(t, oid, list[len(list)-1].Oid)
		assert.NotEmpty(t, resp.Header().Get("X-Total-Count"))
		MakeRequest(t, NewRequest(t, "DELETE", objects+"/"+oid).AddTokenAuth(other), http.StatusForbidden)
		MakeRequest(t, NewRequest(t, "DELETE", objects+"/"+oid).AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", objects+"/"+oid).AddTokenAuth(owner), http.StatusNotFound)
		MakeRequest(t, NewRequest(t, "DELETE", objects+"/not-an-oid").AddTokenAuth(owner), http.StatusUnprocessableEntity)
	})

	t.Run("AgentToken", func(t *testing.T) {
		token := anorakAPITaskToken(t)
		type refusal struct{ Error, Group string }
		for _, c := range []struct{ method, path, group string }{
			{"PUT", "/api/v1/repos/user2/repo1/public_access", "repo_settings"},
			{"PATCH", "/api/v1/repos/user2/repo1/actions/permissions", "repo_settings"},
			{"PUT", "/api/v1/repos/user2/repo1/actions/collaborative_owners/user4", "access"},
			{"DELETE", "/api/v1/repos/user2/repo1/lfs/objects/abc", "delete"},
		} {
			r := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, c.method, c.path, map[string]any{}).AddTokenAuth(token), http.StatusForbidden), &refusal{})
			assert.Equal(t, []string{"needs_approval", c.group}, []string{r.Error, r.Group}, c.path)
		}
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1/public_access").AddTokenAuth(token), http.StatusOK) // reading is never asked about
	})
}

// anorakAPITaskToken starts a task on user2/repo1 and answers its push token, which works as user2 with the task's
// groups (their starting settings).
func anorakAPITaskToken(t *testing.T) string {
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	enableAnorakAgents(t, repo.ID)
	conn := connectAnorakEngine(t, repo.ID, user2.ID)
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
	require.NoError(t, err)
	created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{
		Op: anorak_service.OpCreate, Title: "API", BaseBranch: "master", Engine: "claude", Text: "look", IdempotencyKey: uuid.NewString(),
	})
	require.NoError(t, err)
	attempt, _, _, err := anorak_service.GrantLease(ctx, repo, created.Index, conn.RunnerID, conn.ID)
	require.NoError(t, err)
	return anorak_model.AgentPushToken(attempt)
}
