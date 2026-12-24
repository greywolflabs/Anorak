// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"errors"
	"io"
	"net/http"

	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// AgentsLayout answers the doer's layout, which a page asks for after a save that failed.
func AgentsLayout(ctx *context.Context) {
	layout, err := anorak_service.AgentLayoutOf(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("AgentLayoutOf", err)
		return
	}
	ctx.JSON(http.StatusOK, layout)
}

// AgentsLayoutPost applies one change to the doer's layout of the AI pages' side panels and answers the layout after
// it.
func AgentsLayoutPost(ctx *context.Context) {
	var change anorak_service.AgentLayoutChange
	body, err := io.ReadAll(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.AgentLayoutBodyMax))
	if err == nil {
		err = json.Unmarshal(body, &change) // refuses anything after the one change
	}
	if err != nil {
		status := http.StatusUnprocessableEntity
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			status = http.StatusRequestEntityTooLarge
		}
		ctx.JSON(status, api.AgentError{Error: "invalid", Message: "the body is one change of at most 16 KB"})
		return
	}
	layout, err := anorak_service.ChangeAgentLayout(ctx, ctx.Doer.ID, change)
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("ChangeAgentLayout", err)
		}
		return
	}
	ctx.JSON(http.StatusOK, layout)
}
