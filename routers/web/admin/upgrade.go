// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/services/context"
	"gitea.dev/services/cron"
	"gitea.dev/services/upgrade"
)

const (
	tplUpgrade         templates.TplName = "admin/upgrade"
	tplUpgradeQuestion templates.TplName = "admin/upgrade_question"
	tplUpgradeMessage  templates.TplName = "admin/upgrade_message"
	tplUpgradeLog      templates.TplName = "admin/upgrade_log"
)

// UpgradeQuestion is the are-you-sure question (frame 3, rule 7) for the version the admin was shown, drawn into the
// dialog each time it opens.
func UpgradeQuestion(ctx *context.Context) {
	version := ctx.FormString("version")
	if !upgrade.Allowed(ctx, cron.OfferFor(ctx, ctx.Doer), version) {
		ctx.JSONError(ctx.Tr("admin.upgrade.not_offered"))
		return
	}
	turns, err := upgrade.TurnsStopped(ctx)
	if err != nil {
		log.Error("upgrade question: count the turns: %v", err)
		turns = -1
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		ctx.ServerError("GetAgentInstance", err)
		return
	}
	ctx.Data["Version"] = version
	ctx.Data["Turns"] = turns
	ctx.Data["Multi"] = instance.Multi()
	ctx.Data["DrainMinutes"] = upgrade.DrainMinutes
	ctx.HTML(http.StatusOK, tplUpgradeQuestion)
}

// UpgradeStart writes the request for the version the admin was shown (rule 6); the admin group's sign-in, site
// admin and cross-origin checks come first.
func UpgradeStart(ctx *context.Context) {
	err := upgrade.Ask(ctx, ctx.Doer, cron.OfferFor(ctx, ctx.Doer), ctx.FormString("version"))
	switch {
	case err == nil, errors.Is(err, upgrade.ErrUnderway):
		ctx.JSONRedirect(setting.AppSubURL + "/-/admin/update")
	case errors.Is(err, upgrade.ErrNotOffered):
		ctx.JSONError(ctx.Tr("admin.upgrade.not_offered"))
	case errors.Is(err, upgrade.ErrNoButton):
		ctx.JSONError(ctx.Tr("admin.upgrade.no_button"))
	default:
		log.Error("upgrade: ask: %v", err)
		ctx.JSONError(ctx.Tr("admin.upgrade.ask_failed"))
	}
}

// UpgradeWithdraw takes back a request the helper hasn't taken.
func UpgradeWithdraw(ctx *context.Context) {
	if err := upgrade.Withdraw(ctx); err != nil && !errors.Is(err, upgrade.ErrTaken) {
		log.Error("upgrade: withdraw: %v", err)
		ctx.JSONError(ctx.Tr("admin.upgrade.withdraw_failed"))
		return
	}
	ctx.JSONRedirect(setting.AppSubURL + "/-/admin/update") // a taken request shows as running there
}

// Upgrade is the progress page (frame 4), which follows the ask through the restart.
func Upgrade(ctx *context.Context) {
	p := upgrade.Current(ctx)
	ctx.Data["Title"] = ctx.Tr("admin.upgrade.page_title")
	ctx.Data["PageIsAdminUpgrade"] = true
	ctx.Data["Progress"] = p
	if p.Ask != nil {
		ctx.Data["Version"] = p.Ask.Version
		ctx.Data["Multi"] = upgradeMulti(ctx)
	}
	ctx.HTML(http.StatusOK, tplUpgrade)
}

func upgradeMulti(ctx *context.Context) bool {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		log.Error("upgrade: GetAgentInstance: %v", err)
		return false
	}
	return instance.Multi()
}

// UpgradeStatusJSON is what the progress page polls: the steps reached, and once there is something to say, the
// message drawn on the server.
type UpgradeStatusJSON struct {
	State   string   `json:"state"`
	Version string   `json:"version"`
	Outcome string   `json:"outcome"`
	Steps   []string `json:"steps"`
	HTML    string   `json:"html"`
}

// UpgradeStatus answers the progress page; an ended result counts as seen by this admin.
func UpgradeStatus(ctx *context.Context) {
	p := upgrade.Current(ctx)
	out := UpgradeStatusJSON{State: p.State, Steps: p.Steps}
	if out.Steps == nil {
		out.Steps = []string{}
	}
	if p.Ask != nil {
		out.Version = p.Ask.Version
	}
	if p.Result != nil {
		out.Outcome = p.Result.Outcome
	}
	if p.State != upgrade.StateWaiting && p.State != upgrade.StateRunning {
		data := map[string]any{"Progress": p}
		if p.State == upgrade.StateEnded {
			if err := upgrade.Keep(ctx, p.Result); err != nil {
				log.Error("upgrade: %v", err)
			}
			if unseen, err := upgrade.Unseen(ctx, ctx.Doer); err != nil {
				log.Error("upgrade: %v", err)
			} else if len(unseen) == 0 || unseen[0].ID >= p.Result.ID { // older ones show on the next page
				upgrade.MarkSeen(ctx, ctx.Doer, p.Result.ID)
			}
			data["Result"] = upgrade.ViewOf(ctx, *p.Result)
		}
		html, err := ctx.RenderToHTML(tplUpgradeMessage, data)
		if err != nil {
			ctx.ServerError("RenderToHTML", err)
			return
		}
		out.HTML = string(html)
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, out)
}

// UpgradeLog shows the helper's log, "Show what happened".
func UpgradeLog(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("admin.upgrade.log_title")
	ctx.Data["PageIsAdminDashboard"] = true
	ctx.Data["Log"] = upgrade.ReadLog()
	if r := upgrade.ReadStatus().Result; r != nil {
		ctx.Data["Result"] = upgrade.ViewOf(ctx, *r)
	}
	ctx.HTML(http.StatusOK, tplUpgradeLog)
}
