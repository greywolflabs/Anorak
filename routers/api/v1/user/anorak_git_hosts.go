// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"time"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func toAPIGitHost(h *anorak_service.GitHost) *api.GitHost {
	at := func(ts timeutil.TimeStamp) *time.Time {
		if ts == 0 {
			return nil
		}
		t := ts.AsTime()
		return &t
	}
	return &api.GitHost{
		Host: h.Host, Name: h.Name, BaseURL: h.BaseURL, Address: h.Address, Available: h.Available, SignedIn: h.SignedIn, Kind: h.Kind, TokenHint: h.TokenHint,
		Login: h.Login, Missing: h.Missing, ExpiresAt: at(h.ExpiresAt), CheckedAt: at(h.CheckedAt), CheckError: h.CheckError,
	}
}

func writeGitHostError(ctx *context.APIContext, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		ctx.APIErrorInternal(err)
	}
}

func writeGitHost(ctx *context.APIContext, host, baseURL string) {
	h, err := anorak_service.GetGitHost(ctx, ctx.Doer, host, baseURL)
	if err != nil {
		writeGitHostError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIGitHost(h))
}

// ListGitHosts lists the Git hosts and your sign-ins to them
func ListGitHosts(ctx *context.APIContext) {
	// swagger:operation GET /user/git-hosts user userListGitHosts
	// ---
	// summary: List the Git hosts and your sign-ins to them
	// description: GitHub, GitLab (gitlab.com), each self-hosted GitLab you are signed in to (base_url), then
	//   Bitbucket. A sign-in shows its kind, login and the token's last four characters, never the token. Send
	//   upstream and Publish use it when a repository has no sign-in of its own.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/GitHostList"
	hosts, err := anorak_service.ListGitHosts(ctx, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	list := make([]*api.GitHost, 0, len(hosts))
	for _, h := range hosts {
		list = append(list, toAPIGitHost(h))
	}
	ctx.JSON(http.StatusOK, list)
}

// SignInGitHost signs you in to a Git host
func SignInGitHost(ctx *context.APIContext) {
	// swagger:operation POST /user/git-hosts user userSignInGitHost
	// ---
	// summary: Sign in to a Git host with a personal access token
	// description: Anorak checks the token with the host before keeping it, encrypted, and replaces any sign-in to the
	//   host before it. What the token can't do is listed in missing rather than refused. github, gitlab or
	//   bitbucket (an Atlassian API token with scopes). A self-hosted GitLab is named by base_url (https only), which must pass
	//   the server's [migrations] allow and block lists, else 422 not_allowed. An agent's own token can't sign in.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/GitHostSignInOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/GitHost"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "502":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"
	opt, ok := common.DecodeAgentBodyOf[api.GitHostSignInOption](ctx.Base, 4096)
	if !ok {
		return
	}
	if err := anorak_service.SetGitHostSignIn(ctx, ctx.Doer, opt.Host, opt.BaseURL, opt.Token); err != nil {
		writeGitHostError(ctx, err)
		return
	}
	base, _ := anorak_service.GitHostBaseURL(opt.Host, opt.BaseURL) // it was taken
	writeGitHost(ctx, opt.Host, base)
}

// CheckGitHost checks your sign-in to a Git host again
func CheckGitHost(ctx *context.APIContext) {
	// swagger:operation POST /user/git-hosts/{host}/check user userCheckGitHost
	// ---
	// summary: Check your sign-in to a Git host again
	// description: The host refusing the token answers 422 token_refused and is kept as check_error; a host that
	//   doesn't answer answers 502, and its rate limit 503 rate_limited, changing nothing. A sign-in replaced while it
	//   was checked answers 409 changed.
	// produces:
	// - application/json
	// parameters:
	// - name: host
	//   in: path
	//   description: github, gitlab or bitbucket
	//   type: string
	//   required: true
	// - name: base_url
	//   in: query
	//   description: a self-hosted GitLab's address, as listed; empty for github.com and gitlab.com
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/GitHost"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "502":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"
	host := ctx.PathParam("host")
	if err := anorak_service.CheckGitHostSignIn(ctx, ctx.Doer, host, ctx.FormTrim("base_url")); err != nil {
		writeGitHostError(ctx, err)
		return
	}
	base, _ := anorak_service.GitHostBaseURL(host, ctx.FormTrim("base_url")) // it was found
	writeGitHost(ctx, host, base)
}

// SignOutGitHost forgets your sign-in to a Git host
func SignOutGitHost(ctx *context.APIContext) {
	// swagger:operation DELETE /user/git-hosts/{host} user userSignOutGitHost
	// ---
	// summary: Forget your sign-in to a Git host
	// parameters:
	// - name: host
	//   in: path
	//   description: github, gitlab or bitbucket
	//   type: string
	//   required: true
	// - name: base_url
	//   in: query
	//   description: a self-hosted GitLab's address, as listed; empty for github.com and gitlab.com
	//   type: string
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.RemoveGitHostSignIn(ctx, ctx.Doer, ctx.PathParam("host"), ctx.FormTrim("base_url")); err != nil {
		writeGitHostError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
