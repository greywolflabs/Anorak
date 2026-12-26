// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPreviewSettings: Preview is on by default, also where the settings row was saved before, the page says
// whether previews are pictures only or also real pages, its switches save, and app.ini's PREVIEWS decides over the
// instance's.
func TestAnorakPreviewSettings(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	admin := loginUser(t, "user1")
	owner := loginUser(t, "user2")
	instance := func() *anorak_model.AgentInstance {
		i, err := anorak_model.GetAgentInstance(t.Context())
		require.NoError(t, err)
		return i
	}
	repoOff := func() bool {
		s, err := anorak_model.GetAgentRepoSetting(t.Context(), 1)
		require.NoError(t, err)
		return s.PreviewsOff
	}
	save := func(previews bool) *RequestWrapper {
		form := map[string]string{"policy": "writers", "enabled": "on"}
		if previews {
			form["previews"] = "on"
		}
		return NewRequestWithValues(t, http.MethodPost, "/-/admin/agents/settings", form)
	}

	assert.True(t, instance().PreviewsOn(), "on without a settings row")
	require.NoError(t, anorak_model.SetAgentsEnabled(t.Context(), true))
	assert.True(t, instance().PreviewsOn(), "on with a row saved before")
	body := admin.MakeRequest(t, NewRequest(t, http.MethodGet, "/-/admin/agents"), http.StatusOK).Body.String()
	assert.Contains(t, body, `id="agents-previews" name="previews" type="checkbox" checked`)
	assert.Contains(t, body, "Previews are live pictures of the app")
	func() {
		defer test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.example.net")()
		body := admin.MakeRequest(t, NewRequest(t, http.MethodGet, "/-/admin/agents"), http.StatusOK).Body.String()
		assert.Contains(t, body, "drivers can switch to the real page: each app gets a name of its own under preview.example.net")
	}()
	admin.MakeRequest(t, save(false), http.StatusSeeOther)
	assert.False(t, instance().PreviewsOn())
	admin.MakeRequest(t, save(true), http.StatusSeeOther)
	assert.True(t, instance().PreviewsOn())
	admin.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, "/-/admin/agents/settings", map[string]string{"policy": "bogus", "enabled": "on"}), http.StatusSeeOther)
	assert.True(t, instance().PreviewsOn(), "a refused save changes nothing")

	assert.Contains(t, owner.MakeRequest(t, NewRequest(t, http.MethodGet, "/user2/repo1/settings/agents"), http.StatusOK).Body.String(), `id="repo-previews" checked`)
	owner.MakeRequest(t, NewRequest(t, http.MethodPost, "/user2/repo1/settings/agents/previews"), http.StatusOK)
	assert.True(t, repoOff())
	owner.MakeRequest(t, NewRequestWithValues(t, http.MethodPost, "/user2/repo1/settings/agents/previews", map[string]string{"previews": "on"}), http.StatusOK)
	assert.False(t, repoOff())

	defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(false))()
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, http.MethodGet, "/-/admin/agents"), http.StatusOK).Body.String(), "Set by PREVIEWS")
	assert.False(t, instance().PreviewsOn(), "app.ini decides")
	admin.MakeRequest(t, save(true), http.StatusSeeOther)
	require.NoError(t, anorak_model.SetAgentPreviews(t.Context(), false))
	defer test.MockVariableValue(&anorak_model.PreviewsINI, optional.Some(true))()
	assert.True(t, instance().PreviewsOn(), "app.ini decides over a saved off")
}
