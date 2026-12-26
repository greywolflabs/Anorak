// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package context

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/journal"
)

// JournalHides reports whether someone with perm reaches the object with the full ID id, a commit, tree or blob of the
// repo read by ID, only through the journals of tasks hidden from them, so the read answers 404 as for an unknown ID
//.
func JournalHides(ctx context.Context, repo *repo_model.Repository, perm access_model.Permission, id string) (bool, error) {
	indexes, err := anorak_model.HiddenTaskIndexes(ctx, repo.ID, perm)
	if err != nil || len(indexes) == 0 {
		return false, err
	}
	return journal.HidesObject(ctx, repo, repo.AgentsStorageRepo(), indexes, id)
}

// RefuseHiddenJournal answers 404 when JournalHides the object from the doer, and reports whether it answered.
func (ctx *Context) RefuseHiddenJournal(id string) bool {
	hidden, err := JournalHides(ctx, ctx.Repo.Repository, ctx.Repo.Permission, id)
	if err != nil {
		ctx.ServerError("JournalHides", err)
	} else if hidden {
		ctx.NotFound(nil)
	}
	return err != nil || hidden
}

// RefuseHiddenJournal is Context.RefuseHiddenJournal for the API.
func (ctx *APIContext) RefuseHiddenJournal(id string) bool {
	hidden, err := JournalHides(ctx, ctx.Repo.Repository, ctx.Repo.Permission, id)
	if err != nil {
		ctx.APIErrorInternal(err)
	} else if hidden {
		ctx.APIErrorNotFound()
	}
	return err != nil || hidden
}
