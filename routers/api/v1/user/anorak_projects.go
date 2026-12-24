// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/shared"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// CreateAgentProject makes a project from a name
func CreateAgentProject(ctx *context.APIContext) {
	// swagger:operation POST /user/agents/projects user userCreateAgentProject
	// ---
	// summary: Make a project from a name
	// description: A project is a private repository of yours with a first commit, made to be asked about rather than
	//   coded in. Its address is made from the name, the next free one when that is taken. 403 projects_off while the
	//   instance has projects switched off; 409 name_taken when you have a project of that name. The token needs write
	//   access to repositories too.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateAgentProjectOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/Repository"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBody[api.CreateAgentProjectOption](ctx.Base)
	if !ok {
		return
	}
	repo, err := anorak_service.MakeProject(ctx, ctx.Doer, anorak_service.NewProject{Name: opt.Name, Color: opt.Color, Icon: opt.Icon})
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	if repo, err = repo_model.GetRepositoryByID(ctx, repo.ID); err != nil { // as it is once made
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusCreated, shared.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm.AccessModeOwner}))
}
