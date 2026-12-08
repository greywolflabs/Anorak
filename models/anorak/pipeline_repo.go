// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PipelineRepo marks a repo whose tags publish pipeline versions.
type PipelineRepo struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE NOT NULL"`
	CreatedFor  int64              `xorm:"'created_for_repo_id' INDEX NOT NULL DEFAULT 0"`       // the code repo it was created together with, kept when unlinked
	StartRules  string             `xorm:"'start_rules_commit' VARCHAR(64) NOT NULL DEFAULT ''"` // a store's production commit its start rules were last brought in line with
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

// StartRulesCommit is the store's production commit its pipelines' trigger rows last matched, "" for none yet.
func StartRulesCommit(ctx context.Context, storeID int64) (string, error) {
	var sha string
	_, err := db.GetEngine(ctx).Table(new(PipelineRepo)).Where("repo_id = ?", storeID).Cols("start_rules_commit").Get(&sha)
	return sha, err
}

func SetStartRulesCommit(ctx context.Context, storeID int64, sha string) error {
	_, err := db.GetEngine(ctx).Where("repo_id = ?", storeID).Cols("start_rules_commit").Update(&PipelineRepo{StartRules: sha})
	return err
}

func (*PipelineRepo) TableName() string {
	return "branci_pipeline_repo"
}

func init() {
	db.RegisterModel(new(PipelineRepo))
}

// PipelineRepoIDs are every CI repo's ID, for pages that mark CI repos in a list of repos.
func PipelineRepoIDs(ctx context.Context) (container.Set[int64], error) {
	var ids []int64
	if err := db.GetEngine(ctx).Table(new(PipelineRepo)).Cols("repo_id").Find(&ids); err != nil {
		return nil, err
	}
	return container.SetOf(ids...), nil
}

func IsPipelineRepo(ctx context.Context, repoID int64) (bool, error) {
	return db.GetEngine(ctx).Exist(&PipelineRepo{RepoID: repoID})
}

// MarkPipelineRepo is a no-op if the repo is already marked.
func MarkPipelineRepo(ctx context.Context, repo *repo_model.Repository) error {
	return MarkPipelineRepoFor(ctx, repo, 0)
}

// MarkPipelineRepoFor marks a CI repo created together with the code repo createdFor.
func MarkPipelineRepoFor(ctx context.Context, repo *repo_model.Repository, createdFor int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := IsPipelineRepo(ctx, repo.ID)
		if err != nil || has {
			return err
		}
		if err := DeleteCILinksTo(ctx, repo.ID); err != nil { // one an add raced in after an unmark doesn't come back
			return err
		}
		return db.Insert(ctx, &PipelineRepo{OwnerID: repo.OwnerID, RepoID: repo.ID, CreatedFor: createdFor})
	})
}

// UnmarkPipelineRepo also removes the links to the repo, which no longer count, and clears it as the fleet's repo.
func UnmarkPipelineRepo(ctx context.Context, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(&PipelineRepo{}); err != nil {
			return err
		}
		if err := clearFleetRepo(ctx, repoID); err != nil {
			return err
		}
		return DeleteCILinksTo(ctx, repoID)
	})
}

// DeletePipelineRowsByRepo removes the pipeline records owned by a deleted repository.
func DeletePipelineRowsByRepo(ctx context.Context, repoID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		sess := db.GetEngine(ctx)
		byRepo := builder.Eq{"repo_id": repoID}
		storeRules := builder.Eq{"ci_repo_id": repoID}.And(builder.Neq{"file": ""}) // a store's start rules go with it
		if _, err := sess.In("trigger_id", builder.Select("id").From(new(Trigger).TableName()).Where(storeRules)).Delete(new(TriggerHistory)); err != nil {
			return err
		}
		if _, err := sess.Where(byRepo.Or(storeRules)).Delete(new(Trigger)); err != nil {
			return err
		}
		runs := builder.Select("id").From(new(Run).TableName()).Where(byRepo)
		if _, err := sess.In("run_id", runs).Delete(new(RunFile)); err != nil {
			return err
		}
		for _, table := range []any{new(Run), new(TriggerHistory), new(TriggerWebhook), new(PipelineRepo), new(WorkflowMove), new(PipelineSetting)} {
			if _, err := sess.Where(byRepo).Delete(table); err != nil {
				return err
			}
		}
		if err := DeleteAgentCIBranchesOf(ctx, repoID); err != nil {
			return err
		}
		if _, err := sess.Where(builder.Eq{"ci_repo_id": repoID}).Delete(new(NodeRunAsOK)); err != nil {
			return err
		}
		if _, err := sess.Where(byRepo.Or(builder.Eq{"ci_repo_id": repoID})).Delete(new(PipelineUpdate)); err != nil {
			return err
		}
		if err := DeleteNodeTestsByRepo(ctx, repoID); err != nil {
			return err
		}
		if err := clearFleetRepo(ctx, repoID); err != nil {
			return err
		}
		if err := ClearStoresOf(ctx, repoID); err != nil { // the delete decides about the store once this commits
			return err
		}
		return DeleteCILinksOf(ctx, repoID)
	})
}

// ListPipelineReposByOwner also checks the repo's current owner, so a row left stale by a transfer or delete is ignored.
func ListPipelineReposByOwner(ctx context.Context, ownerID int64) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 8)
	return repos, db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id").
		Where("branci_pipeline_repo.owner_id = ? AND repository.owner_id = ?", ownerID, ownerID).
		OrderBy("repository.lower_name").
		Find(&repos)
}

// ListPipelineRepos lists every CI repo of the instance, by owner and name.
func ListPipelineRepos(ctx context.Context) ([]*repo_model.Repository, error) {
	repos := make([]*repo_model.Repository, 0, 8)
	return repos, db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id").
		OrderBy("repository.owner_name, repository.lower_name").
		Find(&repos)
}
