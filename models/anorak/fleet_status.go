// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
)

// RunningTasksOfRunners is the running task of each of the runners, by runner ID
func RunningTasksOfRunners(ctx context.Context, runnerIDs []int64) (map[int64]*actions_model.ActionTask, error) {
	out := map[int64]*actions_model.ActionTask{}
	if len(runnerIDs) == 0 {
		return out, nil
	}
	var tasks []*actions_model.ActionTask
	if err := db.GetEngine(ctx).In("runner_id", runnerIDs).And("status = ?", actions_model.StatusRunning).Asc("id").Find(&tasks); err != nil {
		return nil, err
	}
	for _, t := range tasks {
		out[t.RunnerID] = t
	}
	return out, nil
}

// FleetApplyCommits is the repo and commit of each of the applies, by ID
func FleetApplyCommits(ctx context.Context, ids []int64) (map[int64]*FleetApply, error) {
	out := map[int64]*FleetApply{}
	if len(ids) == 0 {
		return out, nil
	}
	var applies []*FleetApply
	if err := db.GetEngine(ctx).In("id", ids).Cols("id", "repo_id", "commit_sha").Find(&applies); err != nil {
		return nil, err
	}
	for _, a := range applies {
		out[a.ID] = a
	}
	return out, nil
}
