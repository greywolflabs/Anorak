// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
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
	if out.Head, err = taskBranchHead(ctx, repo, task.Branch); err != nil {
		return nil, err
	}
	return out, leaseRepoBranches(ctx, task, attempt, out)
}

// leaseRepoBranches adds where the attempt's added repos' branches stand, each with its last checkpoint, else the
// commit it was made at: those of current, ready rows only, as a checkpoint takes no other.
func leaseRepoBranches(ctx context.Context, task *anorak_model.AgentTask, attempt *anorak_model.AgentAttempt, out *agent.LeaseBranch) error {
	for _, r := range attempt.Repos {
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, r.RepoID)
		if err != nil {
			return err
		}
		if !has || row.Removed || row.State != anorak_model.TaskRepoReady || row.Branch != r.Branch || row.AddedSeq != r.AddedSeq { // an add since reaches the next turn
			continue
		}
		added, err := repo_model.GetRepositoryByID(ctx, r.RepoID)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return err
		}
		head, err := taskBranchHead(ctx, added, row.Branch)
		if err != nil {
			return err
		}
		if out.Repos == nil {
			out.Repos = map[int64]agent.LeaseBranch{}
		}
		out.Repos[r.RepoID] = agent.LeaseBranch{Head: head, Checkpoint: cmp.Or(row.CheckpointSHA, row.BranchSHA)}
	}
	return nil
}
