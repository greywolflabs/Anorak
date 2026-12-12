// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
)

// SetArchiveRepoState archives or unarchives a repo. Archiving also marks the repo's active Anorak agent tasks to stop,
// in the same transaction, so their runners are fenced at once.
// It holds the repo's agent lock and catches the tasks up first, so a turn already written cannot escape the fence.
func SetArchiveRepoState(ctx context.Context, repo *repo_model.Repository, isArchived bool) error {
	if isArchived {
		if err := anorak_model.CheckFleetRepoChange(ctx, repo.ID, "archived"); err != nil {
			return err
		}
	}
	release, err := anorak_model.LockAgentRepoForFence(ctx, repo.ID)
	if err != nil {
		return err
	}
	defer release()
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := repo_model.SetArchiveRepoState(ctx, repo, isArchived); err != nil {
			return err
		}
		if isArchived {
			return anorak_model.MarkAgentPendingStops(ctx, repo.ID, "archived")
		}
		return nil
	})
}
