// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"net/http"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAskPermissionTool: build turns only; the journal never keeps a secret value; the approved call sends the card's
// approval and asks again while the request runs, then answers its status and body.
func TestAskPermissionTool(t *testing.T) {
	var calls []agent.PermissionCall
	answers := []error{&APIError{Status: http.StatusConflict, ProtocolError: agent.ProtocolError{Code: "in_progress"}}, nil}
	c := permissionCalls{
		check: func(context.Context, agent.PermissionAskInput) (*agent.PermissionCheck, error) {
			return &agent.PermissionCheck{Card: agent.PermissionCard{Sentence: "Set secret T in a/b"}, Expect: "e", Pin: "p", Seal: "s"}, nil
		},
		call: func(_ context.Context, call agent.PermissionCall) (*agent.PermissionResult, error) {
			calls = append(calls, call)
			err := answers[0]
			answers = answers[1:]
			return &agent.PermissionResult{Status: http.StatusNoContent}, err
		},
	}
	assert.Empty(t, askPermissionTool(&agent.Lease{AskPermission: true, Mode: agent.PhasePlan}, c))
	assert.Empty(t, askPermissionTool(&agent.Lease{Mode: agent.PhaseBuild}, c), "an older server")
	tools := askPermissionTool(&agent.Lease{AskPermission: true, Mode: agent.PhaseBuild}, c)
	require.Len(t, tools, 1)
	tool := tools[0]
	assert.True(t, tool.Asks)

	input := json.Value(`{"method":"PUT","path":"/api/v1/repos/a/b/actions/secrets/T","body":{"data":"s3cret"},"reason":"deploy"}`)
	assert.NotContains(t, string(tool.JournalInput(input)), "s3cret")
	assert.NotContains(t, string(tool.JournalInput(json.Value(`{"method":"PUT","path":"/api/v1/x?token=s3cret","reason":"r"}`))), "s3cret")
	asked, from, err := tool.Card(t.Context(), input)
	require.NoError(t, err)
	assert.Equal(t, "Set secret T in a/b", asked.Summary)
	assert.Equal(t, []string{"e", "p", "s"}, []string{from, asked.PermissionPin, asked.Seal})

	_, err = tool.Call(t.Context(), input)
	assert.ErrorIs(t, err, errNotApproved)
	t.Cleanup(test.MockVariableValue(&askRetry, 0))
	ctx := context.WithValue(t.Context(), approvedFromKey{}, approvedCall{from: "e", request: "r1"})
	out, err := tool.Call(ctx, input)
	require.NoError(t, err)
	assert.JSONEq(t, `{"status": 204, "body": ""}`, out)
	require.Len(t, calls, 2, "asked again while it ran")
	assert.Equal(t, []string{"r1", "e"}, []string{calls[1].RequestID, calls[1].Expect})
	assert.Contains(t, string(calls[1].Body), "s3cret", "the server gets the request as it is")
}
