// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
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

// Fleet shows the instance fleet's hidden repo, its head against the applied fleet, the image builds, the runners and the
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
	if !setFleetHeader(ctx, s.Repo, s.RepoGone) || !setFleetMoved(ctx, s.Repo) || !setFleetDraftLines(ctx, s.Repo, s.RepoGone) {
		return
	}
	if v.Trials != nil && !v.Trials.Off && !v.Trials.NoRepo {
		if ctx.Data["FleetTry"], err = fleetTryData(ctx); err != nil {
			ctx.ServerError("fleetTryData", err)
			return
		}
	}
	ctx.HTML(http.StatusOK, tplFleet)
}

// fleetClone is the bar's Clone box, as repo/pipelines/store_clone shows it
type fleetClone struct {
	*repo_model.CloneLink
	Link, Title string
	Desc        template.HTML
}

// setFleetHeader fills the Fleet page's repository bar: the hidden repo, its production version and its Clone box
func setFleetHeader(ctx *context.Context, repo *repo_model.Repository, gone bool) bool {
	ctx.Data["FleetRepo"] = repo
	ctx.Data["FleetRepoGone"] = gone
	if repo == nil {
		return true
	}
	if !repo.IsEmpty {
		version, err := anorak_service.ProductionVersion(ctx, repo)
		if err != nil {
			ctx.ServerError("ProductionVersion", err)
			return false
		}
		ctx.Data["FleetVersion"] = version
	}
	hidden, err := repo_model.IsHiddenRepo(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("IsHiddenRepo", err)
		return false
	}
	ctx.Data["FleetRepoHidden"] = hidden
	ctx.Data["FleetClone"] = &fleetClone{
		CloneLink: repo.CloneLink(ctx, ctx.Doer),
		Link:      repo.Link(),
		Title:     ctx.Locale.TrString("actions.fleet.clone_title"),
		Desc:      ctx.Locale.Tr("actions.fleet.clone_desc", repo.DefaultBranch),
	}
	return true
}

// setFleetMoved fills the Status tab's one-time line about the move into the hidden repo at upgrade, or why it failed
func setFleetMoved(ctx *context.Context, repo *repo_model.Repository) bool {
	row, err := anorak_model.GetFleet(ctx, 0)
	if err != nil {
		ctx.ServerError("GetFleet", err)
		return false
	}
	switch {
	case row == nil || repo == nil:
	case row.MoveError != "":
		ctx.Data["FleetMoveFailed"] = ctx.Locale.Tr("actions.fleet.move_failed", repo.FullName(), row.MoveError)
	case row.MovedSeen:
	case row.MovedHow == anorak_model.FleetMovedTucked:
		ctx.Data["FleetMoved"] = ctx.Locale.Tr("actions.fleet.moved_tucked", row.MovedFrom, repo.FullName())
	case row.MovedHow == anorak_model.FleetMovedCopied:
		ctx.Data["FleetMoved"] = ctx.Locale.Tr("actions.fleet.moved_copied", repo.FullName(), row.MovedFrom)
	}
	return true
}

// FleetMovedDismissPost hides the line about the move for good
func FleetMovedDismissPost(ctx *context.Context) {
	if err := anorak_model.UpdateFleet(ctx, 0, &anorak_model.Fleet{MovedSeen: true}, "moved_seen"); err != nil {
		ctx.ServerError("UpdateFleet", err)
		return
	}
	ctx.Redirect(setting.AppSubURL + "/-/admin/actions/fleet")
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

// fleetDraftLine is a draft of the fleet the Status tab points to
type fleetDraftLine struct {
	Agent, Title, Link string
	Saved              time.Time
	Changes            int
}

// maxFleetTaskDraftLines bounds the agent task drafts the Status tab lists
const maxFleetTaskDraftLines = 3

// setFleetDraftLines tells the Status tab about the doer's draft and the agent tasks' drafts with changes
func setFleetDraftLines(ctx *context.Context, repo *repo_model.Repository, gone bool) bool {
	if repo == nil || gone || repo.IsEmpty {
		return true
	}
	own, err := anorak_service.FleetDraftAt(ctx, repo, anorak_service.OwnDraft(ctx.Doer.ID).Branch)
	if err != nil {
		ctx.ServerError("FleetDraftAt", err)
		return false
	}
	if own.Exists() {
		ctx.Data["FleetYourDraft"] = &fleetDraftLine{Saved: own.SavedUnix.AsTime(), Changes: len(own.Changes)}
	}
	tasks, err := anorak_service.TaskDrafts(ctx, repo, 0)
	if err != nil {
		ctx.ServerError("TaskDrafts", err)
		return false
	}
	var lines []*fleetDraftLine
	for _, t := range tasks {
		if len(lines) == maxFleetTaskDraftLines {
			break
		}
		d, err := anorak_service.FleetDraftAt(ctx, repo, t.Branch)
		if err != nil {
			ctx.ServerError("FleetDraftAt", err)
			return false
		}
		if len(d.Changes) > 0 {
			lines = append(lines, &fleetDraftLine{Agent: anorak_service.TaskAgentName(t.Task), Title: t.Task.Title, Link: fleetTaskDraftLink(t.Branch)})
		}
	}
	ctx.Data["FleetTaskDraftLines"] = lines
	return true
}
