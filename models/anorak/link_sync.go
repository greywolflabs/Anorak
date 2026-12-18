// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// LinkSync is how far a pipeline repo's start rules were brought into one repo that gets rows for its files: a code
// repo linking it, or the pipeline repo itself for its runs-here rules.
type LinkSync struct {
	ID          int64              `xorm:"pk autoincr"`
	CIRepoID    int64              `xorm:"UNIQUE(pair) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(pair) INDEX NOT NULL"`
	Commit      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // the pipeline repo's production commit the rows last matched, kept to follow renames
	Version     int                `xorm:"NOT NULL DEFAULT 0"`              // the sync's rules the rows match; older ones are brought in line again
	Error       string             `xorm:"TEXT"`                            // why the last sync failed, "" when it didn't
	Forgets     int64              `xorm:"NOT NULL DEFAULT 0"`              // counts forgets, so a sync that began before one never records over it
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*LinkSync) TableName() string {
	return "anorak_link_sync"
}

func init() {
	db.RegisterModel(new(LinkSync))
}

// GetLinkSync is the pair's state, empty when it was never synced.
func GetLinkSync(ctx context.Context, ciRepoID, repoID int64) (*LinkSync, error) {
	s := &LinkSync{CIRepoID: ciRepoID, RepoID: repoID}
	_, err := db.GetEngine(ctx).Where("ci_repo_id = ? AND repo_id = ?", ciRepoID, repoID).Get(s)
	return s, err
}

// SetLinkSync saves the pair's state read with GetLinkSync, unless the pair was forgotten since: then it stays
// stale for the next sync. A pair never synced is made.
func SetLinkSync(ctx context.Context, s *LinkSync) error {
	pair := builder.Eq{"ci_repo_id": s.CIRepoID, "repo_id": s.RepoID}
	n, err := db.GetEngine(ctx).Where(pair.And(builder.Eq{"forgets": s.Forgets})).Cols("commit", "version", "error").Update(s)
	if err != nil || n > 0 {
		return err
	}
	if has, err := db.GetEngine(ctx).Table(new(LinkSync)).Where(pair).Exist(); err != nil || has {
		return err // unchanged, or forgotten meanwhile
	}
	s.ID = 0
	return db.Insert(ctx, s)
}

// ForgetLinkSync has the pairs' next sync read the files again, keeping their commit to follow renames. ciRepoIDs
// empty is every pair of repoID.
func ForgetLinkSync(ctx context.Context, repoID int64, ciRepoIDs ...int64) error {
	var cond builder.Cond = builder.Eq{"repo_id": repoID}
	if len(ciRepoIDs) > 0 {
		cond = cond.And(builder.In("ci_repo_id", ciRepoIDs))
	}
	return forget(ctx, cond)
}

func forget(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Where(cond).Cols("version").SetExpr("forgets", "forgets + 1").Update(&LinkSync{Version: 0})
	return err
}

// ForgetOtherLinkSyncs is ForgetLinkSync for every pair of repoID but its pair with keepCIRepoID: a name its rows
// held went, which another pipeline repo's file may have waited for.
func ForgetOtherLinkSyncs(ctx context.Context, repoID, keepCIRepoID int64) error {
	return forget(ctx, builder.Eq{"repo_id": repoID}.And(builder.Neq{"ci_repo_id": keepCIRepoID}))
}

// deleteLinkSyncs removes the state of the pairs matching cond, with the links that made them.
func deleteLinkSyncs(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(LinkSync))
	return err
}

// ListStaleLinkSyncs are the pipeline repos with a pair that isn't at version: a link never synced, a pair forgotten
// or failed, or one from before the sync's rules changed. A pipeline repo that never synced its own rules counts too.
func ListStaleLinkSyncs(ctx context.Context, version int) ([]int64, error) {
	stale := builder.Expr("NOT EXISTS (SELECT 1 FROM anorak_link_sync WHERE anorak_link_sync.ci_repo_id = anorak_ci_link.ci_repo_id AND anorak_link_sync.repo_id = anorak_ci_link.repo_id AND anorak_link_sync.version = ?)", version)
	var ids []int64
	if err := db.GetEngine(ctx).Table("anorak_ci_link").Where(stale).Distinct("ci_repo_id").Find(&ids); err != nil {
		return nil, err
	}
	var own []int64
	ownStale := builder.Expr("NOT EXISTS (SELECT 1 FROM anorak_link_sync WHERE anorak_link_sync.ci_repo_id = branci_pipeline_repo.repo_id AND anorak_link_sync.repo_id = branci_pipeline_repo.repo_id AND anorak_link_sync.version = ?)", version)
	if err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where(builder.Eq{"created_for_repo_id": 0}.And(ownStale)).Cols("repo_id").Find(&own); err != nil {
		return nil, err
	}
	return append(ids, own...), nil
}

// SeedLinkSyncs starts each pair's state from its pipeline repo's one synced commit, at version 0, so the first sync
// follows renames since then and brings every pair in line once.
func SeedLinkSyncs(ctx context.Context) error {
	var rows []*PipelineRepo
	if err := db.GetEngine(ctx).Where("start_rules_commit <> ''").Find(&rows); err != nil {
		return err
	}
	for _, r := range rows {
		home := r.RepoID // a pipeline repo's own runs-here rows
		if r.CreatedFor != 0 {
			home = r.CreatedFor // a store's rows are in its code repo
		}
		if has, err := db.GetEngine(ctx).Exist(&LinkSync{CIRepoID: r.RepoID, RepoID: home}); err != nil {
			return err
		} else if !has {
			if err := db.Insert(ctx, &LinkSync{CIRepoID: r.RepoID, RepoID: home, Commit: r.StartRules}); err != nil {
				return err
			}
		}
	}
	return nil
}
