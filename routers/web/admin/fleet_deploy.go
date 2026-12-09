// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"

	"gitea.dev/modules/base"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

// FleetDeploy answers what the Add runners form opens with
func FleetDeploy(ctx *context.Context) {
	if err := runners.Check(); err != nil {
		ctx.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	form, err := anorak_service.ReadFleetDeployForm(ctx, ctx.Doer)
	if errors.Is(err, anorak_service.ErrFleetDeployStale) {
		ctx.JSONError(err.Error())
		return
	} else if err != nil {
		ctx.ServerError("ReadFleetDeployForm", err)
		return
	}
	ctx.JSON(http.StatusOK, form)
}

// FleetDeployPost checks the Add runners form or deploys it: 422 answers a refused deploy with what stops it, 409 a
// fleet that changed since the form opened
func FleetDeployPost(ctx *context.Context) {
	if err := runners.Check(); err != nil {
		ctx.JSON(http.StatusNotFound, map[string]string{"error": err.Error()})
		return
	}
	var form api.FleetDeployOption
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&form); err != nil {
		ctx.JSONError("the form is too large or isn't JSON")
		return
	}
	res, err := anorak_service.DeployFleet(ctx, anorak_service.FleetDeployInputOf(ctx.Doer, &form))
	switch {
	case errors.Is(err, anorak_service.ErrFleetDeployStale):
		ctx.JSON(http.StatusConflict, map[string]string{"error": err.Error()})
	case errors.Is(err, anorak_service.ErrFleetDeployRefused):
		ctx.JSON(http.StatusUnprocessableEntity, res)
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, util.ErrPermissionDenied):
		ctx.JSONError(err.Error())
	case err != nil:
		ctx.ServerError("DeployFleet", err)
	default:
		if !form.Check { // shown once the form closes and the page reloads
			short := base.ShortSha(res.Commit)
			switch {
			case res.Pull != nil:
				ctx.Flash.Success(ctx.Tr("actions.fleet.deploy.flash_pull", res.Pull.Number, res.Repo))
			case res.ApplyError != "":
				ctx.Flash.Warning(ctx.Tr("actions.fleet.deploy.flash_pending", res.Repo, short, res.ApplyError))
			default:
				ctx.Flash.Success(ctx.Tr("actions.fleet.deploy.flash_applied", res.Template, res.Count, res.Repo, short))
			}
		}
		ctx.JSON(http.StatusOK, res)
	}
}

// FleetDeployStatus counts a template's runners by how far they are, which the form shows after a deploy
func FleetDeployStatus(ctx *context.Context) {
	s, err := anorak_service.DeployStatus(ctx, ctx.FormString("template"))
	if err != nil {
		ctx.ServerError("DeployStatus", err)
		return
	}
	ctx.JSON(http.StatusOK, s)
}
