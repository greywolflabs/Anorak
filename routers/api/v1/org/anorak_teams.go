// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package org

import (
	"net/http"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The team actions Gitea has no API for.

func writeTeamError(ctx *context.APIContext, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		ctx.APIErrorInternal(err)
	}
}

// LeaveTeam takes you out of a team.
func LeaveTeam(ctx *context.APIContext) {
	// swagger:operation POST /teams/{id}/leave organization orgLeaveTeam
	// ---
	// summary: Leave a team you are a member of, as the team page's Leave does
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: id of the team
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.LeaveTeam(ctx, ctx.Org.Team, ctx.Doer); err != nil {
		writeTeamError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// ListTeamInvites lists a team's invites waiting to be opened.
func ListTeamInvites(ctx *context.APIContext) {
	// swagger:operation GET /teams/{id}/invites organization orgListTeamInvites
	// ---
	// summary: List a team's email invites whose link nobody opened yet
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: id of the team
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/TeamInviteList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	invites, err := anorak_service.TeamInvitesOf(ctx, ctx.Org.Team)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, invites)
}

// CreateTeamInvite emails an invite to join a team.
func CreateTeamInvite(ctx *context.APIContext) {
	// swagger:operation POST /teams/{id}/invites organization orgCreateTeamInvite
	// ---
	// summary: Email an invite to join a team; whoever opens its link while signed in joins
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: id of the team
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/CreateTeamInviteOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/TeamInvite"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	invite, err := anorak_service.InviteToTeam(ctx, ctx.Doer, ctx.Org.Team, web.GetForm[*api.CreateTeamInviteOption](ctx).Email)
	if err != nil {
		writeTeamError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, invite)
}

// DeleteTeamInvite withdraws a team's invite.
func DeleteTeamInvite(ctx *context.APIContext) {
	// swagger:operation DELETE /teams/{id}/invites/{invite} organization orgDeleteTeamInvite
	// ---
	// summary: Withdraw a team's email invite, so its link stops working
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: id of the team
	//   type: integer
	//   format: int64
	//   required: true
	// - name: invite
	//   in: path
	//   description: id of the invite
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.RemoveTeamInvite(ctx, ctx.Org.Team, ctx.PathParamInt64("invite")); err != nil {
		writeTeamError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
