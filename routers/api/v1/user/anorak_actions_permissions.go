// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// GetUserActionsPermissions answers your own Actions settings.
func GetUserActionsPermissions(ctx *context.APIContext) {
	// swagger:operation GET /user/actions/permissions user userGetActionsPermissions
	// ---
	// summary: Get what the Actions job tokens of your repositories may do, as your Actions settings show it
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionsTokenPermissions"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	perms, err := anorak_service.OwnerActionsTokenPermissionsOf(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, perms)
}

// EditUserActionsPermissions changes your own Actions settings.
func EditUserActionsPermissions(ctx *context.APIContext) {
	// swagger:operation PATCH /user/actions/permissions user userEditActionsPermissions
	// ---
	// summary: Change what the Actions job tokens of your repositories may do; fields left out keep their value
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/EditActionsTokenPermissionsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionsTokenPermissions"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	edit, err := anorak_service.ParseActionsTokenPermissionsEdit(ctx.Req.Body)
	if err == nil {
		err = anorak_service.EditOwnerActionsTokenPermissions(ctx, ctx.Doer.ID, edit)
	}
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.APIErrorInternal(err)
		}
		return
	}
	GetUserActionsPermissions(ctx)
}
