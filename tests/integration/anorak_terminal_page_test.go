// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakTerminalPage serves the terminal page to whoever may use the repo's agents, for their project folder or a
// task's folder, and the AI sub-menu links it only for them.
func TestAnorakTerminalPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.Insert(t.Context(), &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 1, Index: 7, Title: "Fix the build", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree,
	}))
	const page, tasks, home, tab = "/user2/repo1/agents/shell", "/user2/repo1/agents/all", "/user2/repo1", `href="/user2/repo1/agents/shell"`
	writer, reader := loginUser(t, "user2"), loginUser(t, "user4")

	body := writer.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	assert.Contains(t, body, `data-socket-url="/user2/repo1/agents/terminal"`)
	assert.Contains(t, body, "Your project folder")
	assert.Contains(t, writer.MakeRequest(t, NewRequest(t, "GET", page+"?task=7"), http.StatusOK).Body.String(), "Task #7's worktree: Fix the build")
	for _, task := range []string{"8", "0", "x"} {
		writer.MakeRequest(t, NewRequest(t, "GET", page+"?task="+task), http.StatusNotFound)
	}
	assert.Contains(t, writer.MakeRequest(t, NewRequest(t, "GET", tasks), http.StatusOK).Body.String(), tab)

	reader.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
	assert.NotContains(t, reader.MakeRequest(t, NewRequest(t, "GET", tasks), http.StatusOK).Body.String(), tab)
	MakeRequest(t, NewRequest(t, "GET", page), http.StatusSeeOther)

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	writer.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
	assert.NotContains(t, writer.MakeRequest(t, NewRequest(t, "GET", home), http.StatusOK).Body.String(), tab)
}
