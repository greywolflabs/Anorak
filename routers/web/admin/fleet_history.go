// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strconv"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplFleetHistory templates.TplName = "admin/fleet_history"

const fleetHistoryLink = "/-/admin/actions/fleet/history"

// fleetHistoryTexts are History's Restore texts, each actions.fleet.editor.<name>, for the Promote dialog
var fleetHistoryTexts = []string{
	"promote_title", "promote_note", "new_tag", "deleted_file", "binary", "too_many", "capacity_ok", "limits_ok",
	"review_one", "review_many", "review_none", "becomes", "restore_hint", "cancel", "promoting", "promote_go",
	"promote_here", "promote_ask", "restore_title", "restore_moved",
}

type fleetVersionRow struct {
	*anorak_service.Version
	Live       bool
	CanRestore bool
}

type fleetRestoreWaiting struct {
	Number int64
	Title  string
	URL    string
}

// FleetHistory lists the fleet's versions, newest first, with Restore on each that had a fleet and Clone
func FleetHistory(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("actions.fleet.history.title")
	ctx.Data["PageIsAdminFleet"] = true
	ctx.Data["PageIsAdminFleetHistory"] = true
	repo, gone, err := anorak_service.FleetRepo(ctx)
	if err != nil {
		ctx.ServerError("FleetRepo", err)
		return
	}
	if !setFleetHeader(ctx, repo, gone) {
		return
	}
	if repo == nil || gone || repo.IsEmpty {
		ctx.HTML(http.StatusOK, tplFleetHistory)
		return
	}
	page := max(ctx.FormInt("page"), 1)
	versions, total, err := anorak_service.ListVersions(ctx, repo, "", page)
	if err != nil {
		ctx.ServerError("ListVersions", err)
		return
	}
	production, err := git.GetBranchCommitID(ctx, repo, repo.DefaultBranch)
	if err != nil {
		ctx.ServerError("GetBranchCommitID", err)
		return
	}
	commits := make([]string, 0, len(versions))
	for _, v := range versions {
		commits = append(commits, v.Commit)
	}
	withRunners, err := anorak_service.FleetVersionsWithRunners(ctx, repo, commits)
	if err != nil {
		ctx.ServerError("FleetVersionsWithRunners", err)
		return
	}
	waiting, err := setFleetRestoreWaiting(ctx, repo)
	if err != nil {
		ctx.ServerError("RestorePull", err)
		return
	}
	rows := make([]*fleetVersionRow, 0, len(versions))
	for _, v := range versions {
		live := v.Commit == production
		rows = append(rows, &fleetVersionRow{Version: v, Live: live, CanRestore: !live && !waiting && withRunners[v.Commit]})
	}
	ctx.Data["FleetVersions"] = rows
	texts := make(map[string]string, len(fleetHistoryTexts))
	for _, name := range fleetHistoryTexts {
		texts[name] = ctx.Locale.TrString("actions.fleet.editor." + name)
	}
	data, err := json.Marshal(map[string]any{"restore_link": setting.AppSubURL + "/-/admin/actions/fleet/restore", "texts": texts})
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	ctx.Data["FleetRestore"] = string(data)
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(int64(total)).PerPageLimit(anorak_service.VersionsPageSize).CurPage(page).Build()
	ctx.HTML(http.StatusOK, tplFleetHistory)
}

func setFleetRestoreWaiting(ctx *context.Context, repo *repo_model.Repository) (bool, error) {
	pr, has, err := anorak_service.RestorePull(ctx, repo, ctx.Doer.ID)
	if err != nil || !has {
		return false, err
	}
	ctx.Data["FleetRestoreWaiting"] = &fleetRestoreWaiting{Number: pr.Index, Title: pr.Issue.Title, URL: repo.Link() + "/pulls/" + strconv.FormatInt(pr.Index, 10)}
	return true, nil
}

// FleetRestoreCheck answers what the Promote dialog shows for a Restore of one of the fleet's versions
func FleetRestoreCheck(ctx *context.Context) {
	c, err := anorak_service.CheckFleetRestore(ctx, ctx.Doer, ctx.FormString("commit"))
	answerFleetDraft(ctx, c, err)
}

// FleetRestorePost puts runners/ back as it was in a version, as its dialog showed it; the outcome shows on the Status
// tab, or on History while it waits for a review
func FleetRestorePost(ctx *context.Context) {
	var req struct {
		Commit    string   `json:"commit"`
		Base      string   `json:"base"`
		Note      string   `json:"note"`
		Confirm   []string `json:"confirm"`
		Reviewers []int64  `json:"reviewers"`
		Teams     []int64  `json:"teams"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil || req.Commit == "" || req.Base == "" {
		ctx.JSONError("say which version to restore")
		return
	}
	out, err := anorak_service.RestoreFleet(ctx, &anorak_service.FleetRestoreInput{
		Doer: ctx.Doer, Commit: req.Commit, Base: req.Base, Note: req.Note, Confirmed: fleetConfirmedOf(req.Confirm), Reviewers: req.Reviewers, Teams: req.Teams,
	})
	if err != nil {
		answerFleetDraft(ctx, nil, err)
		return
	}
	if ok, msg := promoteFlash(ctx, out); ok {
		ctx.Flash.Success(msg)
	} else {
		ctx.Flash.Warning(msg)
	}
	ctx.JSONRedirect(setting.AppSubURL + util.Iif(out.Waiting, fleetHistoryLink, "/-/admin/actions/fleet"))
}

// FleetRestoreTakeBackPost closes the doer's Restore waiting for review
func FleetRestoreTakeBackPost(ctx *context.Context) {
	repo, gone, err := anorak_service.FleetRepo(ctx)
	if err == nil && (repo == nil || gone) {
		err = util.ErrNotExist
	}
	if err == nil {
		err = anorak_service.TakeBackRestore(ctx, ctx.Doer, repo)
	}
	switch {
	case errors.Is(err, util.ErrNotExist):
		ctx.Flash.Warning(ctx.Tr("actions.fleet.history.take_back_gone"))
	case err != nil:
		ctx.ServerError("TakeBackRestore", err)
		return
	default:
		ctx.Flash.Success(ctx.Tr("actions.fleet.history.taken_back"))
	}
	ctx.Redirect(setting.AppSubURL + fleetHistoryLink)
}
