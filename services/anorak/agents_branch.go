// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	repo_module "gitea.dev/modules/repository"
)

// taskBranchHead is the task branch's head, or empty when it does not exist.
func taskBranchHead(ctx context.Context, repo *repo_model.Repository, branch string) (string, error) {
	stdout, _, err := gitcmd.NewCommand("rev-parse", "--verify", "--quiet").AddDynamicArguments(git.BranchPrefix + branch + "^{commit}").WithRepo(repo).RunStdString(ctx)
	if err != nil {
		if gitcmd.IsErrorExitCode(err, 1) {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(stdout), nil
}

// ensureTaskBranch creates the task branch at branch_sha once a command assigned it, until the first build attempt.
// The push is create-only, so it never moves a branch someone else made meanwhile, and it goes through the hooks as
// the driver, so branch lists, webhooks and Actions see it. It holds the repo's agent lock and catches the task up
// first, so it never recreates a branch after a first build attempt that another process dispatched.
func ensureTaskBranch(ctx context.Context, repo *repo_model.Repository, index int64) error {
	return globallock.LockAndDo(ctx, anorak_model.AgentRepoLockKey(repo.ID), func(ctx context.Context) error {
		task, err := catchUpTaskOf(ctx, repo, index)
		if err != nil || task == nil {
			return err
		}
		return ensureTaskBranchLocked(ctx, repo, task)
	})
}

// ensureTaskBranchLocked is ensureTaskBranch for a caller that holds the repo's agent lock and caught the task up.
func ensureTaskBranchLocked(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if task.Branch == "" || task.BranchSHA == "" {
		return nil
	}
	head, err := taskBranchHead(ctx, repo, task.Branch)
	if err != nil || head != "" {
		return err
	}
	builds, err := anorak_model.CountAgentBuildAttempts(ctx, task.ID)
	if err != nil || builds > 0 {
		return err
	}
	_, doer, err := user_model.GetPossibleUserByID(ctx, task.DriverID)
	if err != nil {
		return err
	}
	err = git.PushManaged(ctx, repo, repo, git.PushOptions{
		Branch:         task.BranchSHA + ":" + git.BranchPrefix + task.Branch,
		ForceWithLease: git.BranchPrefix + task.Branch + ":", // only if the branch is still absent
		Env:            repo_module.PushingEnvironment(doer, repo),
	})
	if git.IsErrPushRejected(err) || git.IsErrPushOutOfDate(err) {
		if head, headErr := taskBranchHead(ctx, repo, task.Branch); headErr == nil && head != "" {
			return nil // created meanwhile; dispatch checks where it points
		}
	}
	return err
}

// stopPendingAgentTasks writes the task.stopped of every task in the repo whose stop a transaction decided.
func stopPendingAgentTasks(ctx context.Context, repo *repo_model.Repository) {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where("repo_id = ? AND pending_stop <> ''", repo.ID).Find(&tasks); err != nil {
		logAgentError("pending stops", repo, 0, err)
		return
	}
	for _, task := range tasks {
		logAgentError("pending stop", repo, task.Index, writePendingStop(ctx, repo, task.Index))
	}
}
