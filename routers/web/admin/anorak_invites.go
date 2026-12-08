// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
)

const tplInvites templates.TplName = "admin/user/anorak_invites"

func invitesLink() string { return setting.AppSubURL + "/-/admin/users/invites" }

// renderInvites shows the invites, and a new one's link once: only its hash is kept
func renderInvites(ctx *context.Context, newLink string) {
	ctx.Data["Title"] = ctx.Tr("admin.invites")
	ctx.Data["PageIsAdminUsers"] = true
	invites, err := anorak_model.ListInvites(ctx)
	if err != nil {
		ctx.ServerError("ListInvites", err)
		return
	}
	ids := make(container.Set[int64])
	for _, i := range invites {
		ids.Add(i.CreatorID)
		if i.UsedByID != 0 {
			ids.Add(i.UsedByID)
		}
	}
	users, err := user_model.GetUsersMapByIDs(ctx, ids.Values())
	if err != nil {
		ctx.ServerError("GetUsersMapByIDs", err)
		return
	}
	ctx.Data["Invites"] = invites
	ctx.Data["InviteUsers"] = users
	if newLink != "" {
		ctx.Resp.Header().Set("Cache-Control", "no-store")
	}
	ctx.Data["NewInviteLink"] = newLink
	ctx.HTML(http.StatusOK, tplInvites)
}

// Invites lists the invite links and makes new ones
func Invites(ctx *context.Context) {
	renderInvites(ctx, "")
}

// InviteNewPost makes an invite link
func InviteNewPost(ctx *context.Context) {
	form := web.GetForm[*forms.AnorakInviteForm](ctx)
	if ctx.HasError() {
		ctx.Flash.Error(ctx.GetErrMsg(), true)
		renderInvites(ctx, "")
		return
	}
	email := strings.TrimSpace(form.Email)
	if email != "" {
		if err := user_model.ValidateEmail(email); err != nil {
			ctx.Flash.Error(ctx.Tr("form.email_invalid"), true)
			renderInvites(ctx, "")
			return
		}
	}
	invite, token, err := anorak_model.CreateInvite(ctx, ctx.Doer.ID, email, form.Days)
	if err != nil {
		ctx.ServerError("CreateInvite", err)
		return
	}
	log.Info("invite %d made by %s", invite.ID, ctx.Doer.Name)
	renderInvites(ctx, setting.AppURL+"user/invite/"+token)
}

// InviteRevokePost ends an invite nobody has used
func InviteRevokePost(ctx *context.Context) {
	revoked, err := anorak_model.RevokeInvite(ctx, ctx.PathParamInt64("id"))
	if err != nil {
		ctx.ServerError("RevokeInvite", err)
		return
	}
	if revoked {
		log.Info("invite %d revoked by %s", ctx.PathParamInt64("id"), ctx.Doer.Name)
		ctx.Flash.Success(ctx.Tr("admin.invites.revoked"))
	} else {
		ctx.Flash.Error(ctx.Tr("admin.invites.not_open"))
	}
	ctx.JSONRedirect(invitesLink())
}
