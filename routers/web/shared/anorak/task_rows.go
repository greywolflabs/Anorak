// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/translation"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// TaskRow is a task as the Tasks page, the task page and the home show it.
type TaskRow struct {
	*anorak_model.AgentTask
	StatusLabel, StatusColor string
	Driver                   *user_model.User
	AgentDeleted             bool // its agent's copy outlived the agent
}

// DisplayStatus is the status pages show for the task: a node task whose agent answered is complete, as its run read
// the answer and nobody can take a turn on it.
func DisplayStatus(t *anorak_model.AgentTask) agent.Status {
	if t.NodeRunID != 0 && t.Status == agent.StatusIdle {
		return agent.StatusDone
	}
	return t.Status
}

// taskStatus is how a status shows: Planning for a queued or running task still in the plan phase, as the lifecycle
// in docs/anorak/agents.md names it.
func taskStatus(locale translation.Locale, t *anorak_model.AgentTask) (label, color string) {
	status := DisplayStatus(t)
	key := string(status)
	switch status {
	case agent.StatusQueued, agent.StatusRunning:
		color = "purple"
		if t.Phase == agent.PhasePlan {
			key = "planning"
		}
	case agent.StatusNeedsYou:
		color = "yellow"
	case agent.StatusPlanReady:
		color = "green"
	case agent.StatusIdle:
		color = "blue"
	case agent.StatusFailed:
		color = "red"
	case agent.StatusDone:
		color = "grey"
		if t.Archived {
			key = "archived"
		}
	default:
		color = "grey"
	}
	return locale.TrString("agents.status." + key), color
}

// TaskRows are the tasks with their status label and driver, a deleted one as the ghost user, and whether their agent is.
func TaskRows(ctx *context.Context, tasks []*anorak_model.AgentTask) ([]TaskRow, error) {
	ids := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.DriverID)
	}
	drivers, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	live, err := anorak_service.LiveAgents(ctx, tasks...)
	if err != nil {
		return nil, err
	}
	rows := make([]TaskRow, 0, len(tasks))
	for _, t := range tasks {
		label, color := taskStatus(ctx.Locale, t)
		driver := drivers[t.DriverID]
		if driver == nil {
			driver = user_model.NewGhostUser()
		}
		rows = append(rows, TaskRow{AgentTask: t, StatusLabel: label, StatusColor: color, Driver: driver, AgentDeleted: t.Agent.ID != 0 && !live.Contains(t.Agent.ID)})
	}
	return rows, nil
}
