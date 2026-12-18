// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/models/repo/hiddenrepo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"

	"xorm.io/builder"
)

// NotHiddenRepoCond leaves unconverted pipeline stores and the fleet repo out of a list of repositories.
func NotHiddenRepoCond() builder.Cond {
	return hiddenrepo.NotIn("`repository`.id")
}

// IsHiddenRepo reports whether the repo is left out of every list and count: a store not converted yet or the fleet's
func IsHiddenRepo(ctx context.Context, repoID int64) (bool, error) {
	return db.GetEngine(ctx).Table("repository").Where(builder.Eq{"id": repoID}.And(hiddenrepo.In("id"))).Exist()
}

// CanCreateRepoIn is doer.CanCreateRepoIn, with the owner's hidden repositories left out of its repository count, so
// they never count against a limit.
func CanCreateRepoIn(ctx context.Context, doer, owner *user_model.User) bool {
	if doer.CanCreateRepoIn(owner) {
		return true
	}
	if doer.ID <= 0 || owner.ID <= 0 {
		return false
	}
	n, err := db.GetEngine(ctx).Table("repository").Where(builder.Eq{"owner_id": owner.ID}.And(hiddenrepo.In("id"))).Count()
	if err != nil {
		log.Error("count the hidden repositories of %s: %v", owner.Name, err)
		return false
	}
	if n == 0 {
		return false
	}
	counted := *owner
	counted.NumRepos -= int(n)
	return doer.CanCreateRepoIn(&counted)
}
