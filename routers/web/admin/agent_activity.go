// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentActivity templates.TplName = "admin/agent_activity"

// AgentActivity is Monitoring's Agent activity page: every repository's agent time at once.
func AgentActivity(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("admin.monitor.agent_activity")
	ctx.Data["PageIsAdminMonitorAgentActivity"] = true
	shared_anorak.AgentHours(ctx, anorak_service.HoursScope{}, tplAgentActivity)
}
