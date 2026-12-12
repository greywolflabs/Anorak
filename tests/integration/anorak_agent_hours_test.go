// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentHours opens both agent activity pages: the frame, then its numbers in the viewer's time zone, a
// repository's for its code readers while agents are on, the site's for site admins.
func TestAnorakAgentHours(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2 := loginUser(t, "user2")
	req := NewRequestWithJSON(t, "POST", "/user2/repo1/agents", api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	req.SetHeader("Idempotency-Key", "hours")
	user2.MakeRequest(t, req, http.StatusCreated)
	_, err := db.GetEngine(t.Context()).Exec("UPDATE anorak_agent_turn SET started_unix = started_unix - 3600 WHERE repo_id = 1") // an hour in, not a second
	require.NoError(t, err)

	page := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/activity/agents?range=30"), http.StatusOK).Body.String()
	assert.Contains(t, page, `data-url="/user2/repo1/activity/agents?range=30"`)
	assert.Contains(t, page, `href="/user2/repo1/activity/agents"`, "the Activity menu links it")
	numbers := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/activity/agents?range=30&tz=America/New_York&fragment=1"), http.StatusOK).Body.String()
	assert.Contains(t, numbers, "Add dark mode", "the queued planning turn counts up to now")
	assert.Contains(t, numbers, "1.0 h")
	assert.Contains(t, numbers, `class="active" href="?range=30"`)
	assert.Contains(t, numbers, "agent-hours-plan")
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/activity/agents?fragment=1"), http.StatusOK) // anyone reading the public code

	user2.MakeRequest(t, NewRequest(t, "GET", "/-/admin/monitor/agent-activity"), http.StatusForbidden)
	admin := loginUser(t, "user1")
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/monitor/agent-activity"), http.StatusOK).Body.String(), `id="agent-hours"`)
	assert.Contains(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/monitor/agent-activity?fragment=1&tz=Nowhere/Else"), http.StatusOK).Body.String(), "user2/repo1", "an unknown zone falls back to UTC")

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/activity/agents"), http.StatusNotFound)
}
