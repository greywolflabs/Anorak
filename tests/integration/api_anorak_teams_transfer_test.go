// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"testing"

	auth_model "gitea.dev/models/auth"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakTeamsTransfer: the API of the team and transfer actions Gitea had none for (leaving a team, team
// invites by email, cancelling a transfer) does what the pages do, and an agent's token meets each route's group.
func TestAPIAnorakTeamsTransfer(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	owner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteUser)
	member := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteOrganization)

	t.Run("Invites", func(t *testing.T) {
		invites := "/api/v1/teams/2/invites" // org3's team1; user2 owns org3
		invite := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", invites, api.CreateTeamInviteOption{Email: "someone@example.com"}).AddTokenAuth(owner), http.StatusCreated), &api.TeamInvite{})
		assert.Equal(t, "user2", invite.Inviter)
		MakeRequest(t, NewRequestWithJSON(t, "POST", invites, api.CreateTeamInviteOption{Email: "someone@example.com"}).AddTokenAuth(owner), http.StatusConflict)
		MakeRequest(t, NewRequestWithJSON(t, "POST", invites, api.CreateTeamInviteOption{Email: "not an address"}).AddTokenAuth(owner), http.StatusUnprocessableEntity)
		MakeRequest(t, NewRequestWithJSON(t, "POST", invites, api.CreateTeamInviteOption{Email: "other@example.com"}).AddTokenAuth(member), http.StatusForbidden)
		var list []*api.TeamInvite
		DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", invites).AddTokenAuth(owner), http.StatusOK), &list)
		require.Len(t, list, 1)
		assert.Equal(t, "someone@example.com", list[0].Email)
		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/%d", invites, invite.ID)).AddTokenAuth(owner), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("%s/%d", invites, invite.ID)).AddTokenAuth(owner), http.StatusNotFound)
	})

	t.Run("Leave", func(t *testing.T) {
		MakeRequest(t, NewRequest(t, "POST", "/api/v1/teams/1/leave").AddTokenAuth(owner), http.StatusUnprocessableEntity) // org3's last owner
		MakeRequest(t, NewRequest(t, "POST", "/api/v1/teams/2/leave").AddTokenAuth(member), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "POST", "/api/v1/teams/2/leave").AddTokenAuth(member), http.StatusNotFound)
	})

	t.Run("CancelTransfer", func(t *testing.T) {
		repo := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/repos", api.CreateRepoOption{Name: "to-move"}).AddTokenAuth(owner), http.StatusCreated), &api.Repository{})
		path := "/api/v1/repos/" + repo.FullName + "/transfer"
		MakeRequest(t, NewRequest(t, "POST", path+"/cancel").AddTokenAuth(owner), http.StatusNotFound)
		MakeRequest(t, NewRequestWithJSON(t, "POST", path, api.TransferRepoOption{NewOwner: "user4"}).AddTokenAuth(owner), http.StatusCreated) // waits for user4
		MakeRequest(t, NewRequest(t, "POST", path+"/cancel").AddTokenAuth(member), http.StatusForbidden)
		repo = DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", path+"/cancel").AddTokenAuth(owner), http.StatusOK), &api.Repository{})
		assert.Nil(t, repo.RepoTransfer)
		MakeRequest(t, NewRequest(t, "POST", path+"/accept").AddTokenAuth(member), http.StatusNotFound)
	})

	t.Run("AgentToken", func(t *testing.T) {
		token := anorakAPITaskToken(t)
		type refusal struct{ Error, Group string }
		for _, c := range []struct{ path, group string }{
			{"/api/v1/teams/2/invites", "access"},
			{"/api/v1/teams/2/leave", "access"},
			{"/api/v1/repos/user2/repo1/transfer/cancel", "delete"},
		} {
			r := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", c.path, api.CreateTeamInviteOption{Email: "x@example.com"}).AddTokenAuth(token), http.StatusForbidden), &refusal{})
			assert.Equal(t, []string{"needs_approval", c.group}, []string{r.Error, r.Group}, c.path)
		}
	})
}
