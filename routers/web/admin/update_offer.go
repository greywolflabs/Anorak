// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"
	"time"

	"gitea.dev/modules/setting"
	"gitea.dev/services/context"
	"gitea.dev/services/cron"
	"gitea.dev/services/upgrade"
)

// UpdateOfferCard is the admin dashboard's card for a newer release (templates/admin/update_offer.tmpl).
type UpdateOfferCard struct {
	Version    string
	Running    string
	Released   time.Time // zero when the release names no date
	Notes      string
	Highlights []string
	How        string // upgradeHow: the button, or the command to copy
}

// upgradeHow is rule 4: the Upgrade button where the helper can upgrade this server, the command with the token file
// for an install from a private repository, the plain command everywhere else.
func upgradeHow() string {
	switch {
	case upgrade.ButtonWorks():
		return "button"
	case upgrade.Source() == upgrade.SourceToken:
		return "token"
	}
	return "command"
}

func prepareUpdateOffer(ctx *context.Context) {
	rel := cron.OfferCard(ctx, ctx.Doer)
	if rel == nil {
		return
	}
	card := &UpdateOfferCard{Version: rel.Version, Running: setting.AppVer, Notes: rel.Notes, Highlights: rel.Highlights, How: upgradeHow()}
	if d, err := time.ParseInLocation(time.DateOnly, rel.Date, setting.DefaultUILocation); err == nil {
		card.Released = d
	}
	ctx.Data["UpdateOffer"] = card
}

// UpdateLater puts the dashboard's card off for this admin until a release newer than the one it showed; the
// empty answer takes the card off the page.
func UpdateLater(ctx *context.Context) {
	ok, err := cron.PutOfferOff(ctx, ctx.Doer, ctx.FormString("version"))
	if err != nil {
		ctx.ServerError("PutOfferOff", err)
		return
	}
	if !ok {
		ctx.JSONError(ctx.Tr("admin.update.later_gone"))
		return
	}
	ctx.Resp.Header().Set("Content-Type", "text/html; charset=utf-8")
	ctx.Resp.WriteHeader(http.StatusOK)
}
