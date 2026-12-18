// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/cron"
)

// A member use is a use in a user's own repository of an org's pipeline repository. Every run checks it may still use
// it; once it may not, Anorak turns the use off and says why, leaving the use, its link and its history.

// UseOffError refuses turning on a member use whose repository may no longer use its pipeline repository.
type UseOffError struct {
	Reason anorak_model.UseOffReason
}

func (e *UseOffError) Error() string {
	switch e.Reason {
	case anorak_model.UseOffNoTeamRead:
		return "the repository's owner can no longer read its pipeline repository through a team"
	case anorak_model.UseOffNotShared:
		return "its pipeline repository no longer shares its pipelines with members' own repositories"
	default:
		return "this repository can no longer use its pipeline repository"
	}
}

func (e *UseOffError) Unwrap() error {
	return util.ErrPermissionDenied
}

// checkMemberUseAllowed refuses t, a use of repo, when repo used its pipeline repo as a member's own repo and may no
// longer use it.
func checkMemberUseAllowed(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger) error {
	ci, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil // the run says the pipeline repo is gone, as for any use
	} else if err != nil {
		return err
	}
	ok, reason, err := CanUsePipelineRepo(ctx, repo, ci)
	if err != nil || ok || reason == "" {
		return err
	}
	return &UseOffError{Reason: reason}
}

var registerCheckMemberUsesTask = func() error {
	return cron.RegisterTask("anorak_check_member_pipeline_uses", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 5m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return errors.Join(CheckMemberUses(ctx, 0), ReconcileStartRules(ctx)) // after, so a pair whose access came back syncs
		})
}

// CheckMemberUses turns off the member uses, of ciRepoID only when it isn't 0, whose repository may no longer use the
// pipeline repository: the setting was turned off or the owner lost team read, which Gitea changes in many places. A
// use already off gets the reason too, and loses it once its repository may use the pipeline repository again.
func CheckMemberUses(ctx context.Context, ciRepoID int64) error {
	uses, err := anorak_model.ListMemberUses(ctx, ciRepoID)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, 2*len(uses))
	for _, t := range uses {
		ids = append(ids, t.RepoID, t.CIRepoID)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range uses {
		code, ci := repos[t.RepoID], repos[t.CIRepoID]
		if code == nil || ci == nil {
			continue
		}
		if _, err := turnOffLostMemberUse(ctx, code, ci, t); err != nil {
			errs = append(errs, fmt.Errorf("use %d of %s: %w", t.ID, code.FullName(), err))
		}
	}
	return errors.Join(errs...)
}

// turnOffLostMemberUse turns t off when code may no longer use ci as a member's own repo.
func turnOffLostMemberUse(ctx context.Context, code, ci *repo_model.Repository, t *anorak_model.Trigger) (anorak_model.UseOffReason, error) {
	ok, reason, err := CanUsePipelineRepo(ctx, code, ci)
	if err != nil {
		return "", err
	}
	if !t.Enabled {
		if ok && t.OffReason != "" && t.IsFileOwned() { // its file may have changed meanwhile, which the sync skipped
			if err := anorak_model.ForgetLinkSync(ctx, code.ID, ci.ID); err != nil {
				return reason, err
			}
		}
		if ok && t.OffReason != "" || !ok && t.OffReason != reason {
			return reason, anorak_model.SetUseOffReason(ctx, t, util.Iif(ok, "", reason))
		}
		return reason, nil
	}
	if ok || reason == "" {
		return "", nil
	}
	by := TriggerChangeBy{Doer: user_model.NewActionsUser(), nobody: true, offReason: reason}
	if _, err := setTriggerEnabled(ctx, code, by, t.ID, false, nil); err != nil && !errors.Is(err, util.ErrNotExist) {
		return reason, err
	}
	log.Info("turned off use %d of %s: %s may no longer use %s (%s)", t.ID, code.FullName(), code.OwnerName, ci.FullName(), reason)
	return reason, nil
}

// turnOffLostMemberUseOf is turnOffLostMemberUse for a run of t that found its pipeline repo not usable, which a
// member use doesn't start: it says why it's off instead. Other uses fail as before.
func turnOffLostMemberUseOf(ctx context.Context, code *repo_model.Repository, t *anorak_model.Trigger) anorak_model.UseOffReason {
	ci, err := repo_model.GetRepositoryByID(ctx, t.CIRepoID)
	if err != nil {
		return ""
	}
	reason, err := turnOffLostMemberUse(ctx, code, ci, t)
	if err != nil {
		log.Error("turn off use %d of %s: %v", t.ID, code.FullName(), err)
	}
	return reason
}
