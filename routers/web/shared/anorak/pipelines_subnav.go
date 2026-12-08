// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	anorak_model "gitea.dev/models/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Pipelines tab pages, as its sub-nav names them: Pipelines (the list and every page it opens), Used by, Runs, History.
const (
	PipelinesFiles   = "files"
	PipelinesUsedBy  = "used_by"
	PipelinesRuns    = "runs"
	PipelinesHistory = "history"
)

// SetPipelinesPage lights the Pipelines tab and sub in its sub-nav; on a pipeline repo with Used by's count, the triggers
// in readable repos that use it, which Used by lists from PipelinesUsedBy.
func SetPipelinesPage(ctx *context.Context, sub string) bool {
	ctx.Data["PageIsPipelines"] = true
	ctx.Data["PipelinesSub"] = sub
	isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
	if !isCI { // History is the repository's own store's, once it has one
		store, err := anorak_model.OwnStoreOf(ctx, ctx.Repo.Repository.ID)
		if err != nil {
			ctx.ServerError("OwnStoreOf", err)
			return false
		}
		ctx.Data["PipelinesHasHistory"] = store != nil
		return true
	}
	ctx.Data["PipelinesHasHistory"] = true
	used, err := anorak_service.TriggersUsingCIRepo(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("TriggersUsingCIRepo", err)
		return false
	}
	ctx.Data["PipelinesUsedBy"], ctx.Data["PipelinesSubCount"] = used, len(used)
	if ctx.Doer != nil { // the notice on how its files' on: works, until they dismiss it
		dismissed, err := anorak_service.CIRepoNoticeDismissed(ctx, ctx.Doer.ID)
		if err != nil {
			ctx.ServerError("CIRepoNoticeDismissed", err)
			return false
		}
		ctx.Data["AgentCIRepoNotice"] = !dismissed
	}
	return true
}
