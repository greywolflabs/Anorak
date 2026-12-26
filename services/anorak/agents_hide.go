// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
)

// UploadPackHideConfig is the git config, as key=value, that a fetch from the repository by someone with perm runs
// upload-pack with: the journals of the tasks TaskHidden hides from them hidden, by ref and by commit ID. None for anyone
// else, or while it has no such task. A fetch with it speaks protocol v0, which its transport sees to.
func UploadPackHideConfig(ctx context.Context, repo *repo_model.Repository, perm access_model.Permission) ([]string, error) {
	indexes, err := anorak_model.HiddenTaskIndexes(ctx, repo.ID, perm)
	if err != nil {
		return nil, err
	}
	return hideRefsConfig(indexes), nil
}

// hideRefsConfig hides the tasks' journals: their refs from the advertisement, and their commits from a want by ID, which
// git's reachability check would let through, as it counts hidden refs. Without wants by ID a partial clone can't fetch
// what it left out, so none is made.
func hideRefsConfig(indexes []int64) []string {
	if len(indexes) == 0 {
		return nil
	}
	out := []string{"uploadpack.allowAnySHA1InWant=false", "uploadpack.allowTipSHA1InWant=false", "uploadpack.allowReachableSHA1InWant=false", "uploadpack.allowFilter=false"}
	for _, index := range indexes {
		out = append(out, "transfer.hideRefs="+agent.TaskRef(index))
	}
	return out
}
