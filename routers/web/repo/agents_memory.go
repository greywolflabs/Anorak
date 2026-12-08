// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	"gitea.dev/services/context"
)

const tplAgentMemory templates.TplName = "repo/agents/memory"

func renderAgentMemory(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("agents.memory.title")
	ctx.Data["PageIsAgentMemory"] = true
	ctx.Data["MemoryAction"] = ctx.Repo.RepoLink + "/agents/memory"
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentMemory)
	}
}

// AgentMemory is the repo's memory page: the instance owner's note of this repo, which their agents keep.
func AgentMemory(ctx *context.Context) {
	if shared_anorak.MemoryPage(ctx, ctx.Repo.Repository.ID, memory.NoteRepo) {
		renderAgentMemory(ctx)
	}
}

// AgentMemoryPost saves the repo's note, or undoes its latest change.
func AgentMemoryPost(ctx *context.Context) {
	if shared_anorak.MemoryPost(ctx, ctx.Repo.Repository.ID, memory.NoteRepo) {
		renderAgentMemory(ctx)
	} else if !ctx.Written() {
		ctx.Redirect(ctx.Repo.RepoLink + "/agents/memory")
	}
}
