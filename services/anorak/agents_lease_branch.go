// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
)

// AgentLeaseBranch is where the attempt's task branch stands now, read from git rather than the branch table, which
// a push updates later, and the checkpoint the host compares it with, while the attempt holds its lease.
func AgentLeaseBranch(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*agent.LeaseBranch, error) {
	repo, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	task, err := catchUpTaskOf(ctx, repo, index)
	if err != nil {
		return nil, err
	}
	if err := checkLease(ctx, task, runner.ID, attemptID, gen); err != nil {
		return nil, err
	}
	if attempt.TurnID != task.TurnID {
		return nil, errFenced
	}
	out := &agent.LeaseBranch{Checkpoint: cmp.Or(task.LastCheckpoint, task.BranchSHA)}
	if task.Branch == "" {
		return out, nil
	}
	out.Head, err = taskBranchHead(ctx, repo, task.Branch)
	return out, err
}
