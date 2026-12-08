// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"

	"xorm.io/builder"
)

// A repository's own store is the pipeline repository created for it (created_for_repo_id) with the same owner. Only
// stores keep a created_for_repo_id: it is cleared whenever a repository stops being one.

// OwnStoreOf is the code repo's own store, nil when it has none.
func OwnStoreOf(ctx context.Context, codeRepoID int64) (*repo_model.Repository, error) {
	repo := new(repo_model.Repository)
	has, err := db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id").
		Where("branci_pipeline_repo.created_for_repo_id = ?", codeRepoID).
		And("repository.owner_id = (SELECT owner_id FROM repository WHERE id = ?)", codeRepoID).
		Asc("branci_pipeline_repo.id").
		Get(repo)
	if err != nil || !has {
		return nil, err
	}
	return repo, nil
}

// StoreCodeRepo is the code repo whose own store storeID is, nil when it is no store.
func StoreCodeRepo(ctx context.Context, storeID int64) (*repo_model.Repository, error) {
	repo := new(repo_model.Repository)
	has, err := db.GetEngine(ctx).
		Where(builder.In("id", builder.Select("created_for_repo_id").From("branci_pipeline_repo").Where(builder.Eq{"repo_id": storeID}))).
		And("owner_id = (SELECT owner_id FROM repository WHERE id = ?)", storeID).
		Get(repo)
	if err != nil || !has {
		return nil, err
	}
	return repo, nil
}

// StoreLeftBehind is the store made for codeRepoID whatever its owner, as one a transfer of the code repo left behind.
func StoreLeftBehind(ctx context.Context, codeRepoID int64) (*repo_model.Repository, error) {
	repo := new(repo_model.Repository)
	has, err := db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id").
		Where("branci_pipeline_repo.created_for_repo_id = ?", codeRepoID).
		Asc("branci_pipeline_repo.id").
		Get(repo)
	if err != nil || !has {
		return nil, err
	}
	return repo, nil
}

// CreatedFor is the code repo a pipeline repository was made for, 0 for none.
func CreatedFor(ctx context.Context, repoID int64) (int64, error) {
	var id int64
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", repoID).Cols("created_for_repo_id").Get(&id)
	return id, err
}

// OwnStoreNames maps every own store's ID to its code repo's full name, for the site admin's repository list.
func OwnStoreNames(ctx context.Context, storeIDs []int64) (map[int64]string, error) {
	rows := make([]struct {
		RepoID    int64  `xorm:"repo_id"`
		OwnerName string `xorm:"owner_name"`
		Name      string `xorm:"name"`
	}, 0, len(storeIDs))
	if len(storeIDs) == 0 {
		return map[int64]string{}, nil
	}
	if err := db.GetEngine(ctx).Table("branci_pipeline_repo").
		Join("INNER", "repository", "repository.id = branci_pipeline_repo.created_for_repo_id").
		Where(builder.In("branci_pipeline_repo.repo_id", storeIDs)).
		Cols("branci_pipeline_repo.repo_id", "repository.owner_name", "repository.name").
		Find(&rows); err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(rows))
	for _, r := range rows {
		names[r.RepoID] = r.OwnerName + "/" + r.Name
	}
	return names, nil
}

// ClearStore makes a store an ordinary pipeline repository.
func ClearStore(ctx context.Context, storeID int64) error {
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", storeID).Update(map[string]any{"created_for_repo_id": 0})
	return err
}

// ClearStoresOf makes every pipeline repository created for codeRepoID an ordinary one, as when it is deleted.
func ClearStoresOf(ctx context.Context, codeRepoID int64) error {
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("created_for_repo_id = ?", codeRepoID).Update(map[string]any{"created_for_repo_id": 0})
	return err
}

// IsStoreUsedByOthers reports whether a repository other than its code repo uses a store's pipelines: a trigger of
// theirs runs its files, or they link it.
func IsStoreUsedByOthers(ctx context.Context, storeID, codeRepoID int64) (bool, error) {
	others := builder.And(builder.Eq{"ci_repo_id": storeID}, builder.Neq{"repo_id": codeRepoID})
	if has, err := db.GetEngine(ctx).Where(others).Exist(new(Trigger)); err != nil || has {
		return has, err
	}
	return db.GetEngine(ctx).Where(others).Exist(new(CILink))
}

// NormalizeOwnStores leaves each code repo at most one store: of the pipeline repositories created for it with its
// owner, the oldest linked one, else the oldest, which gets its link back. Every other created_for_repo_id is cleared.
// It answers the stores kept, as code repo ID to store ID.
func NormalizeOwnStores(ctx context.Context) (map[int64]int64, error) {
	var rows []*PipelineRepo
	if err := db.GetEngine(ctx).Where("created_for_repo_id <> 0").Asc("id").Find(&rows); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, 2*len(rows))
	for _, r := range rows {
		ids = append(ids, r.RepoID, r.CreatedFor)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	kept, keptLinked := map[int64]int64{}, map[int64]bool{}
	for _, r := range rows {
		store, code := repos[r.RepoID], repos[r.CreatedFor]
		if store == nil || code == nil || store.OwnerID != code.OwnerID {
			continue
		}
		linked, err := db.GetEngine(ctx).Exist(&CILink{RepoID: r.CreatedFor, CIRepoID: r.RepoID})
		if err != nil {
			return nil, err
		}
		if _, has := kept[r.CreatedFor]; !has || linked && !keptLinked[r.CreatedFor] {
			kept[r.CreatedFor], keptLinked[r.CreatedFor] = r.RepoID, linked
		}
	}
	return kept, db.WithTx(ctx, func(ctx context.Context) error {
		for _, r := range rows {
			if kept[r.CreatedFor] != r.RepoID {
				if err := ClearStore(ctx, r.RepoID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// ListStoreIDs are every repository's own store, by repository ID.
func ListStoreIDs(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(PipelineRepo)).Where("created_for_repo_id <> 0").Asc("repo_id").Cols("repo_id").Find(&ids)
}
