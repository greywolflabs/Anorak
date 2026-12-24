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
	ctx.Data["SharedMemoryLink"] = ctx.Repo.RepoLink + "/settings/agents/memories"
	if agentsNav(ctx) {
		if ctx.Repo.Project != nil { // under the project's heading and tabs alone, as its Drive
			ctx.Data["ShowAgentWorkspace"], ctx.Data["ShowAgentsNav"] = false, false
		}
		ctx.HTML(http.StatusOK, tplAgentMemory)
	}
}

// AgentMemory is the repo's memory page: its shared note to read, and the doer's own note of it.
func AgentMemory(ctx *context.Context) {
	if shared_anorak.RepoMemoryPage(ctx, ctx.Repo.Repository.ID) {
		renderAgentMemory(ctx)
	}
}

// AgentMemoryPost saves the doer's own note of the repo, undoes its latest change or restores it.
func AgentMemoryPost(ctx *context.Context) {
	id := ctx.Repo.Repository.ID
	if shared_anorak.MemoryPost(ctx, id, memory.NoteMine) && shared_anorak.RepoMemoryPage(ctx, id) {
		renderAgentMemory(ctx)
	} else if !ctx.Written() {
		ctx.Redirect(ctx.Repo.RepoLink + "/agents/memory")
	}
}
