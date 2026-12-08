// Copyright 2026 The Anorak Authors. All rights reserved.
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

// TestStepsTool: set_steps is offered in planning and build turns whose lease says so, cleans and keeps 2 to 20 steps,
// and refuses one step as invalid.
func TestStepsTool(t *testing.T) {
	assert.Empty(t, stepsTool(&agent.Lease{Mode: agent.PhaseBuild}, nil), "the lease doesn't offer it")
	assert.Empty(t, stepsTool(&agent.Lease{Mode: agent.PhaseReview, SetSteps: true}, nil))
	assert.Empty(t, stepsTool(&agent.Lease{Mode: agent.PhaseBuild, SetSteps: true, Fix: &agent.ReviewFix{}}, nil))

	var got []agent.Step
	tools := stepsTool(&agent.Lease{Mode: agent.PhasePlan, SetSteps: true}, func(s []agent.Step) { got = s })
	require.Len(t, tools, 1)
	call := func(input string) error {
		_, err := tools[0].Call(t.Context(), json.Value(input))
		return err
	}
	require.NoError(t, call(`{"steps":[{"title":" Models\n and API ","text":" Add the tables. "},{"title":"Page"}]}`))
	assert.Equal(t, []agent.Step{{Title: "Models and API", Text: "Add the tables."}, {Title: "Page"}}, got)
	for _, bad := range []string{`{}`, `{"steps":[{"title":"One"}]}`, `{"steps":[{"title":" "},{"title":"b"}]}`, `{"steps":[{"title":"` + strings.Repeat("x", 121) + `"},{"title":"b"}]}`} {
		err := call(bad)
		require.Error(t, err, bad)
		assert.Contains(t, err.Error(), "invalid", bad)
	}
	assert.Len(t, got, 2, "a refused call keeps the steps before it")
}

// TestStepsRideOnEvents: the attempt's steps go on the plan revisions after the call and on the turn's end.
func TestStepsRideOnEvents(t *testing.T) {
	a := &attempt{}
	first, ok := a.withCalls(agent.PlanRevised{RevisionID: "r1"}).(agent.PlanRevised)
	require.True(t, ok)
	assert.Empty(t, first.Steps)
	a.steps = []agent.Step{{Title: "a"}, {Title: "b"}}
	second, ok := a.withCalls(agent.PlanRevised{RevisionID: "r2"}).(agent.PlanRevised)
	require.True(t, ok)
	end, ok := a.withCalls(agent.TurnCompleted{PlanRevision: "r2"}).(agent.TurnCompleted)
	require.True(t, ok)
	assert.Len(t, second.Steps, 2)
	assert.Equal(t, "r2", end.PlanRevision)
	assert.Len(t, end.Steps, 2)
}
