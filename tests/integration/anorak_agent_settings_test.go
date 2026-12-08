// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentSettingsPage switches agents on and off and chooses who uses them on the admin Agents page, which
// takes effect without a restart.
func TestAnorakAgentSettingsPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	admin, owner := loginUser(t, "user1"), loginUser(t, "user2")
	const page = "/-/admin/agents"
	save := func(values map[string]string) string {
		admin.MakeRequest(t, NewRequestWithValues(t, "POST", page+"/settings", values), http.StatusSeeOther)
		return admin.GetCookieFlashMessage().ErrorMsg
	}
	policy := func() string {
		instance, err := anorak_model.GetAgentInstance(ctx)
		require.NoError(t, err)
		return instance.Policy
	}

	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), `id="agents-enabled" name="enabled" type="checkbox">`)
	loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", page+"/settings", map[string]string{"enabled": "on"}), http.StatusForbidden)
	assert.False(t, anorak_service.AgentsOn(ctx))

	assert.Empty(t, save(map[string]string{"enabled": "on", "policy": "writers"}))
	assert.True(t, anorak_service.AgentsOn(ctx), "on at once")
	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body.String(), `name="enable_agents"`)

	assert.NotEmpty(t, save(map[string]string{"enabled": "on", "policy": "owner"}), "the owner policy needs an owner")
	assert.Equal(t, anorak_model.AgentPolicyWriters, policy())
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyWriters))
	assert.Empty(t, save(map[string]string{"enabled": "on", "policy": "owner"}))
	assert.Equal(t, anorak_model.AgentPolicyOwner, policy())
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "Only the instance's owner, user2")
	assert.NotEmpty(t, save(map[string]string{"enabled": "on", "policy": "everyone"}))

	t.Run("SetInAppIni", func(t *testing.T) {
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		body := admin.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
		assert.Contains(t, body, `name="enabled" type="checkbox" disabled>`)
		assert.Contains(t, body, "Set by ENABLED")
		assert.Empty(t, save(map[string]string{"policy": "owner"}))
		instance, err := anorak_model.GetAgentInstance(ctx)
		require.NoError(t, err)
		assert.True(t, instance.Enabled, "the saved switch stays as it was")
		assert.False(t, anorak_service.AgentsOn(ctx), "app.ini decides")
	})

	assert.Empty(t, save(map[string]string{"policy": "owner"}))
	assert.False(t, anorak_service.AgentsOn(ctx), "off at once")
	assert.NotContains(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body.String(), `name="enable_agents"`)
}
