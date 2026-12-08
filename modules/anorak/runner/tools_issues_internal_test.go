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

// TestCreateIssueTool: offered in a build turn whose lease says so, never in a fix; the engine's call ID goes with the
// call; the server's refusal reaches the model.
func TestCreateIssueTool(t *testing.T) {
	var sent *agent.IssueCreate
	var refusal error
	create := func(_ context.Context, in *agent.IssueCreate) (*agent.IssueCreatedAnswer, error) {
		sent = in
		return &agent.IssueCreatedAnswer{Number: 7, Repo: "o/r", URL: "https://x/o/r/issues/7", Linked: true, LabelsLeftOut: []string{"bug"}}, refusal
	}
	build := agent.Lease{CreateIssue: true, Mode: agent.PhaseBuild}
	fix := build
	fix.Fix = &agent.ReviewFix{}
	plan := build
	plan.Mode = agent.PhasePlan
	assert.Nil(t, createIssueTool(&agent.Lease{Mode: agent.PhaseBuild}, create), "a server that doesn't take it")
	assert.Nil(t, createIssueTool(&fix, create))
	assert.Nil(t, createIssueTool(&plan, create))
	tools := createIssueTool(&build, create)
	require.Len(t, tools, 1)
	assert.False(t, tools[0].Asks, "it runs without asking")

	text, err := tools[0].Call(WithCallID(t.Context(), "toolu_1"), json.Value(`{"title":"Follow up","closes":false,"labels":["bug"]}`))
	require.NoError(t, err)
	assert.Equal(t, "toolu_1", sent.CallID)
	assert.False(t, *sent.Closes)
	assert.Contains(t, text, "Created #7 in o/r")
	assert.Contains(t, text, "Labels left out")
	_, err = tools[0].Call(t.Context(), json.Value(`{"title":"x"}`))
	require.NoError(t, err)
	assert.NotEmpty(t, sent.CallID, "a call of its own without the engine's ID")

	refusal = &APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "too_many", Message: "a task creates at most 20 issues"}}
	_, err = tools[0].Call(t.Context(), json.Value(`{"title":"x"}`))
	assert.EqualError(t, err, "a task creates at most 20 issues")
}
