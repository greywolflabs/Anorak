// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"strings"
	"testing"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
)

func TestNodeToolsMatchTheValidator(t *testing.T) {
	was := pipeline.PullReviewsOn
	pipeline.PullReviewsOn = func() bool { return true }
	defer func() { pipeline.PullReviewsOn = was }()
	assert.Equal(t, pipeline.NodeTools, NodeTools)
	assert.Subset(t, NodeTools, NodeToolsBeforeToolSet)
	assert.Equal(t, pipeline.MaxOutputs, MaxNodeOutputs)
	for _, name := range NodeTools[len(PipelineNodeTools):] {
		spec, ok := pipeline.LookupTool(name)
		assert.True(t, ok && spec.Implemented, "%s is a tool of the set", name)
	}
	for _, ty := range pipeline.OutputTypes {
		assert.True(t, NodeOutputType(ty).Valid(), ty)
	}
}

func TestNodeTurn(t *testing.T) {
	n := &NodeTurn{Tools: []string{"read_pipeline"}, Outputs: []NodeOutput{{"verdict", OutputText}, {"score", OutputNumber}, {"ok", OutputBoolean}, {"notes", OutputList}}, MaxTurns: 5, Commit: strings.Repeat("a", 40), PullRef: "refs/pull/3/head"}
	assert.NoError(t, n.Check())
	assert.NoError(t, (&NodeTurn{Outputs: n.Outputs, MaxTurns: 1, Commit: n.Commit, NoWorkspace: true}).Check(), "a prompt node's")
	for name, bad := range map[string]NodeTurn{
		"no turns":            {Outputs: n.Outputs},
		"no outputs":          {MaxTurns: 1},
		"repeated name":       {Outputs: []NodeOutput{{"a", OutputText}, {"a", OutputText}}, MaxTurns: 1},
		"bad name":            {Outputs: []NodeOutput{{"a.b", OutputText}}, MaxTurns: 1},
		"bad type":            {Outputs: []NodeOutput{{"a", "map"}}, MaxTurns: 1},
		"writing tool":        {Tools: []string{"update_pipeline"}, Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1},
		"no commit":           {Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1, Commit: "main"},
		"other ref":           {Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1, PullRef: "refs/heads/main"},
		"prompt tools":        {Tools: []string{"read_pipeline"}, Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1, NoWorkspace: true},
		"unlisted MCP":        {Tools: []string{"slack.post"}, MCPTools: []NodeMCPTool{{Name: "jira.create", InputSchema: json.Value(`{}`)}}, Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1},
		"MCP too big":         {Tools: []string{"slack.post"}, MCPTools: []NodeMCPTool{{Name: "slack.post", Description: strings.Repeat("x", MaxNodeMCPBytes), InputSchema: json.Value(`{}`)}}, Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1},
		"MCP too big as JSON": {Tools: []string{"slack.post"}, MCPTools: []NodeMCPTool{{Name: "slack.post", Description: strings.Repeat(`"`, MaxNodeMCPBytes/2+1024), InputSchema: json.Value(`{}`)}}, Outputs: []NodeOutput{{"a", OutputText}}, MaxTurns: 1},
	} {
		if bad.Commit == "" {
			bad.Commit = n.Commit
		}
		assert.Error(t, bad.Check(), name)
	}

	mcp := *n
	mcp.Tools = []string{"read_pipeline", "slack.post_message"}
	mcp.MCPTools = []NodeMCPTool{{Name: "slack.post_message", InputSchema: json.Value(`{"type":"object"}`), Write: true}}
	assert.NoError(t, mcp.Check(), "an MCP tool, as its server described it")
	engine := NodeMCPEngineName("slack.post_message")
	server, tool, ok := pipeline.ParseMCPEngineName(engine)
	assert.Equal(t, []any{"slack__post_message", "slack", "post_message", true}, []any{engine, server, tool, ok}, "the server splits it back")
	assert.LessOrEqual(t, len(pipeline.MCPEnginePrefix+NodeMCPEngineName("slack."+strings.Repeat("x", 44))), 64, "the longest name the validator takes fits Claude's limit")

	var schema map[string]any
	assert.NoError(t, json.Unmarshal(n.OutputSchema(), &schema))
	assert.Equal(t, []any{"verdict", "score", "ok", "notes"}, schema["required"])
	assert.Equal(t, false, schema["additionalProperties"])

	out := func(s string) map[string]json.Value {
		var m map[string]json.Value
		assert.NoError(t, json.Unmarshal([]byte(s), &m))
		return m
	}
	assert.NoError(t, n.CheckOutputs(out(`{"verdict":"pass","score":0.5,"ok":true,"notes":["a"]}`)))
	for _, bad := range []string{
		`{"verdict":"pass","score":0.5,"ok":true}`,
		`{"verdict":"pass","score":0.5,"ok":true,"notes":[],"extra":1}`,
		`{"verdict":1,"score":0.5,"ok":true,"notes":[]}`,
		`{"verdict":"pass","score":"0.5","ok":true,"notes":[]}`,
		`{"verdict":"pass","score":0.5,"ok":"true","notes":[]}`,
		`{"verdict":"pass","score":0.5,"ok":true,"notes":[1]}`,
		`{"verdict":"` + strings.Repeat("x", MaxNodeOutputBytes) + `","score":0.5,"ok":true,"notes":[]}`,
	} {
		assert.Error(t, n.CheckOutputs(out(bad)), bad[:min(len(bad), 80)])
	}
}
