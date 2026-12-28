// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/services/context"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// PanelCounts are the numbers in the navbar's admin panel (templates/base/admin_panel.tmpl); -1 is unknown.
type PanelCounts struct {
	SelfCheck int   `json:"selfCheck"`
	Queued    int64 `json:"queued"`
	Notices   int64 `json:"notices"`
	Users     int64 `json:"users"`
	Orgs      int64 `json:"orgs"`
	Runners   int64 `json:"runners"`

	Release *PanelRelease `json:"release"` // the panel's box, null without a newer release
}

// PanelRelease is the newer release the panel's box offers, as plain text the script puts in as text.
type PanelRelease struct {
	Version string `json:"version"`
	Running string `json:"running"`
	Notes   string `json:"notes"`
	How     string `json:"how"` // button, token or command (upgradeHow)
}

// Panel answers the admin panel's numbers, asked for each time it opens.
func Panel(ctx *context.Context) {
	if ctx.Doer == nil || !ctx.Doer.IsAdmin {
		ctx.NotFound(nil)
		return
	}
	count := func(name string) func(int64, error) int64 {
		return func(n int64, err error) int64 {
			if err != nil {
				log.Error("admin panel %s: %v", name, err)
				return -1
			}
			return n
		}
	}
	users := func(t user_model.UserType) (int64, error) {
		return db.GetEngine(ctx).Where(builder.Eq{"type": t}).Count(new(user_model.User))
	}
	counts := PanelCounts{SelfCheck: selfCheckProblems(), Queued: -1, Runners: -1}
	counts.Notices = count("notices")(db.GetEngine(ctx).Count(new(system_model.Notice)))
	counts.Users = count("users")(users(user_model.UserTypeIndividual))
	counts.Orgs = count("orgs")(users(user_model.UserTypeOrganization))
	if ctx.Data["EnableActions"] == true {
		counts.Queued = count("queued")(actions_model.CountJobQueueJobs(ctx, actions_model.JobQueueOptions{Status: actions_model.StatusWaiting}))
		counts.Runners = count("runners")(db.Count[actions_model.ActionRunner](ctx, actions_model.FindRunnerOptions{IsOnline: optional.Some(true)}))
	}
	if rel := cron.OfferFor(ctx, ctx.Doer); rel != nil {
		counts.Release = &PanelRelease{Version: rel.Version, Running: setting.AppVer, Notes: rel.Notes, How: upgradeHow()}
		if site := ctx.Req.Header.Get("Sec-Fetch-Site"); site != "cross-site" && site != "same-site" { // not a link from elsewhere
			if err := cron.MarkOfferSeen(ctx, ctx.Doer, rel); err != nil {
				log.Error("admin panel MarkOfferSeen: %v", err) // the dot comes back on the next page
			}
		}
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, counts)
}

// selfCheckProblems counts the warnings the Self Check page would show, or -1 when the database can't be checked.
func selfCheckProblems() int {
	n := len(setting.StartupProblems)
	if t := setting.Database.Type; t.IsMySQL() || t.IsMSSQL() { // the only ones it checks, and it reads every table first
		r, err := db.CheckCollationsDefaultEngine()
		if err != nil {
			log.Error("admin panel CheckCollationsDefaultEngine: %v", err)
			return -1
		}
		if !r.CollationEquals(r.DatabaseCollation, r.ExpectedCollation) {
			n++
		}
		if !r.IsCollationCaseSensitive(r.DatabaseCollation) {
			n++
		}
		if len(r.InconsistentCollationColumns) > 0 {
			n++
		}
	}
	if elapsed, err := cache.Test(); err != nil || elapsed > cache.SlowCacheThreshold {
		n++
	}
	return n
}
