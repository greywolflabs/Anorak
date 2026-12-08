// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// CILink links a code repo to a CI repo whose pipelines it uses.
type CILink struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE(repo_ci) NOT NULL"`
	CIRepoID    int64              `xorm:"UNIQUE(repo_ci) INDEX NOT NULL"`
	CreatedBy   int64              `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*CILink) TableName() string {
	return "anorak_ci_link"
}

func init() {
	db.RegisterModel(new(CILink))
}

// linkedCond is the repos on the other side of repoID's links that still count: the CI repo is still marked and the
// code repo may use it, having its owner or as a member's own repo, so a row left stale by a transfer, an unmark or lost
// access is ignored. toCI picks the CI side.
func linkedCond(repoID int64, toCI bool) builder.Cond {
	self, other := "repo_id", "ci_repo_id"
	if !toCI {
		self, other = other, self
	}
	ciMarked := builder.In("repository.id", builder.Select("repo_id").From("branci_pipeline_repo"))
	member := memberPipelineCond(ownerOfExpr(repoID), "repository.id")
	if !toCI {
		ciMarked = builder.Expr("EXISTS (SELECT 1 FROM branci_pipeline_repo WHERE repo_id = ?)", repoID)
		member = memberPipelineCond("repository.owner_id", idExpr(repoID))
	}
	return builder.And(
		builder.In("repository.id", builder.Select(other).From("anorak_ci_link").Where(builder.Eq{self: repoID})),
		ciMarked,
		builder.Or(builder.Expr("repository.owner_id = (SELECT owner_id FROM repository WHERE id = ?)", repoID), member),
	)
}

// ListCILinks is the CI repos a code repo links to.
func ListCILinks(ctx context.Context, repoID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(linkedCond(repoID, true)).OrderBy("lower_name").Find(&repos)
}

// ListReadableCILinkUsers is the code repos that link to a CI repo that doer, nil for a visitor, can see.
func ListReadableCILinkUsers(ctx context.Context, doer *user_model.User, ciRepoID int64) ([]*repo_model.Repository, error) {
	users, err := ListCILinkUsers(ctx, ciRepoID)
	if err != nil {
		return nil, err
	}
	readable := users[:0]
	for _, u := range users {
		perm, err := access_model.GetDoerRepoPermission(ctx, u, doer)
		if err != nil {
			return nil, err
		}
		if perm.HasAnyUnitAccess() {
			readable = append(readable, u)
		}
	}
	return readable, nil
}

// ListPublicCILinkUsers names at most limit public code repos that link to a CI repo, none when its owner isn't public.
func ListPublicCILinkUsers(ctx context.Context, ciRepoID int64, limit int) ([]string, error) {
	ci, err := repo_model.GetRepositoryByID(ctx, ciRepoID)
	if err != nil {
		return nil, err
	}
	if err := ci.LoadOwner(ctx); err != nil {
		return nil, err
	}
	if !ci.Owner.Visibility.IsPublic() {
		return nil, nil
	}
	repos := make([]*repo_model.Repository, 0, limit)
	if err := db.GetEngine(ctx).Where(linkedCond(ciRepoID, false)).And("is_private = ?", false).OrderBy("lower_name").Limit(limit).Find(&repos); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(repos))
	for _, r := range repos {
		names = append(names, r.FullName())
	}
	return names, nil
}

// ListCILinkUsers is the code repos that link to a CI repo.
func ListCILinkUsers(ctx context.Context, ciRepoID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(linkedCond(ciRepoID, false)).OrderBy("lower_name").Find(&repos)
}

func IsCILinked(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	return db.GetEngine(ctx).Where(linkedCond(repoID, true)).And("id = ?", ciRepoID).Exist(new(repo_model.Repository))
}

// AddCILink reports whether it added the link, so a link added twice, also at once, is one row recorded once. It runs
// outside a transaction, which on PostgreSQL can't go on once the unique key refuses a concurrent add.
func AddCILink(ctx context.Context, repoID, ciRepoID, doerID int64) (added bool, err error) {
	if db.InTransaction(ctx) {
		return false, errors.New("AddCILink runs outside a transaction")
	}
	has, err := db.GetEngine(ctx).Exist(&CILink{RepoID: repoID, CIRepoID: ciRepoID})
	if err != nil || has {
		return false, err
	}
	if err := db.Insert(ctx, &CILink{RepoID: repoID, CIRepoID: ciRepoID, CreatedBy: doerID}); err != nil {
		if has, err2 := db.GetEngine(ctx).Exist(&CILink{RepoID: repoID, CIRepoID: ciRepoID}); err2 == nil && has {
			return false, nil // the unique key caught a concurrent add
		}
		return false, err
	}
	return true, nil
}

// RemoveCILink reports whether there was a link to remove.
func RemoveCILink(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	n, err := db.GetEngine(ctx).Delete(&CILink{RepoID: repoID, CIRepoID: ciRepoID})
	return n > 0, err
}

// DeleteCILinksOf removes every link a repo is on either side of.
func DeleteCILinksOf(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Or(builder.Eq{"repo_id": repoID}, builder.Eq{"ci_repo_id": repoID})).Delete(new(CILink))
	return err
}

// DeleteCILinksTo removes the links to a CI repo, as when it stops being one.
func DeleteCILinksTo(ctx context.Context, ciRepoID int64) error {
	_, err := db.GetEngine(ctx).Where("ci_repo_id = ?", ciRepoID).Delete(new(CILink))
	return err
}
