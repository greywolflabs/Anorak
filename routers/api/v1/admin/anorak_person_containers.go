// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"
	"strconv"

	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/shared"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func toPersonContainer(info *anorak_service.PersonContainerInfo) *api.PersonContainer {
	out := &api.PersonContainer{UserID: info.UserID, Slot: -1, State: "orphan", HostID: info.HostID, Unit: info.Unit, Volume: info.Volume, Conflict: info.Conflict, VolumeBytes: info.VolumeBytes, ImageCurrent: info.ImageCurrent}
	if info.Person != nil {
		out.Username = info.Person.Name
	}
	if info.Row != nil {
		out.Slot, out.State, out.Image = info.Row.Slot, info.Row.State, info.Row.Image
	}
	return out
}

// ListPersonContainers lists people's agent host containers
func ListPersonContainers(ctx *context.APIContext) {
	// swagger:operation GET /admin/agents/containers admin adminListPersonContainers
	// ---
	// summary: List people's own agent host containers on a multi-user server
	// description: Every person's container the server records, and what Podman holds of people's containers without a record. 409 not_multi unless the install is multi-user with Podman.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/PersonContainerList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	list, err := anorak_service.ListPersonContainers(ctx)
	if err != nil {
		shared.WriteAgentError(ctx, err)
		return
	}
	out := make([]*api.PersonContainer, 0, len(list))
	for _, info := range list {
		out = append(out, toPersonContainer(info))
	}
	ctx.JSON(http.StatusOK, out)
}

// EnsurePersonContainer starts a person's agent host container
func EnsurePersonContainer(ctx *context.APIContext) {
	// swagger:operation POST /admin/agents/containers/{user_id} admin adminEnsurePersonContainer
	// ---
	// summary: Make sure a person's own agent host runs in its container on a multi-user server
	// description: Makes the person's agent host, uid/gid slot, volume, credentials and unit when missing, and starts it. Asking again changes nothing for a running container.
	// produces:
	// - application/json
	// parameters:
	// - name: user_id
	//   in: path
	//   description: id of the person
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PersonContainer"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	userID := ctx.PathParamInt64("user_id")
	row, err := anorak_service.EnsurePersonContainer(ctx, ctx.Doer, userID)
	if err != nil {
		shared.WriteAgentError(ctx, err)
		return
	}
	person, err := user_model.GetUserByID(ctx, userID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, toPersonContainer(&anorak_service.PersonContainerInfo{UserID: userID, Person: person, Row: row, HostID: row.HostID, Volume: true, ImageCurrent: true}))
}

// RemovePersonContainer removes a person's agent host container
func RemovePersonContainer(ctx *context.APIContext) {
	// swagger:operation DELETE /admin/agents/containers/{user_id} admin adminRemovePersonContainer
	// ---
	// summary: Remove a person's agent host container
	// description: Removes the person's container and credentials, keeping their volume and slot unless volume is true. Refused with 409 host_active while the person has an agent host, active or retiring.
	// produces:
	// - application/json
	// parameters:
	// - name: user_id
	//   in: path
	//   description: id of the person, also one who was deleted
	//   type: integer
	//   format: int64
	//   required: true
	// - name: volume
	//   in: query
	//   description: remove the person's volume too, with everything in it, freeing their slot
	//   type: boolean
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	volume := false
	if v := ctx.FormString("volume"); v != "" {
		var err error
		if volume, err = strconv.ParseBool(v); err != nil {
			ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "volume is true or false"})
			return
		}
	}
	if err := anorak_service.RemovePersonContainer(ctx, ctx.Doer, ctx.PathParamInt64("user_id"), volume); err != nil {
		shared.WriteAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
