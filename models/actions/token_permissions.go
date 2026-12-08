// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"net/http"

	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
)

// Set by Anorak's runner fleet: a runner template trial's task reads its job's repository and nothing else
var (
	IsTrialTask         func(ctx context.Context, taskID int64) (bool, error)
	TrialRequestAllowed func(ctx context.Context, taskID int64, req *http.Request) bool
)

// IsTrialTaskID reports whether the task ran on a runner template trial's runner
func IsTrialTaskID(ctx context.Context, taskID int64) (bool, error) {
	if IsTrialTask == nil {
		return false, nil
	}
	return IsTrialTask(ctx, taskID)
}

// TrialAllowsRequest reports whether the task's credentials may authenticate req; only a trial's are limited
func TrialAllowsRequest(taskID int64, req *http.Request) bool {
	return TrialRequestAllowed == nil || TrialRequestAllowed(req.Context(), taskID, req)
}

// ComputeTaskTokenPermissions computes the effective permissions for a job token against the target repository.
// It uses the job's stored permissions (if any), then applies org/repo clamps and fork/cross-repo restrictions.
// Note: target repository access policy checks are enforced in GetActionsUserRepoPermission; this function only computes the job token's effective permission ceiling.
func ComputeTaskTokenPermissions(ctx context.Context, task *ActionTask, targetRepo *repo_model.Repository) (ret repo_model.ActionsTokenPermissions, err error) {
	if trial, err := IsTrialTaskID(ctx, task.ID); err != nil {
		return ret, err
	} else if trial {
		ret = repo_model.MakeActionsTokenPermissions(perm.AccessModeNone)
		if task.RepoID == targetRepo.ID {
			ret.UnitAccessModes[unit.TypeCode] = perm.AccessModeRead
		}
		return ret, nil
	}
	if err := task.LoadJob(ctx); err != nil {
		return ret, err
	}
	if err := task.Job.LoadRepo(ctx); err != nil {
		return ret, err
	}
	runRepo := task.Job.Repo

	if err := runRepo.LoadOwner(ctx); err != nil {
		return ret, err
	}

	repoActionsCfg := runRepo.MustGetUnit(ctx, unit.TypeActions).ActionsConfig()
	ownerActionsCfg, err := GetOwnerActionsConfig(ctx, runRepo.OwnerID)
	if err != nil {
		return ret, err
	}

	var jobDeclaredPerms repo_model.ActionsTokenPermissions
	if task.Job.TokenPermissions != nil {
		jobDeclaredPerms = *task.Job.TokenPermissions
	} else if repoActionsCfg.OverrideOwnerConfig {
		jobDeclaredPerms = repoActionsCfg.GetDefaultTokenPermissions()
	} else {
		jobDeclaredPerms = ownerActionsCfg.GetDefaultTokenPermissions()
	}

	var effectivePerms repo_model.ActionsTokenPermissions
	if repoActionsCfg.OverrideOwnerConfig {
		effectivePerms = repoActionsCfg.ClampPermissions(jobDeclaredPerms)
	} else {
		effectivePerms = ownerActionsCfg.ClampPermissions(jobDeclaredPerms)
	}

	// Cross-repository access and fork pull requests are strictly read-only for security.
	// This ensures a "task repo" cannot gain write access to other repositories via CrossRepoAccess settings.
	isSameRepo := task.Job.RepoID == targetRepo.ID
	restrictCrossRepoAccess := task.IsForkPullRequest || !isSameRepo
	if restrictCrossRepoAccess {
		effectivePerms = repo_model.ClampActionsTokenPermissions(effectivePerms, repo_model.MakeRestrictedPermissions())
	}

	return effectivePerms, nil
}
