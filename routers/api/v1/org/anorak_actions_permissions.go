// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package org

import (
	"net/http"

	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// GetOrgActionsPermissions answers the organization's Actions settings.
func GetOrgActionsPermissions(ctx *context.APIContext) {
	// swagger:operation GET /orgs/{org}/actions/permissions organization orgGetActionsPermissions
	// ---
	// summary: Get what the Actions job tokens of the organization's repositories may do, as its Actions settings show it
	// produces:
	// - application/json
	// parameters:
	// - name: org
	//   in: path
	//   description: name of the organization
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionsTokenPermissions"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	perms, err := anorak_service.OwnerActionsTokenPermissionsOf(ctx, ctx.Org.Organization.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, perms)
}

// EditOrgActionsPermissions changes the organization's Actions settings.
func EditOrgActionsPermissions(ctx *context.APIContext) {
	// swagger:operation PATCH /orgs/{org}/actions/permissions organization orgEditActionsPermissions
	// ---
	// summary: Change what the Actions job tokens of the organization's repositories may do; fields left out keep their value
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: org
	//   in: path
	//   description: name of the organization
	//   type: string
	//   required: true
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
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	edit, err := anorak_service.ParseActionsTokenPermissionsEdit(ctx.Req.Body)
	if err == nil {
		err = anorak_service.EditOwnerActionsTokenPermissions(ctx, ctx.Org.Organization.ID, edit)
	}
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.APIErrorInternal(err)
		}
		return
	}
	GetOrgActionsPermissions(ctx)
}
