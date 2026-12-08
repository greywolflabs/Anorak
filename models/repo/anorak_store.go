// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// ownStoreIDs selects the IDs of repositories that are another repository's own pipeline store (models/anorak keeps
// created_for_repo_id only on those), named by table since models/anorak imports this package.
func ownStoreIDs() *builder.Builder {
	return builder.Select("repo_id").From("branci_pipeline_repo").Where(builder.Neq{"created_for_repo_id": 0})
}

// NotOwnStoreCond leaves own pipeline stores out of a list of repositories.
func NotOwnStoreCond() builder.Cond {
	return builder.NotIn("`repository`.id", ownStoreIDs())
}

// CanCreateRepoIn is doer.CanCreateRepoIn, with the owner's own pipeline stores left out of its repository count, so
// they never count against a limit.
func CanCreateRepoIn(ctx context.Context, doer, owner *user_model.User) bool {
	if doer.CanCreateRepoIn(owner) {
		return true
	}
	if doer.ID <= 0 || owner.ID <= 0 {
		return false
	}
	n, err := db.GetEngine(ctx).Table("repository").Where(builder.Eq{"owner_id": owner.ID}.And(builder.In("id", ownStoreIDs()))).Count()
	if err != nil {
		log.Error("count the own stores of %s: %v", owner.Name, err)
		return false
	}
	if n == 0 {
		return false
	}
	counted := *owner
	counted.NumRepos -= int(n)
	return doer.CanCreateRepoIn(&counted)
}
