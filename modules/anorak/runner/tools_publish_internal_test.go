// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnswerPushTool: answer_push is offered only in a Work turn whose lease says so, keeps the last answer, and rides
// on the turn's end.
func TestAnswerPushTool(t *testing.T) {
	assert.Empty(t, answerPushTool(&agent.Lease{Mode: agent.PhaseBuild}, nil), "the lease doesn't offer it")
	assert.Empty(t, answerPushTool(&agent.Lease{Mode: agent.PhasePlan, PublishAnswer: true}, nil))
	assert.Empty(t, answerPushTool(&agent.Lease{Mode: agent.PhaseBuild, PublishAnswer: true, Fix: &agent.ReviewFix{}}, nil))

	var got *agent.PublishAnswer
	tools := answerPushTool(&agent.Lease{Mode: agent.PhaseBuild, PublishAnswer: true}, func(p agent.PublishAnswer) { got = &p })
	require.Len(t, tools, 1)
	call := func(input string) error {
		_, err := tools[0].Call(t.Context(), json.Value(input))
		return err
	}
	for _, bad := range []string{`{}`, `{"ok":true}`, `{"ok":true,"reason":" "}`, `{"ok":"yes","reason":"r"}`, `{"ok":true,"reason":"` + strings.Repeat("x", agent.MaxPublishReason+1) + `"}`} {
		require.Error(t, call(bad), bad)
	}
	assert.Nil(t, got)
	require.NoError(t, call(`{"ok":false,"reason":"not yet"}`))
	require.NoError(t, call(`{"ok":true,"reason":" Release notes added. "}`))
	a := &attempt{publish: got}
	end, ok := a.withCalls(agent.TurnCompleted{}).(agent.TurnCompleted)
	require.True(t, ok)
	assert.Equal(t, &agent.PublishAnswer{OK: true, Reason: "Release notes added."}, end.Publish)
}
