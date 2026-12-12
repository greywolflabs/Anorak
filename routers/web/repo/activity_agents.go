// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ActivityAgents is the Activity tab's Agents page: where the repository's agent time went, for whoever can see its
// agent tasks, counting only the tasks they could open.
func ActivityAgents(ctx *context.Context) {
	if !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.activity.navbar.agents")
	ctx.Data["PageIsActivity"] = true
	ctx.Data["PageIsAgentHours"] = true
	shared_anorak.AgentHours(ctx, anorak_service.HoursScope{Repo: ctx.Repo.Repository, Perm: ctx.Repo.Permission}, tplActivity)
}
