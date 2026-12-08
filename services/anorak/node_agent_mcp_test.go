// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"strings"
	"testing"

	actions_model "gitea.dev/models/actions"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentNodeMCP(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	srv, counts := mcpTestServer(t)
	trustMCPTestServer(t, srv)
	_, err := secret_model.InsertEncryptedSecret(ctx, 0, repo.ID, "AGENT_MCP_TOKEN", mcpTestToken, "")
	require.NoError(t, err)
	files := map[string]string{
		"mcp/team.yaml": "url: " + srv.URL + "/mcp\nheaders:\n  Authorization: Bearer ${{ secrets.AGENT_MCP_TOKEN }}\n",
		"mcp/down.yaml": "url: https://127.0.0.1:1/mcp\n",
	}
	read := func(_ context.Context, _ *actions_model.ActionRun, p string) ([]byte, error) {
		if s, ok := files[p]; ok {
			return []byte(s), nil
		}
		return nil, fmt.Errorf("%s isn't at this commit", p)
	}
	run := &actions_model.ActionRun{RepoID: repo.ID, Repo: repo, WorkflowRepoID: repo.ID, WorkflowCommitSHA: "abc"}
	task := &actions_model.ActionTask{ID: 9201, Job: &actions_model.ActionRunJob{JobID: "a", Run: run}}
	turn := func(tools ...string) agent.NodeTurn {
		return agent.NodeTurn{Tools: tools, Outputs: []agent.NodeOutput{{Name: "v", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40)}
	}

	snapshot, failure, err := snapshotMCPTools(ctx, read, run, task, turn("read_diff", "team.lookup", "team.post", "team.leaky"), nil, nil)
	require.NoError(t, err)
	require.Empty(t, failure)
	require.Len(t, snapshot, 3)
	assert.Equal(t, []any{"team.lookup", false, "team.post", true}, []any{snapshot[0].Name, snapshot[0].Write, snapshot[1].Name, snapshot[1].Write})
	assert.Contains(t, string(snapshot[0].InputSchema), `"q"`)
	leaky, err := json.Marshal(snapshot[2])
	require.NoError(t, err)
	assert.NotContains(t, string(leaky), "et-token", "the secret is hidden in descriptions and schemas, keys too")
	assert.Equal(t, "Uses ***", snapshot[2].Description)
	assert.EqualValues(t, 1, counts.lists.Load(), "one list per server")

	spec := nodeMCPToolSpec(snapshot[1])
	assert.Equal(t, "team__post", spec.Name)
	assert.Contains(t, spec.Description, "Each call writes once")
	node := turn("team.lookup")
	node.MCPTools = snapshot
	assert.Equal(t, "team.lookup", nodeMCPTool(&node, "team__lookup").Name)
	assert.Nil(t, nodeMCPTool(&node, "team__post"), "a tool the node doesn't list")

	for _, c := range []struct{ tools, msg string }{
		{"team.lookup, team.nope", "team has no tool nope"},
		{"down.x", "down on https://127.0.0.1:1/mcp: Anorak couldn't reach the server"},
		{"gone.x", "Anorak couldn't read mcp/gone.yaml"},
	} {
		_, failure, err := snapshotMCPTools(ctx, read, run, task, turn(strings.Split(c.tools, ", ")...), nil, nil)
		require.NoError(t, err)
		assert.Contains(t, failure, c.msg)
	}

	lists := counts.lists.Load()
	call := func(name, args string) toolCallResult {
		r, err := callNodeMCPTool(ctx, read, &mcpCall{tool: &agent.NodeMCPTool{Name: name}, run: run, task: task}, json.Value(args))
		require.NoError(t, err)
		return r
	}
	r := call("team.lookup", `{"q":"otter","n":7}`)
	assert.Equal(t, "found otter", r.Outputs["text"])
	assert.JSONEq(t, `{"bad name":1,"count":7,"gone":null,"name":"otter"}`, r.Outputs["structured_content"])
	assert.Equal(t, "team.fail failed: channel not found", call("team.fail", `{}`).Refused, "the server's error is the tool's")
	echo := call("team.echo", `{}`)
	assert.Equal(t, "Bearer ***", echo.Outputs["text"])
	assert.JSONEq(t, `{"***":1,"nested":{"auth":"Bearer ***"}}`, echo.Outputs["structured_content"], "values and keys hidden")
	assert.Equal(t, lists, counts.lists.Load(), "calls go by the snapshot, never listing again")

	assert.ErrorContains(t, checkMCPSchema(snapshot[0].InputSchema, []byte(`{"n":"many"}`)), "want integer")
	a, err := mcpArgumentsHash(json.Value(`{"b": 1, "a": "x"}`))
	require.NoError(t, err)
	b, err := mcpArgumentsHash(json.Value(`{"a":"x","b":1}`))
	require.NoError(t, err)
	c, err := mcpArgumentsHash(json.Value(`{"a":"y","b":1}`))
	require.NoError(t, err)
	assert.Equal(t, a, b, "the same arguments in any order")
	assert.NotEqual(t, a, c)
}
