// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"net/http"

	"gitea.dev/routers/common"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// writeModelServers answers a change with the page's hosts as they are now.
func writeModelServers(ctx *context.Context, err error) {
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("model servers", err)
		}
		return
	}
	hosts, err := anorak_service.AgentConnections(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentConnections", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"hosts": hosts})
}

// AgentModelServerCheckPost queues a check of the Add or Edit form's address and key, run on the host as the doer.
func AgentModelServerCheckPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	id, err := anorak_service.CheckModelServerForm(ctx, ctx.Doer, shared_anorak.ModelServerFormOf(ctx))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("CheckModelServerForm", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"id": id})
}

// AgentModelServerCheck is a form's check, which the form polls until it ends.
func AgentModelServerCheck(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	v, err := anorak_service.ModelServerFormCheck(ctx, ctx.Doer, ctx.PathParamInt64("id"))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("ModelServerFormCheck", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, v)
}

// AgentModelServersPost adds or edits one of the doer's model servers.
func AgentModelServersPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	_, err := anorak_service.SaveModelServer(ctx, ctx.Doer, shared_anorak.ModelServerFormOf(ctx))
	writeModelServers(ctx, err)
}

// AgentModelServerDeletePost removes one of the doer's model servers.
func AgentModelServerDeletePost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	writeModelServers(ctx, anorak_service.DeleteOwnModelServer(ctx, ctx.Doer, ctx.PathParamInt64("id")))
}

// AgentModelServerOffPost turns the host admin's model server off for the doer's agents, or back on.
func AgentModelServerOffPost(ctx *context.Context) {
	if !mayConnectAgents(ctx) {
		return
	}
	writeModelServers(ctx, anorak_service.SetAdminModelServerOn(ctx, ctx.Doer, ctx.PathParamInt64("id"), !ctx.FormBool("off")))
}
