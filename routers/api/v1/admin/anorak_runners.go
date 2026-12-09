// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_runners "gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// AddRunnerContainer adds a global runner as a container in the install account's rootless Podman
func AddRunnerContainer(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/runners/containers admin addAdminRunnerContainer
	// ---
	// summary: Add a global runner as a container in the install account's rootless Podman
	// description: It starts in the background, its first start pulling the image. Deleting the runner removes its
	//   container too.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AddRunnerContainerOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/Runner"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	if err := anorak_runners.Check(); err != nil {
		ctx.APIErrorNotFound(err.Error())
		return
	}
	form := web.GetForm[*api.AddRunnerContainerOption](ctx)
	runner, err := anorak_runners.Add(ctx, form.Labels)
	if errors.Is(err, util.ErrInvalidArgument) {
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusCreated, convert.ToActionRunner(ctx, runner))
}
