// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakAgentPermissions: what agents may do, over the API and in the settings box, which save the same setting
// and retire the older allow-all one.
func TestAPIAnorakAgentPermissions(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	connectAnorakEngine(t, 1, 2)
	session := loginUser(t, "user2")
	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser)
	call := func(method string, body any, status int) api.AgentPermissions {
		t.Helper()
		resp := MakeRequest(t, NewRequestWithJSON(t, method, "/api/v1/user/agents/permissions", body).AddTokenAuth(token), status)
		var perms api.AgentPermissions
		if status == http.StatusOK {
			DecodeJSON(t, resp, &perms)
		} else {
			assert.Equal(t, "invalid", DecodeJSON(t, resp, &api.AgentError{}).Error)
		}
		return perms
	}

	require.NoError(t, user_model.SetUserSetting(ctx, 2, "anorak.agents.allow_all", "true"))
	assert.Equal(t, api.AgentPermissions{
		"commands": "do", "everyday": "do", "pipelines": "ask", "drive": "do", "connections": "ask", "repo_settings": "ask", "access": "ask",
		"secrets": "ask", "delete": "ask", "site_admin": "never",
	}, call("GET", nil, http.StatusOK), "starting settings, commands from allow-all")
	call("PUT", map[string]string{"delete": "sometimes"}, http.StatusUnprocessableEntity)
	call("PUT", map[string]string{"deploy": "ask"}, http.StatusUnprocessableEntity)
	call("PUT", map[string]string{"site_admin": "do"}, http.StatusUnprocessableEntity)
	call("PUT", map[string]any{"delete": 1}, http.StatusUnprocessableEntity)
	perms := call("PUT", map[string]string{"delete": "never"}, http.StatusOK)
	assert.Equal(t, "never", perms["delete"])
	assert.Equal(t, "do", perms["commands"], "a group left out keeps its answer")
	allowAll, err := user_model.GetUserSetting(ctx, 2, "anorak.agents.allow_all")
	require.NoError(t, err)
	assert.Empty(t, allowAll, "saving retires the older setting")

	// the box: one row per group but Site administration, each answer checked as saved
	page := session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/agents"), http.StatusOK).Body.String()
	assert.Contains(t, page, `id="agent-perm-delete-never" type="radio" name="delete" value="never" checked`)
	assert.NotContains(t, page, `name="site_admin"`, "only for site admins")
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/agents/permissions", map[string]string{"commands": "never", "delete": "ask"}), http.StatusSeeOther)
	assert.NotEmpty(t, session.GetCookieFlashMessage().SuccessMsg)
	perms = call("GET", nil, http.StatusOK)
	assert.Equal(t, []string{"never", "ask", "do"}, []string{perms["commands"], perms["delete"], perms["everyday"]})
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/agents/permissions", map[string]string{"commands": "always"}), http.StatusSeeOther)
	assert.Contains(t, session.GetCookieFlashMessage().ErrorMsg, `"always" isn't an answer`)
}
