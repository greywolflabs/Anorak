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
// task's folder with a link back to the task and what the page reads of it, and the AI sub-menu links it only for them.
func TestAnorakTerminalPage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	require.NoError(t, db.Insert(t.Context(), &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 1, Index: 7, Title: "Fix the build", Phase: agent.PhaseBuild, Status: agent.StatusIdle, WorkspaceMode: agent.WorkspaceWorktree, CreatorID: 2, DriverID: 2,
	}, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 1, Index: 9, Title: "A node's task", Phase: agent.PhaseNode, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, NodeRunID: 1,
	}))
	const page, facts, tasks, home, tab = "/user2/repo1/agents/shell", "/user2/repo1/agents/shell/task", "/user2/repo1/agents/all", "/user2/repo1", `href="/user2/repo1/agents/shell"`
	writer, reader, admin := loginUser(t, "user2"), loginUser(t, "user4"), loginUser(t, "user1")

	body := writer.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String()
	assert.Contains(t, body, `data-socket-url="/user2/repo1/agents/terminal"`)
	assert.Contains(t, body, "Your project folder")
	assert.NotContains(t, body, "agent-terminal-back")
	assert.NotContains(t, body, "data-task-terminal")
	body = writer.MakeRequest(t, NewRequest(t, "GET", page+"?task=7"), http.StatusOK).Body.String()
	assert.Contains(t, body, `<a class="flex-text-inline" href="/user2/repo1/agents/7">`)
	assert.Contains(t, body, `<span class="gt-ellipsis tw-min-w-0">Fix the build</span>`)
	assert.Contains(t, body, "This task's folder")
	assert.NotContains(t, body, "#7's worktree")
	assert.Contains(t, body, "data-task-terminal=")
	var read struct {
		Status  string `json:"status"`
		Working bool   `json:"working"`
		Builds  int64  `json:"builds"`
		Drives  bool   `json:"drives"`
		Driver  string `json:"driver"`
	}
	DecodeJSON(t, writer.MakeRequest(t, NewRequest(t, "GET", facts+"?task=7"), http.StatusOK), &read)
	assert.Equal(t, "idle", read.Status)
	assert.False(t, read.Working)
	assert.Zero(t, read.Builds)
	assert.True(t, read.Drives)
	driver := read.Driver
	assert.NotEmpty(t, driver)
	DecodeJSON(t, admin.MakeRequest(t, NewRequest(t, "GET", facts+"?task=7"), http.StatusOK), &read) // an old link of someone who doesn't drive it
	assert.False(t, read.Drives)
	assert.Equal(t, driver, read.Driver)
	for _, task := range []string{"8", "9", "0", "x"} {
		writer.MakeRequest(t, NewRequest(t, "GET", page+"?task="+task), http.StatusNotFound)
		writer.MakeRequest(t, NewRequest(t, "GET", facts+"?task="+task), http.StatusNotFound)
	}
	writer.MakeRequest(t, NewRequest(t, "GET", facts), http.StatusNotFound)
	assert.Contains(t, writer.MakeRequest(t, NewRequest(t, "GET", tasks), http.StatusOK).Body.String(), tab)

	reader.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
	reader.MakeRequest(t, NewRequest(t, "GET", facts+"?task=7"), http.StatusNotFound)
	assert.NotContains(t, reader.MakeRequest(t, NewRequest(t, "GET", tasks), http.StatusOK).Body.String(), tab)
	MakeRequest(t, NewRequest(t, "GET", page), http.StatusSeeOther)

	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	writer.MakeRequest(t, NewRequest(t, "GET", page), http.StatusNotFound)
	assert.NotContains(t, writer.MakeRequest(t, NewRequest(t, "GET", home), http.StatusOK).Body.String(), tab)
}
