// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentSubAgents: a host sends a sub-agent's call, a step under it and its result as an agent host does, and
// the server keeps its row; the same batch sent again is acknowledged with its first seqs. A result that is only a
// background launch reads as launched.
func TestAnorakAgentSubAgents(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentRunner), new(anorak_model.AgentRunnerToken), new(anorak_model.AgentConnection), new(anorak_model.AgentHostUser), new(anorak_model.AgentRepoSetting)))
		_, asRunner := registerAnorakHost(t, "user2/repo1", 2)
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user2)
		require.NoError(t, err)
		created, err := anorak_service.RunAgentCommand(ctx, user2, perm, repo, 0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, IdempotencyKey: "s", Title: "Look around", BaseBranch: "master", Engine: "claude", Text: "read the code", Mode: agent.PhaseBuild})
		require.NoError(t, err)
		lease := DecodeJSON(t, MakeRequest(t, asRunner(NewRequest(t, "POST", agent.RunnerAPIPrefix+"/poll")), http.StatusOK), &agent.Lease{})
		base := fmt.Sprintf("%s/leases/%s", agent.RunnerAPIPrefix, lease.Attempt)

		event := func(kind agent.Kind, data any) agent.RunnerEvent {
			b, _ := json.Marshal(data)
			return agent.RunnerEvent{ID: uuid.Must(uuid.NewV7()).String(), Kind: kind, Turn: lease.Turn, Data: b}
		}
		batch := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
			event(agent.KindToolCall, agent.ToolCall{CallID: "toolu_1", Tool: "Agent", Title: "Agent · Reader", Input: json.Value(`{"prompt":"read it"}`), SubAgent: &agent.SubAgentCall{Name: "Reader", Type: "Explore"}}),
			event(agent.KindToolCall, agent.ToolCall{CallID: "toolu_2", Tool: "Read", Title: "Read main.go", Parent: "toolu_1"}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "toolu_2", Status: agent.ToolOK, Output: "package main"}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "toolu_1", Status: agent.ToolOK, Output: "it is small", SubAgent: &agent.SubAgentResult{Model: "claude-haiku", Tokens: 900}}),
		}}
		first := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), http.StatusOK), &agent.EventAcks{})
		again := DecodeJSON(t, MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", batch)), http.StatusOK), &agent.EventAcks{})
		assert.Equal(t, first.Acks, again.Acks)

		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
		require.NoError(t, err)
		rows, err := anorak_model.AgentSubAgentsOfTask(ctx, task.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		row := rows[0]
		assert.Equal(t, first.Acks[0].Seq, row.Seq)
		assert.Equal(t, first.Acks[3].Seq, row.ResultSeq)
		assert.Equal(t, "Reader", row.Name)
		assert.Equal(t, "Explore", row.Type)
		assert.Equal(t, "claude", row.Engine)
		assert.Equal(t, anorak_model.SubAgentOK, row.Status)
		assert.EqualValues(t, 1, row.Steps)
		assert.Equal(t, "Read main.go", row.LastStep)
		assert.EqualValues(t, 900, row.Tokens)
		assert.Zero(t, task.SubAgentsRunning)

		bad := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{event(agent.KindToolCall, agent.ToolCall{CallID: "toolu_3", Tool: "Agent", SubAgent: &agent.SubAgentCall{Effort: "Not An Effort"}})}}
		MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", bad)), http.StatusUnprocessableEntity)

		launched := agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{ // a background launch the engine gives no way to follow
			event(agent.KindToolCall, agent.ToolCall{CallID: "toolu_4", Tool: "Agent", Title: "Agent · Watcher", Input: json.Value(`{"prompt":"watch"}`), SubAgent: &agent.SubAgentCall{Name: "Watcher", Background: true}}),
			event(agent.KindToolResult, agent.ToolResult{CallID: "toolu_4", Status: agent.ToolOK, Output: "Async agent launched successfully.", SubAgent: &agent.SubAgentResult{LaunchedOnly: true}}),
		}}
		MakeRequest(t, asRunner(NewRequestWithJSON(t, "POST", base+"/events", launched)), http.StatusOK)
		token := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
		used := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/agents", created.Index)).AddTokenAuth(token), http.StatusOK), &api.AgentTaskAgents{})
		require.Len(t, used.SubAgents.Previous, 2)
		assert.Equal(t, "Watcher", used.SubAgents.Previous[1].Name)
		assert.Equal(t, anorak_model.SubAgentLaunched, used.SubAgents.Previous[1].Status, "the mark outlived the server's re-encoding")
		assert.True(t, used.SubAgents.Previous[1].Background)
		watcher := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/sub-agents/%d", created.Index, used.SubAgents.Previous[1].Seq)).AddTokenAuth(token), http.StatusOK), &api.AgentSubAgentDetail{})
		assert.Nil(t, watcher.Answered, "its launch is no answer")
		assert.Len(t, watcher.Events, 2, "its call and its launch's result")
	})
}
