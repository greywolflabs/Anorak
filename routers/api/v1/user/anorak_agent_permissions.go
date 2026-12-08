// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func toAPIPermissions(perms agent.Permissions) api.AgentPermissions {
	out := make(api.AgentPermissions, len(perms))
	for k, a := range perms {
		out[k] = string(a)
	}
	return out
}

// GetAgentPermissions gets what agents may do in your tasks
func GetAgentPermissions(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/permissions user userGetAgentPermissions
	// ---
	// summary: Get what agents may do in your tasks
	// description: Every group with its answer, starting settings filled in; site_admin is never unless you are a
	//   site admin.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentPermissions"
	//   "404":
	//     "$ref": "#/responses/notFound"
	perms, err := anorak_service.AgentPermissionsOf(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIPermissions(perms))
}

// SetAgentPermissions changes what agents may do in your tasks
func SetAgentPermissions(ctx *context.APIContext) {
	// swagger:operation PUT /user/agents/permissions user userSetAgentPermissions
	// ---
	// summary: Change what agents may do in your tasks
	// description: The groups named change and the others keep their answers. Tasks already running keep the answers
	//   they started with. An agent's token is refused.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentPermissions"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentPermissions"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBody[api.AgentPermissions](ctx.Base)
	if !ok {
		return
	}
	perms, err := anorak_service.SetAgentPermissions(ctx, ctx.Doer, *opt)
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIPermissions(perms))
}
