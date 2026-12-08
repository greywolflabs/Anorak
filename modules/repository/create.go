// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"errors"
	"fmt"

	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
)

// UpdateRepoSize updates the repository size, calculating it using getDirectorySize
func UpdateRepoSize(ctx context.Context, repo *repo_model.Repository) error {
	size, err := git.CalcRepositorySize(repo)
	if err != nil {
		return fmt.Errorf("updateSize: %w", err)
	}
	// the hidden agents store counts too, only the repo's own; a size it can't tell isn't saved
	switch has, err := journal.CheckStore(ctx, repo, repo.AgentsStorageRepo(), repo.ID); {
	case errors.Is(err, journal.ErrStoreCollision):
	case err != nil:
		return fmt.Errorf("updateSize: agents store: %w", err)
	case has:
		storeSize, err := git.CalcRepositorySize(repo.AgentsStorageRepo())
		if err != nil {
			return fmt.Errorf("updateSize: agents store: %w", err)
		}
		size += storeSize
	}

	lfsSize, err := git_model.GetRepoLFSSize(ctx, repo.ID)
	if err != nil {
		return fmt.Errorf("updateSize: GetLFSMetaObjects: %w", err)
	}

	return repo_model.UpdateRepoSize(ctx, repo.ID, size, lfsSize)
}
