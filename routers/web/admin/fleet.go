// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/base"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_actions "gitea.dev/routers/web/shared/actions"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

const (
	tplFleet       templates.TplName = "admin/fleet"
	tplFleetStatus templates.TplName = "admin/fleet_status"
	tplFleetEdit   templates.TplName = "admin/fleet_edit"
)

// Fleet shows the instance fleet's CI repo, its head against the applied fleet, the image builds, the runners and the
// capacity. The page polls itself: with refresh=1 it answers the status part only.
func Fleet(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("actions.fleet")
	ctx.Data["PageIsAdminFleet"] = true
	s, err := anorak_service.FleetStatusOf(ctx)
	if err != nil {
		ctx.ServerError("FleetStatusOf", err)
		return
	}
	trials, err := anorak_model.ListFleetTrials(ctx)
	if err != nil {
		ctx.ServerError("ListFleetTrials", err)
		return
	}
	v := newFleetView(ctx.Locale, s, trials)
	if trialsShown(s, trials) {
		if v.Trials, err = newFleetTrialsView(ctx, ctx.Locale, s, trials); err != nil {
			ctx.ServerError("newFleetTrialsView", err)
			return
		}
	}
	n, _, _ := activeTrials(trials)
	ctx.Data["FleetView"] = v
	if runners.Enabled() {
		ctx.Data["AddRunners"] = shared_anorak.AddRunnersData(ctx)
	} else {
		ctx.Data["AddRunnersOff"] = shared_anorak.AddRunnersOff(ctx)
	}
	ctx.Data["FleetRefreshMs"] = shared_actions.RefreshIntervalMs(s.Busy || n > 0)
	ctx.Data["FleetRefreshLink"] = setting.AppSubURL + "/-/admin/actions/fleet?refresh=1"
	if ctx.FormBool("refresh") {
		ctx.HTML(http.StatusOK, tplFleetStatus)
		return
	}
	repos, err := anorak_model.ListPipelineRepos(ctx)
	if err != nil {
		ctx.ServerError("ListPipelineRepos", err)
		return
	}
	ctx.Data["CIRepos"] = repos
	ctx.Data["FleetRepo"] = s.Repo
	ctx.Data["FleetRepoGone"] = s.RepoGone
	if v.Trials != nil && !v.Trials.Off && !v.Trials.NoRepo {
		if ctx.Data["FleetTry"], err = fleetTryData(ctx); err != nil {
			ctx.ServerError("fleetTryData", err)
			return
		}
	}
	ctx.HTML(http.StatusOK, tplFleet)
}

// FleetApplyPost applies the fleet at the commit the page showed, with the confirmations the admin ticked.
func FleetApplyPost(ctx *context.Context) {
	confirmed := 0
	if ctx.FormBool("confirm_limits") {
		confirmed |= anorak_model.FleetNeedsLimits
	}
	if ctx.FormBool("confirm_capacity") {
		confirmed |= anorak_model.FleetNeedsCapacity
	}
	row, err := anorak_service.ApplyFleet(ctx, ctx.Doer, ctx.FormInt64("repo_id"), ctx.FormString("commit"), confirmed)
	switch {
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Flash.Error(ctx.Tr("actions.fleet.apply_failed", strings.ReplaceAll(err.Error(), "\n", "; ")))
	case err != nil:
		ctx.ServerError("ApplyFleet", err)
		return
	case row.State == anorak_model.FleetApplyBuilding:
		ctx.Flash.Success(ctx.Tr("actions.fleet.building", base.ShortSha(row.CommitSHA)))
	default:
		ctx.Flash.Success(ctx.Tr("actions.fleet.applied"))
	}
	ctx.Redirect(setting.AppSubURL + "/-/admin/actions/fleet")
}

// FleetPost saves the instance fleet's CI repo.
func FleetPost(ctx *context.Context) {
	repoID := ctx.FormInt64("repo_id")
	switch err := anorak_service.SetFleetRepo(ctx, ctx.Doer, repoID); {
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Flash.Error(ctx.Tr("actions.fleet.not_ci_repo"))
	case err != nil:
		ctx.ServerError("SetFleetRepo", err)
		return
	case repoID == 0:
		ctx.Flash.Success(ctx.Tr("actions.fleet.cleared"))
	default:
		ctx.Flash.Success(ctx.Tr("actions.fleet.saved"))
	}
	ctx.Redirect(setting.AppSubURL + "/-/admin/actions/fleet")
}
