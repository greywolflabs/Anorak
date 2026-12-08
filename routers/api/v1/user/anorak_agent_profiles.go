// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// MayConnectAgents answers whom the instance doesn't let use agents as for routes that aren't there.
func MayConnectAgents(ctx *context.APIContext) {
	ok, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
	} else if !ok {
		ctx.APIErrorNotFound()
	}
}

func writeAgentProfileError(ctx *context.APIContext, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		ctx.APIErrorInternal(err)
	}
}

// ListAgentProfiles lists the doer's agents
func ListAgentProfiles(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/profiles user userListAgentProfiles
	// ---
	// summary: List your agents, oldest first
	// description: With no agents yet, each engine you're signed in to gets a starter agent named after it, which joins your Coding agents.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProfileList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	profiles, err := anorak_service.ListAgentProfiles(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentProfile, 0, len(profiles))
	for _, p := range profiles {
		out = append(out, common.ToAPIAgentProfile(p))
	}
	ctx.JSON(http.StatusOK, out)
}

// CreateAgentProfile adds an agent
func CreateAgentProfile(ctx *context.APIContext) {
	// swagger:operation POST /user/agents/profiles user userCreateAgentProfile
	// ---
	// summary: Add an agent
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateAgentProfileOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentProfile"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBody[api.CreateAgentProfileOption](ctx.Base)
	if !ok {
		return
	}
	p := &anorak_model.AgentProfile{Name: opt.Name, Engine: opt.Engine, Model: opt.Model, Effort: opt.Effort, Instructions: opt.Instructions}
	if err := anorak_service.CreateAgentProfile(ctx, ctx.Doer.ID, p); err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusCreated, common.ToAPIAgentProfile(p))
}

// GetAgentProfile returns one of the doer's agents
func GetAgentProfile(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/profiles/{id} user userGetAgentProfile
	// ---
	// summary: Get one of your agents
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: the agent's ID
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProfile"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	p, err := anorak_service.GetAgentProfile(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, common.ToAPIAgentProfile(p))
}

// EditAgentProfile changes one of the doer's agents
func EditAgentProfile(ctx *context.APIContext) {
	// swagger:operation PATCH /user/agents/profiles/{id} user userEditAgentProfile
	// ---
	// summary: Change one of your agents
	// description: The fields left out stay. A change applies from the next turn that's queued.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: the agent's ID
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/EditAgentProfileOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProfile"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBody[api.EditAgentProfileOption](ctx.Base)
	if !ok {
		return
	}
	p, err := anorak_service.EditAgentProfile(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"), &anorak_service.AgentProfileEdit{
		Name: opt.Name, Engine: opt.Engine, Model: opt.Model, Effort: opt.Effort, Instructions: opt.Instructions,
	})
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, common.ToAPIAgentProfile(p))
}

// GetAgentProfileUses says where one of the doer's agents is used
func GetAgentProfileUses(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/profiles/{id}/uses user userGetAgentProfileUses
	// ---
	// summary: Where one of your agents is used, as deleting it would change
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: the agent's ID
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProfileUses"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	uses, err := anorak_service.GetAgentProfileUses(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, common.ToAPIAgentProfileUses(uses))
}

// DeleteAgentProfile deletes one of the doer's agents
func DeleteAgentProfile(ctx *context.APIContext) {
	// swagger:operation DELETE /user/agents/profiles/{id} user userDeleteAgentProfile
	// ---
	// summary: Delete one of your agents
	// description: It leaves your lists, the agents after it moving up, and the answer says where it was used.
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   description: the agent's ID
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProfileUses"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	uses, err := anorak_service.DeleteAgentProfile(ctx, ctx.Doer.ID, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, common.ToAPIAgentProfileUses(uses))
}

// GetAgentLists returns the doer's Coding agents and Reviewers
func GetAgentLists(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/lists user userGetAgentLists
	// ---
	// summary: Get your Coding agents and Reviewers
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentLists"
	//   "404":
	//     "$ref": "#/responses/notFound"
	lists, err := anorak_service.GetAgentListsOf(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, &api.AgentLists{Coding: lists.Coding, Reviewers: lists.Reviewers})
}

// SetAgentLists replaces the doer's Coding agents and Reviewers
func SetAgentLists(ctx *context.APIContext) {
	// swagger:operation PUT /user/agents/lists user userSetAgentLists
	// ---
	// summary: Replace your Coding agents and Reviewers
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentLists"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentLists"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBody[api.AgentLists](ctx.Base)
	if !ok {
		return
	}
	lists := &anorak_service.AgentLists{Coding: opt.Coding, Reviewers: opt.Reviewers}
	if err := anorak_service.SetAgentLists(ctx, ctx.Doer.ID, lists); err != nil {
		writeAgentProfileError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, &api.AgentLists{Coding: append([]int64{}, lists.Coding...), Reviewers: append([]int64{}, lists.Reviewers...)})
}
