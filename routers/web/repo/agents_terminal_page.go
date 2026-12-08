// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentTerminal templates.TplName = "repo/agents/terminal"

// AgentTerminalPage is the doer's terminal into their own workspace on the repo's agent host: their project folder,
// or with task, that task's folder as the task's workspace mode has it. What the terminal can do, the socket says.
func AgentTerminalPage(ctx *context.Context) {
	repo := ctx.Repo.Repository
	if ok, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, repo); err != nil {
		ctx.ServerError("CanRunAgents", err)
		return
	} else if !ok {
		ctx.NotFound(nil)
		return
	}
	if s := ctx.FormString("task"); s != "" {
		index, err := strconv.ParseInt(s, 10, 64)
		if err != nil || index < 1 {
			ctx.NotFound(nil)
			return
		}
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		if err != nil {
			ctx.ServerError("GetAgentTask", err)
			return
		} else if !has || task.NodeRunID != 0 { // a node task's copy is its pipeline run's alone
			ctx.NotFound(nil)
			return
		}
		ctx.Data["AgentTerminalTask"] = task
		ctx.Data["AgentTerminalWorktree"] = task.WorkspaceMode.OrDefault() == agent.WorkspaceWorktree
	}
	ctx.Data["Title"] = ctx.Tr("agents.terminal.title")
	ctx.Data["PageIsAgentTerminal"] = true
	ctx.Data["AgentTerminalTexts"] = shared_anorak.TerminalTexts(ctx, "")
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentTerminal)
	}
}
