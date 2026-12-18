// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
)

// A repository's own store was the hidden pipeline repository created for it (created_for_repo_id) with the same owner,
// whose access followed it. Released versions up to v0.2.0-beta.17 made them; they are read here only by Init's upgrade
// steps, which normalize, link and convert them into ordinary pipeline repositories (services/anorak/store_convert.go).
// Until converted, a store is locked (putlive.Pending).

// UnconvertedStoreOf is the code repo's own store not converted yet, nil when it has none.
func UnconvertedStoreOf(ctx context.Context, codeRepoID int64) (*repo_model.Repository, error) {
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

// CreatedFor is the code repo a pipeline repository was made for, 0 for none.
func CreatedFor(ctx context.Context, repoID int64) (int64, error) {
	var id int64
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", repoID).Cols("created_for_repo_id").Get(&id)
	return id, err
}

// clearStore makes a store an ordinary pipeline repository.
func clearStore(ctx context.Context, storeID int64) error {
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", storeID).Update(map[string]any{"created_for_repo_id": 0})
	return err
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
				if err := clearStore(ctx, r.RepoID); err != nil {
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

// ConvertedStoreOf is the pipeline repository converted from the code repo's own store, nil when there is none.
func ConvertedStoreOf(ctx context.Context, codeRepoID int64) (*repo_model.Repository, error) {
	repo := new(repo_model.Repository)
	has, err := db.GetEngine(ctx).
		Join("INNER", "branci_pipeline_repo", "branci_pipeline_repo.repo_id = repository.id").
		Where("branci_pipeline_repo.converted_from = ?", codeRepoID).
		Asc("branci_pipeline_repo.id").
		Get(repo)
	if err != nil || !has {
		return nil, err
	}
	return repo, nil
}

// ListConvertedFrom are the code repos the converted stores were made for, by repository ID.
func ListConvertedFrom(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(PipelineRepo)).Where("converted_from <> 0").Asc("repo_id").Cols("converted_from").Find(&ids)
}
