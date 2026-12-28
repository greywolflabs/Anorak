// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
)

// The steps of a job to be an epic (docs/anorak/agents.md, "Epics"): the agent's set_steps, riding on the plan.

// stepsTurn reports whether a turn may carry steps: a planning or build turn, not a fix.
func stepsTurn(turn *anorak_model.AgentTurn) bool {
	return (turn.Mode == agent.PhasePlan || turn.Mode == agent.PhaseBuild) && turn.Fix == nil
}

// stepsAllowed reports whether steps an event carries are kept: none, or valid ones from a turn that may carry them.
func stepsAllowed(turn *anorak_model.AgentTurn, steps []agent.Step) bool {
	return len(steps) == 0 || stepsTurn(turn) && agent.ValidSteps(steps) == nil
}

// leaseSetSteps says whether a turn's lease offers set_steps: a planning or build turn, not a fix, of a task that is no
// node task or step task and has no epic, in a repo whose setting makes issues for tasks, whose driver could post an
// issue there.
func leaseSetSteps(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask, turn *anorak_model.AgentTurn) (bool, error) {
	if !stepsTurn(turn) || task.NodeRunID != 0 || task.PublishAttempt != "" {
		return false, nil
	}
	if _, has, err := anorak_model.GetTaskEpic(ctx, task.ID); err != nil || has {
		return false, err
	}
	if step, err := anorak_model.IsStepTask(ctx, task.ID); err != nil || step {
		return false, err
	}
	setting, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || setting.AutoIssuesOff {
		return false, err
	}
	driver, err := user_model.GetUserByID(ctx, turn.Identity.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	if !driver.IsActive || driver.ProhibitLogin {
		return false, nil
	}
	bar, err := cantPostIssue(ctx, driver, repo)
	return bar.code == "", err
}

// PlanSteps are an Edit plan request's steps as the command takes them: nil when left out.
func PlanSteps(in *[]api.AgentPlanStep) *[]agent.Step {
	if in == nil {
		return nil
	}
	steps := make([]agent.Step, len(*in))
	for i, s := range *in {
		steps[i] = agent.Step{Title: s.Title, Text: s.Text}
	}
	return &steps
}
