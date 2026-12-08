// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	docs_indexer "gitea.dev/modules/indexer/docs"
)

// Past tasks of a person's other repos: the same index entries
// as the turn's repo's past tasks, each repo one more area of one search.

var (
	historyReposMax     = 50 // repos one search covers; tests lower it
	historyReposLeftOut = 20 // repos past the cap an answer names
)

// pastTaskRepos are the repos the person's dashboard lists, but exclude, holding people's tasks the person may read,
// the newest task activity's historyReposMax by ID (so a page only shifts when one enters or leaves the cut), then up to
// historyReposLeftOut more the cap left out, newest first.
func pastTaskRepos(ctx context.Context, doer *user_model.User, exclude int64) (searched, leftOut []*repo_model.Repository, err error) {
	cond := repo_model.SearchRepositoryCondition(repo_model.SearchRepoOptions{Actor: doer, OwnerID: doer.ID, Private: true, UnitType: unit_model.TypeCode})
	ids, err := anorak_model.HistoryTaskRepos(ctx, cond, exclude, 2*(historyReposMax+historyReposLeftOut))
	if err != nil {
		return nil, nil, err
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		r := repos[id]
		if r == nil {
			continue
		}
		if _, ok, err := canReadPastTasks(ctx, r, doer); err != nil {
			return nil, nil, err
		} else if !ok {
			continue
		}
		if len(searched) < historyReposMax {
			searched = append(searched, r)
		} else if leftOut = append(leftOut, r); len(leftOut) == historyReposLeftOut {
			break
		}
	}
	slices.SortFunc(searched, func(a, b *repo_model.Repository) int { return cmp.Compare(a.ID, b.ID) })
	return searched, leftOut, nil
}

// canReadPastTasks reports whether the person reads the repo's tasks, as the task pages check, with their permission.
func canReadPastTasks(ctx context.Context, r *repo_model.Repository, doer *user_model.User) (access_model.Permission, bool, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, r, doer)
	if err != nil {
		return perm, false, err
	}
	return perm, CanReadAgents(ctx, perm), nil
}

// searchPastTasks searches the repos' people's tasks' conversations, from the skip-th hit on, a page's worth. Each hit
// is checked again against its task and row, and against the repo it was found in.
func searchPastTasks(ctx context.Context, repos []*repo_model.Repository, keyword string, skip int) (*DriveSearchResult, error) {
	idx := docsIndex.Load()
	if idx == nil {
		return nil, ErrDocsSearchNotReady
	}
	if len(repos) == 0 {
		return &DriveSearchResult{}, nil
	}
	byID := make(map[int64]*repo_model.Repository, len(repos))
	areas := make([]docs_indexer.Area, 0, len(repos))
	for _, r := range repos {
		byID[r.ID] = r
		areas = append(areas, docs_indexer.Area{Scope: docs_indexer.Scope{Kind: docs_indexer.ScopeRepo, ID: r.ID}, Sources: []string{docs_indexer.SourceTask}})
	}
	res, err := (*idx).Search(ctx, &docs_indexer.SearchOptions{Areas: areas, Keyword: keyword, Skip: skip, Limit: DocsSearchPage})
	if err != nil {
		return nil, err
	}
	var taskIDs []int64
	for _, h := range res.Hits {
		if id, err := strconv.ParseInt(h.Key, 10, 64); err == nil && h.Source == docs_indexer.SourceTask {
			taskIDs = append(taskIDs, id)
		}
	}
	past, err := loadPastWork(ctx, slices.Collect(maps.Keys(byID)), taskIDs, nil)
	if err != nil {
		return nil, err
	}
	result := &DriveSearchResult{Hits: len(res.Hits), Total: res.Total}
	allowed := []string{docs_indexer.SourceTask}
	for i, h := range res.Hits {
		id, _ := strconv.ParseInt(h.Key, 10, 64)
		file := past.hit(h, id, allowed)
		if file == nil {
			result.About = true
			continue
		}
		file.Hit, file.Repo, file.Score = skip+i, byID[h.Scope.ID], h.Score
		if file.Snippets, file.More, err = historySnippets(ctx, file.History, h.Matches); err != nil {
			return nil, err
		}
		result.Files = append(result.Files, file)
	}
	return result, nil
}
