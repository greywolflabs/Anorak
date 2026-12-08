// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package auth

import (
	gocontext "context"
	"errors"
	"net"
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/services/context"
	"gitea.dev/services/forms"
)

const tplInvite templates.TplName = "user/auth/anorak_invite"

// unknown tokens one address may try in inviteTriesTTL seconds
const (
	inviteTriesMax = 20
	inviteTriesTTL = 10 * 60
)

var errInviteGone = errors.New("the invite was used, revoked or expired meanwhile")

// inviteTooManyTries counts an unknown link from this address and tells whether it tried too many; a valid link is
// never held up by it, and the wait isn't extended once the limit is reached
func inviteTooManyTries(ctx *context.Context) bool {
	host, _, err := net.SplitHostPort(ctx.RemoteAddr())
	if err != nil {
		host = ctx.RemoteAddr()
	}
	key := "anorak_invite_tries_" + host
	got, _ := ctx.Cache.Get(key)
	tries, _ := strconv.Atoi(got)
	if tries >= inviteTriesMax {
		return true
	}
	if err := ctx.Cache.Put(key, strconv.Itoa(tries+1), inviteTriesTTL); err != nil {
		log.Error("counting invite tries: %v", err)
	}
	return false
}

// openInvite is the open invite the link carries, or nil once it has rendered why there is none
func openInvite(ctx *context.Context) *anorak_model.Invite {
	ctx.Resp.Header().Set("Referrer-Policy", "no-referrer") // the link's token stays out of other sites' logs
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["Title"] = ctx.Tr("auth.invite_title")
	invite, err := anorak_model.GetInviteByToken(ctx, ctx.PathParam("token"))
	if errors.Is(err, util.ErrNotExist) {
		if inviteTooManyTries(ctx) {
			ctx.HTTPError(http.StatusTooManyRequests)
			return nil
		}
		ctx.Data["InviteProblem"] = ctx.Tr("auth.invite_unknown")
		ctx.HTML(http.StatusNotFound, tplInvite)
		return nil
	}
	if err != nil {
		ctx.ServerError("GetInviteByToken", err)
		return nil
	}
	if state := invite.State(); state != anorak_model.InviteOpen {
		ctx.Data["InviteProblem"] = ctx.Tr("auth.invite_" + state)
		ctx.HTML(http.StatusGone, tplInvite)
		return nil
	}
	ctx.Data["InviteEmail"] = invite.Email
	return invite
}

// Invite shows the form that makes an account from an invite link
func Invite(ctx *context.Context) {
	invite := openInvite(ctx)
	if invite == nil {
		return
	}
	if invite.Email != "" {
		name, err := user_model.SuggestFreeUsername(ctx, invite.Email)
		if err != nil {
			ctx.ServerError("SuggestFreeUsername", err)
			return
		}
		ctx.Data["user_name"] = name
	}
	ctx.HTML(http.StatusOK, tplInvite)
}

// InvitePost makes the account and signs it in. Claiming the invite and making the account are one transaction, so
// a link makes one account and a failed one leaves the link usable.
func InvitePost(ctx *context.Context) {
	invite := openInvite(ctx)
	if invite == nil {
		return
	}
	form := web.GetForm[*forms.AnorakJoinForm](ctx)
	if invite.Email != "" {
		form.Email = invite.Email
	}
	if ctx.HasError() {
		ctx.HTML(http.StatusOK, tplInvite)
		return
	}
	if form.Email == "" {
		ctx.Data["Err_Email"] = true
		ctx.RenderWithErrDeprecated(ctx.Tr("form.email_invalid"), tplInvite, form)
		return
	}
	if !user_model.IsEmailDomainAllowed(form.Email) {
		ctx.Data["Err_Email"] = true
		ctx.RenderWithErrDeprecated(ctx.Tr("auth.email_domain_blacklisted"), tplInvite, form)
		return
	}
	if form.UserName == "" {
		name, err := user_model.SuggestFreeUsername(ctx, form.Email)
		if err != nil {
			ctx.ServerError("SuggestFreeUsername", err)
			return
		}
		if name == "" {
			ctx.Data["Err_UserName"] = true
			ctx.RenderWithErrDeprecated(ctx.Tr("auth.invite_username_needed"), tplInvite, form)
			return
		}
		form.UserName = name
	}
	if !checkNewPassword(ctx, tplInvite, form, form.Password, form.Retype) {
		return
	}

	u := &user_model.User{Name: form.UserName, Email: form.Email, Passwd: form.Password}
	meta := &user_model.Meta{InitialIP: ctx.RemoteAddr(), InitialUserAgent: ctx.Req.UserAgent()}
	err := db.WithTx(ctx, func(ctx gocontext.Context) error {
		claimed, err := anorak_model.ClaimInvite(ctx, invite.ID)
		if err != nil {
			return err
		}
		if !claimed {
			return errInviteGone
		}
		if err := user_model.CreateUser(ctx, u, meta, &user_model.CreateUserOverwriteOptions{IsActive: optional.Some(true)}); err != nil {
			return err
		}
		return anorak_model.SetInviteUsedBy(ctx, invite.ID, u.ID)
	})
	switch {
	case errors.Is(err, errInviteGone):
		ctx.Data["InviteProblem"] = ctx.Tr("auth.invite_used")
		ctx.HTML(http.StatusGone, tplInvite)
		return
	case err != nil:
		renderCreateUserError(ctx, tplInvite, form, err)
		return
	}
	log.Info("invite %d made the account %s", invite.ID, u.Name)
	if !handleUserCreated(ctx, u, nil) {
		return
	}
	ctx.Flash.Success(ctx.Tr("auth.sign_up_successful"))
	handleSignIn(ctx, u, false)
}
