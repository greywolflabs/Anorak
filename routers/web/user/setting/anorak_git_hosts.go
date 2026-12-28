// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Settings → Git hosts: the signed-in person's own sign-ins to
// GitHub, GitLab, also self-hosted, and Bitbucket
//.

const tplSettingsGitHosts templates.TplName = "user/settings/git_hosts"

func gitHostsLink() string { return setting.AppSubURL + "/user/settings/git-hosts" }

// gitHostExpiresSoon is how close to its expiry a token's date shows.
const gitHostExpiresSoon = 14 * 24 * time.Hour

// GitHosts shows the person's Git hosts.
func GitHosts(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("agents.git_hosts.title")
	ctx.Data["PageIsSettingsGitHosts"] = true
	hosts, err := anorak_service.ListGitHosts(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("ListGitHosts", err)
		return
	}
	if raw := ctx.FormString("gitlab"); raw != "" { // Add a self-hosted GitLab: its sign-in shows, nothing is kept yet
		base, err := anorak_service.GitLabAddress(raw, ctx.Doer)
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.Data["GitLabAddError"], ctx.Data["GitLabAddValue"] = ae.Msg, raw
		} else if err != nil {
			ctx.ServerError("GitLabAddress", err)
			return
		} else if !slices.ContainsFunc(hosts, func(h *anorak_service.GitHost) bool {
			return h.Host == anorak_service.GitHostGitLab && h.BaseURL == base
		}) {
			i := slices.IndexFunc(hosts, func(h *anorak_service.GitHost) bool { return h.Host == anorak_service.GitHostBitbucket })
			hosts = slices.Insert(hosts, i, anorak_service.PendingGitLab(base))
		}
	}
	ctx.Data["GitHosts"] = hosts
	ctx.Data["GitHostsLink"] = gitHostsLink()
	ctx.Data["GitHubClassicURL"], ctx.Data["GitHubFineGrainedURL"] = anorak_service.GitHubTokenLinks()
	ctx.Data["GitHostExpiresBy"] = timeutil.TimeStamp(time.Now().Add(gitHostExpiresSoon).Unix())
	ctx.HTML(http.StatusOK, tplSettingsGitHosts)
}

// gitHostDone answers a Git hosts form: the refusal as a flash, else success, then the page again.
func gitHostDone(ctx *context.Context, err error, success string) {
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.Flash.Error(ae.Msg)
	} else if err != nil {
		ctx.ServerError("GitHost", err)
		return
	} else {
		ctx.Flash.Success(success)
	}
	ctx.JSONRedirect(gitHostsLink())
}

// GitHostSignInPost checks a token with the host and keeps it; a refused first sign-in to a self-hosted GitLab keeps
// its address on the page, so the next token goes there.
func GitHostSignInPost(ctx *context.Context) {
	host := ctx.PathParam("host")
	token := strings.TrimSpace(ctx.FormString("token"))
	err := anorak_service.SetGitHostSignIn(ctx, ctx.Doer, host, ctx.FormString("base_url"), token)
	base, baseErr := anorak_service.GitHostBaseURL(host, ctx.FormString("base_url")) // only an address Anorak takes goes in the page's
	if ae, refused := errors.AsType[*anorak_service.AgentError](err); refused && baseErr == nil && base != "" &&
		(token == "" || !strings.Contains(strings.ToLower(base), strings.ToLower(token))) {
		ctx.Flash.Error(ae.Msg)
		ctx.JSONRedirect(gitHostsLink() + "?gitlab=" + url.QueryEscape(base))
		return
	}
	gitHostDone(ctx, err, ctx.Locale.TrString("agents.git_hosts.saved"))
}

// GitHostCheckPost checks the kept token with the host again.
func GitHostCheckPost(ctx *context.Context) {
	err := anorak_service.CheckGitHostSignIn(ctx, ctx.Doer, ctx.PathParam("host"), ctx.FormString("base_url"))
	gitHostDone(ctx, err, ctx.Locale.TrString("agents.git_hosts.checked_ok"))
}

// GitHostDeletePost forgets the sign-in.
func GitHostDeletePost(ctx *context.Context) {
	err := anorak_service.RemoveGitHostSignIn(ctx, ctx.Doer, ctx.PathParam("host"), ctx.FormString("base_url"))
	gitHostDone(ctx, err, ctx.Locale.TrString("agents.git_hosts.removed"))
}
