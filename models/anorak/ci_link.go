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

// reachCond is linkedCond to the CI side, counting the CI repos repoID's own uses run besides its links.
func reachCond(repoID int64) builder.Cond {
	link := linkedCond(repoID, true)
	used := builder.In("repository.id", builder.Select("ci_repo_id").From("branci_trigger").Where(builder.Eq{"repo_id": repoID, "file": ""}))
	return builder.Or(link, builder.And(used, builder.In("repository.id", builder.Select("repo_id").From("branci_pipeline_repo")),
		builder.Or(builder.Expr("repository.owner_id = (SELECT owner_id FROM repository WHERE id = ?)", repoID), memberPipelineCond(ownerOfExpr(repoID), "repository.id"))))
}

// ListReachableCIRepos is the CI repos a code repo links to or uses a pipeline of: what its tasks and pages reach.
func ListReachableCIRepos(ctx context.Context, repoID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(reachCond(repoID)).OrderBy("lower_name").Find(&repos)
}

// IsCIReachable reports whether a code repo links to or uses a pipeline of a CI repo.
func IsCIReachable(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	return db.GetEngine(ctx).Where(reachCond(repoID)).And("id = ?", ciRepoID).Exist(new(repo_model.Repository))
}

// ListCIReachingRepos is the code repos that link to a CI repo or use a pipeline of it, that may still use it.
func ListCIReachingRepos(ctx context.Context, ciRepoID int64) ([]*repo_model.Repository, error) {
	used := builder.In("repository.id", builder.Select("repo_id").From("branci_trigger").Where(builder.Eq{"ci_repo_id": ciRepoID, "file": ""}))
	cond := builder.Or(linkedCond(ciRepoID, false), builder.And(used,
		builder.Expr("EXISTS (SELECT 1 FROM branci_pipeline_repo WHERE repo_id = ?)", ciRepoID),
		builder.Or(builder.Expr("repository.owner_id = (SELECT owner_id FROM repository WHERE id = ?)", ciRepoID), memberPipelineCond("repository.owner_id", idExpr(ciRepoID)))))
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(cond).OrderBy("lower_name").Find(&repos)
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

// ListCILinkRepos is every code repo with a link to a CI repo, also one that may no longer use it, whose rows are off.
func ListCILinkRepos(ctx context.Context, ciRepoID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).In("id", builder.Select("repo_id").From("anorak_ci_link").Where(builder.Eq{"ci_repo_id": ciRepoID})).OrderBy("lower_name").Find(&repos)
}

// ListCILinkUsers is the code repos that link to a CI repo.
func ListCILinkUsers(ctx context.Context, ciRepoID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 4)
	return repos, db.GetEngine(ctx).Where(linkedCond(ciRepoID, false)).OrderBy("lower_name").Find(&repos)
}

func IsCILinked(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	return db.GetEngine(ctx).Where(linkedCond(repoID, true)).And("id = ?", ciRepoID).Exist(new(repo_model.Repository))
}

// HasCILink reports whether the link row is there, whatever the repos' state.
func HasCILink(ctx context.Context, repoID, ciRepoID int64) (bool, error) {
	return db.GetEngine(ctx).Exist(&CILink{RepoID: repoID, CIRepoID: ciRepoID})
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

// RemoveCILink reports whether there was a link to remove. The pair's sync state goes with it, so a link made again
// brings its rows in line from the start.
func RemoveCILink(ctx context.Context, repoID, ciRepoID int64) (removed bool, _ error) {
	return removed, db.WithTx(ctx, func(ctx context.Context) error {
		n, err := db.GetEngine(ctx).Delete(&CILink{RepoID: repoID, CIRepoID: ciRepoID})
		if err != nil {
			return err
		}
		removed = n > 0
		return deleteLinkSyncs(ctx, builder.Eq{"repo_id": repoID, "ci_repo_id": ciRepoID})
	})
}

// DeleteCILinksOf removes every link a repo is on either side of, with their sync state.
func DeleteCILinksOf(ctx context.Context, repoID int64) error {
	cond := builder.Or(builder.Eq{"repo_id": repoID}, builder.Eq{"ci_repo_id": repoID})
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where(cond).Delete(new(CILink)); err != nil {
			return err
		}
		return deleteLinkSyncs(ctx, cond)
	})
}

// DeleteCILinksTo removes the links to a CI repo, as when it stops being one, with their sync state.
func DeleteCILinksTo(ctx context.Context, ciRepoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("ci_repo_id = ?", ciRepoID).Delete(new(CILink)); err != nil {
			return err
		}
		return deleteLinkSyncs(ctx, builder.Eq{"ci_repo_id": ciRepoID})
	})
}

// ListUnlinkedStartRules are the pipeline-file rows left in code repos whose link to their pipeline repo is gone,
// which a cleanup after the link went missed: at most limit.
func ListUnlinkedStartRules(ctx context.Context, limit int) ([]*Trigger, error) {
	linked := builder.Expr("EXISTS (SELECT 1 FROM anorak_ci_link WHERE anorak_ci_link.repo_id = branci_trigger.repo_id AND anorak_ci_link.ci_repo_id = branci_trigger.ci_repo_id)")
	rows := make([]*Trigger, 0, 8)
	return rows, db.GetEngine(ctx).Where(builder.Neq{"file": ""}.And(builder.Expr("ci_repo_id <> repo_id"), builder.Not{linked})).Asc("id").Limit(limit).Find(&rows)
}
