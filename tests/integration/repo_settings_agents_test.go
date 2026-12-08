// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoSettingsAgents(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	sess := loginUser(t, "user2")
	// shown is whether the form had the Agents checkbox, which it has only while agents are on
	save := func(agents, shown bool) {
		values := map[string]string{"action": "advanced", "enable_code": "on"}
		if agents {
			values["enable_agents"] = "on"
		}
		if shown {
			values["agents_shown"] = "true"
		}
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/settings", values), http.StatusOK)
	}

	t.Run("Disabled", func(t *testing.T) {
		assert.False(t, anorak_service.AgentsOn(t.Context()), "agents are off until switched on")
		resp := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK)
		assert.NotContains(t, resp.Body.String(), `name="enable_agents"`)
		save(true, true)
		unittest.AssertNotExistsBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents})

		require.NoError(t, db.Insert(t.Context(), &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents}))
		save(false, true)
		unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents}) // a save while off keeps it
	})

	t.Run("Enabled", func(t *testing.T) {
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
		resp := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK)
		assert.Contains(t, resp.Body.String(), `name="enable_agents" type="checkbox" checked`)
		assert.Contains(t, resp.Body.String(), `name="agents_shown"`)
		save(false, false)
		unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents}) // a form opened while off keeps it

		save(false, true)
		unittest.AssertNotExistsBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents})
		save(true, true)
		unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents})
	})
}
