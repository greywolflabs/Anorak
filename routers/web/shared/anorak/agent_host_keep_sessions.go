// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// renderKeepSessions adds the host page's kept sessions switch, for whoever manages the host.
func renderKeepSessions(ctx *context.Context, page *hostsPage, host *anorak_model.AgentRunner) {
	card, ok := anorak_service.AgentHostKeepSessions(host)
	if !ok || !anorak_service.AgentsOn(ctx) {
		return
	}
	ctx.Data["AgentHostKeepSessions"] = card
	ctx.Data["AgentHostKeepSessionsURL"] = fmt.Sprintf("%s/hosts/%d/keep-sessions", page.link, host.ID)
}

// AgentHostKeepSessionsPost turns the host page's kept sessions switch on or off.
func AgentHostKeepSessionsPost(ctx *context.Context) {
	host := pageHost(ctx)
	if host == nil {
		return
	}
	on := ctx.FormBool("on")
	if err := anorak_service.SetAgentHostKeepSessions(ctx, host, on); err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("SetAgentHostKeepSessions", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, map[string]bool{"on": on})
}
