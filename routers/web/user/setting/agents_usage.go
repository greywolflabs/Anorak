// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
)

const tplSettingsAgentsUsage templates.TplName = "user/settings/agents_usage"

// AgentsUsage is the doer's All usage page: their plan limits and 30 days of tokens, which the page's script reads from
// the usage store the AI page's popup uses.
func AgentsUsage(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	ctx.Data["Title"] = ctx.Tr("agents.usage.usage")
	ctx.Data["PageIsSettingsUsage"] = true
	ctx.HTML(http.StatusOK, tplSettingsAgentsUsage)
}
