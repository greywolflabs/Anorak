// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
)

// AgentsEligible reports whether a repo can run agents: the feature and its unit are on, and it is neither archived
// nor a mirror. Every operation except reading, stop and close needs it, and so does every dispatch.
func AgentsEligible(ctx context.Context, repo *repo_model.Repository) bool {
	return AgentsOn(ctx) && repoRunsAgents(ctx, repo)
}

func repoRunsAgents(ctx context.Context, repo *repo_model.Repository) bool {
	return !repo.IsArchived && !repo.IsMirror && repo.UnitEnabled(ctx, unit_model.TypeAgents)
}

// CanRunAgents is the one check for creating a task, planning, taking over and using a terminal: whoever can write to
// a repo can use its agents, and with the owner policy only the instance's owner. It needs an account that can sign
// in, and Code write on an eligible repo. Dispatch and every lease call check it for the driver, so disabling an
// account, or a policy that leaves it out, stops its agent's work. It denies when the settings can't be read.
func CanRunAgents(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository) bool {
	can, err := CanRunAgentsErr(ctx, doer, perm, repo)
	if err != nil {
		log.Error("Reading the agent settings: %v", err)
	}
	return can
}

// CanConnectAgentsErr reports whether the doer may sign in to the engines of the agent hosts that map them: agents are
// on and the instance's policy lets them use agents. It needs no repo: a host mapping them is the grant.
func CanConnectAgentsErr(ctx context.Context, doer *user_model.User) (bool, error) {
	if doer == nil || !doer.IsActive || doer.ProhibitLogin {
		return false, nil
	}
	instance, err := GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return instance.On() && instance.Allows(doer.ID), nil
}

// CanRunAgentsErr is CanRunAgents, with the error that made it deny.
func CanRunAgentsErr(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository) (bool, error) {
	if doer == nil || !doer.IsActive || doer.ProhibitLogin || !repoRunsAgents(ctx, repo) || !perm.CanWrite(unit_model.TypeCode) {
		return false, nil
	}
	instance, err := GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return instance.On() && instance.Allows(doer.ID), nil
}

// The user's choice of where the repos whose agents they may run open: Code keeps the code page first, anything else
// lands on the AI workspace.
const (
	SettingRepoLanding = "anorak.repo_landing"
	RepoLandingAI      = "ai"
	RepoLandingCode    = "code"
)

// RepoLandingIsCode reports whether the user chose to open repos on Code, read once per request.
func RepoLandingIsCode(ctx context.Context, userID int64) (bool, error) {
	v, err := cache.GetWithContextCache(ctx, "anorak_repo_landing", userID, func(ctx context.Context, userID int64) (string, error) {
		return user_model.GetUserSetting(ctx, userID, SettingRepoLanding)
	})
	return v == RepoLandingCode, err
}
