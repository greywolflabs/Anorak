// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	stdCtx "context"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
)

// CompareHidesJournal reports whether a side of a comparison is a commit the doer reaches only through hidden task
// journals, as context.JournalHides tells for a read by ID. It runs before the comparison, which fetches the base commit
// into a fork's head repo.
func CompareHidesJournal(ctx stdCtx.Context, baseRepo *repo_model.Repository, permBase access_model.Permission, baseRef git.RefName,
	headRepo *repo_model.Repository, permHead access_model.Permission, headRef git.RefName,
) (bool, error) {
	for _, side := range []struct {
		repo *repo_model.Repository
		perm access_model.Permission
		ref  git.RefName
	}{{baseRepo, permBase, baseRef}, {headRepo, permHead, headRef}} {
		indexes, err := anorak_model.HiddenTaskIndexes(ctx, side.repo.ID, side.perm)
		if err != nil {
			return false, err
		}
		if len(indexes) == 0 {
			continue
		}
		id, err := git.GetFullCommitID(ctx, side.repo, side.ref.String())
		if err != nil {
			continue // the comparison reports it
		}
		if hidden, err := journal.HidesObject(ctx, side.repo, side.repo.AgentsStorageRepo(), indexes, id); hidden || err != nil {
			return hidden, err
		}
	}
	return false, nil
}
