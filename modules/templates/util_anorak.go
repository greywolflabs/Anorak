// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package templates

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/container"
	"gitea.dev/modules/log"
)

// docsURL is the user docs site, which docs/site builds
const docsURL = "https://docs.anorak.sh/"

type AnorakUtils struct {
	ctx context.Context
}

func NewAnorakUtils(ctx context.Context) *AnorakUtils {
	return &AnorakUtils{ctx: ctx}
}

// DocsURL is the address of a page of the user docs, such as "pipelines/runs/#runners", or of their front page for "".
func (a *AnorakUtils) DocsURL(page string) string {
	return docsURL + page
}

// IsCIRepo reports whether a repo is a CI repo, from one lookup per request, so a list of repos costs one query.
func (a *AnorakUtils) IsCIRepo(repoID int64) bool {
	ids, err := cache.GetWithContextCache(a.ctx, "anorak", "ci_repo_ids", func(ctx context.Context, _ string) (container.Set[int64], error) {
		return anorak_model.PipelineRepoIDs(ctx)
	})
	if err != nil {
		log.Error("PipelineRepoIDs: %v", err)
		return false
	}
	return ids.Contains(repoID)
}
