// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"net/http"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPipelineActionTools: the tools come only with the lease's flag; tests stop at the cap, failed ones not counted;
// an older server's 404 reads as not available.
func TestPipelineActionTools(t *testing.T) {
	assert.Nil(t, pipelineActionTools(&agent.Lease{PipelineTools: true}, pipelineActionCalls{}), "an older server offers none")
	var fail error
	cards := &fakeCards{answer: func(agent.LeaseRequest) (any, error) { return agent.NodeTest{ID: 1, Status: "waiting"}, fail }}
	calls := pipelineActionCalls{
		cardCalls: cards.calls(),
		readTest: func(_ context.Context, id int64) (*agent.NodeTest, error) {
			return &agent.NodeTest{ID: id, Status: "failure", Jobs: []agent.PipelineRunJob{{Name: "build", Status: "failure", LogExcerpt: "exit 1"}}}, nil
		},
	}
	tools := pipelineActionTools(&agent.Lease{PipelineActions: true}, calls)
	names := make([]string, len(tools))
	for i, tool := range tools {
		names[i] = tool.Name
	}
	assert.Equal(t, []string{"test_pipeline_node", "read_pipeline_node_test", "test_mcp_server", "link_pipeline_repo"}, names)
	for _, name := range []string{"test_pipeline_node", "test_mcp_server", "link_pipeline_repo"} {
		assert.Equal(t, agent.GroupPipelines, agent.ToolGroups[name], name)
	}
	assert.Empty(t, agent.ToolGroups["read_pipeline_node_test"], "reading")
	byName := toolsByName(tools)

	test := byName["test_pipeline_node"]
	approved := approvedCtx(t.Context(), jsonText(cards.request("test_pipeline_node")))
	input := json.Value(`{"run_id":12,"node":"build"}`)
	fail = &APIError{Status: http.StatusNotFound, ProtocolError: agent.ProtocolError{Code: "http"}}
	_, err := test.Call(approved, input)
	assert.EqualError(t, err, "not available: this Anorak server can't do this")
	fail = nil
	for range agent.NodeTestsMax {
		_, err = test.Call(approved, input)
		require.NoError(t, err)
	}
	_, err = test.Call(approved, input)
	assert.ErrorContains(t, err, "at most 10 node tests", "the failed one didn't count")
	out, err := byName["read_pipeline_node_test"].Call(t.Context(), json.Value(`{"test_id":1}`))
	require.NoError(t, err)
	assert.Contains(t, out, "untrusted")
	assert.Contains(t, out, `"log_excerpt":"exit 1"`)
}
