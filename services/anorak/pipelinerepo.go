// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/audit"
)

// SetPipelineRepo makes repo a CI repo or stops it being one, which also removes the links to it. Only a change is recorded.
func SetPipelineRepo(ctx context.Context, repo *repo_model.Repository, on bool) error {
	return setPipelineRepo(ctx, repo, on, 0)
}

func setPipelineRepo(ctx context.Context, repo *repo_model.Repository, on bool, createdFor int64) error {
	is, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil || is == on {
		return err
	}
	if on {
		err = anorak_model.MarkPipelineRepoFor(ctx, repo, createdFor)
	} else {
		err = anorak_model.UnmarkPipelineRepo(ctx, repo.ID)
	}
	if err != nil {
		return err
	}
	action := audit_model.RepositoryAnorakPipelineRepoDisable
	if on {
		action = audit_model.RepositoryAnorakPipelineRepoEnable
	}
	audit.Record(ctx, action, repo)
	if !on {
		if err := dropRunsHereRows(ctx, repo); err != nil {
			log.Error("drop the runs-here start rules of %s: %v", repo.FullName(), err) // they can't run outside a pipeline repo
		}
	}
	if !unit_model.TypeActions.UnitGlobalDisabled() && repo.UnitEnabled(ctx, unit_model.TypeActions) {
		if err := actions_service.ReconcileSchedules(ctx, repo); err != nil {
			log.Error("ReconcileSchedules(%s): %v", repo.FullName(), err) // the startTask check covers a failed mark
		}
	}
	return nil
}

// dropRunsHereRows removes the start rules of repo's own runs-here files once it stops being a pipeline repo; making it
// one again brings them back with the next sync.
func dropRunsHereRows(ctx context.Context, repo *repo_model.Repository) error {
	rows, err := anorak_model.ListFileTriggers(ctx, repo.ID, repo.ID)
	if err != nil {
		return err
	}
	by := TriggerChangeBy{Doer: user_model.NewActionsUser(), fromFile: true, nobody: true}
	for _, t := range rows {
		if err := deleteTrigger(ctx, repo, by, t.ID, optional.None[int64]()); err != nil && !errors.Is(err, util.ErrNotExist) {
			return err
		}
	}
	return nil
}

// ListVisiblePipelineRepos returns the pipeline repos that repo may use: in v0, those with the same owner.
func ListVisiblePipelineRepos(ctx context.Context, repo *repo_model.Repository) ([]*repo_model.Repository, error) {
	return anorak_model.ListPipelineReposByOwner(ctx, repo.OwnerID)
}
