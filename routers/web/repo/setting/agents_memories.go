// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	"gitea.dev/services/context"
)

const tplAgentsMemories templates.TplName = "repo/settings/agents_memories"

// AgentsMemoriesOn answers 404 unless agents are on and the repo's Agents unit is: the shared note changes only then.
func AgentsMemoriesOn(ctx *context.Context) {
	if !anorak_model.AgentsOn(ctx) || !ctx.Repo.Repository.UnitEnabled(ctx, unit_model.TypeAgents) {
		ctx.NotFound(nil)
	}
}

func renderAgentsMemories(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("agents.memory.repo_settings_title")
	ctx.Data["PageIsSettingsAgentsMemories"] = true
	ctx.Data["MemoryAction"] = ctx.Repo.RepoLink + "/settings/agents/memories"
	ctx.HTML(http.StatusOK, tplAgentsMemories)
}

// AgentsMemories is Settings → Agents → Memories: the repo's shared note, with its changes.
func AgentsMemories(ctx *context.Context) {
	if shared_anorak.SharedMemoryPage(ctx, ctx.Repo.Repository.ID) {
		renderAgentsMemories(ctx)
	}
}

// AgentsMemoriesPost saves the repo's shared note, undoes its latest change or restores it.
func AgentsMemoriesPost(ctx *context.Context) {
	id := ctx.Repo.Repository.ID
	if shared_anorak.MemoryPost(ctx, id, memory.NoteRepo) && shared_anorak.SharedMemoryPage(ctx, id) {
		renderAgentsMemories(ctx)
	} else if !ctx.Written() {
		ctx.Redirect(ctx.Repo.RepoLink + "/settings/agents/memories")
	}
}
