// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package org

import (
	"net/http"

	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// LoadOrgLabelTemplate adds a label template's labels to the organization.
func LoadOrgLabelTemplate(ctx *context.APIContext) {
	// swagger:operation POST /orgs/{org}/labels/templates/{name} organization orgLoadLabelTemplate
	// ---
	// summary: Add a label template's labels to the organization, leaving out those whose name it already has
	// produces:
	// - application/json
	// parameters:
	// - name: org
	//   in: path
	//   description: name of the organization
	//   type: string
	//   required: true
	// - name: name
	//   in: path
	//   description: the template, as GET /label/templates lists it
	//   type: string
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/LabelList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	labels, err := anorak_service.LoadLabelTemplate(ctx, 0, ctx.Org.Organization.ID, ctx.PathParam("name"))
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.APIErrorInternal(err)
		}
		return
	}
	ctx.JSON(http.StatusCreated, convert.ToLabelList(labels, nil, ctx.Org.Organization.AsUser()))
}
