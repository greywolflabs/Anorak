// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// stepsTool offers set_steps in a planning or build turn whose lease says the server takes steps: the agent marks a job
// of several steps or pull requests as an epic, sent with its plan revisions and its turn's end; a later call replaces
// an earlier one.
func stepsTool(lease *agent.Lease, set func([]agent.Step)) []Tool {
	if !lease.SetSteps || lease.Fix != nil || lease.Mode != agent.PhasePlan && lease.Mode != agent.PhaseBuild {
		return nil
	}
	return []Tool{{
		Name: "set_steps",
		Description: fmt.Sprintf("Marks this job as an epic: when your plan has more than one step or pull request, give its steps, in order (%d to %d, each a title of at most %d characters and what the step does). Anorak then makes an issue for the job with a checklist of one issue per step and a project board; this task does step 1, and each later step gets its own task. In a planning turn the person sees the steps under the plan and approves them with it; in a build turn the epic is made when your turn ends. A later call replaces the steps. A job of one step needs none.",
			agent.MinSteps, agent.MaxSteps, agent.MaxStepTitle),
		InputSchema: json.Value(fmt.Sprintf(`{"type":"object","properties":{"steps":{"type":"array","minItems":%d,"maxItems":%d,"items":{"type":"object","properties":{"title":{"type":"string","minLength":1,"maxLength":%d},"text":{"type":"string","maxLength":%d,"description":"Markdown: what the step does"}},"required":["title"],"additionalProperties":false}}},"required":["steps"],"additionalProperties":false}`,
			agent.MinSteps, agent.MaxSteps, agent.MaxStepTitle, agent.MaxStepText)),
		Call: func(_ context.Context, input json.Value) (string, error) {
			var in struct {
				Steps []agent.Step `json:"steps"`
			}
			if json.Unmarshal(input, &in) != nil {
				return "", errors.New("invalid: give steps, each with a title and its text")
			}
			steps := agent.CleanSteps(in.Steps)
			if err := agent.ValidSteps(steps); err != nil {
				return "", fmt.Errorf("invalid: %w; a job of one step is a single issue and needs no steps", err)
			}
			set(steps)
			if lease.Mode == agent.PhasePlan {
				return fmt.Sprintf("Kept %d steps: the person sees them under your plan, and approving the plan makes the epic.", len(steps)), nil
			}
			return fmt.Sprintf("Kept %d steps: the epic is made when your turn ends.", len(steps)), nil
		},
	}}
}
