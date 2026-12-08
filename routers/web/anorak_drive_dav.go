// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package web

import (
	"net/http"
	"net/url"
	"strings"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/setting"
	"gitea.dev/services/anorak/drivedav"
	"gitea.dev/services/context"

	"github.com/go-chi/chi/v5"
)

// The Drive as a network drive over WebDAV (issue 643,
// docs/anorak/design.md "WebDAV mount").

func init() {
	for _, method := range []string{"PROPFIND", "PROPPATCH", "MKCOL", "COPY", "MOVE", "LOCK", "UNLOCK"} {
		chi.RegisterMethod(method) // before any route is built, as chi refuses methods it doesn't know
	}
}

const driveDAVMethods = "OPTIONS,GET,HEAD,POST,PUT,DELETE,PROPFIND,PROPPATCH,MKCOL,COPY,MOVE,LOCK,UNLOCK"

// driveDAVPlainHTTP lets the mount take a password over plain http, as git over HTTP does (TJ question 4).
var driveDAVPlainHTTP = true

// DriveDAV serves the mount. Only the password or token a mount program sends signs in, never the website's cookie
// (TJ question 3), and a write a browser marks as coming from another site is refused.
func DriveDAV(ctx *context.Context) {
	if !setting.AnorakDocs.WebDAV {
		http.NotFound(ctx.Resp, ctx.Req)
		return
	}
	if !driveDAVPlainHTTP && !strings.HasPrefix(setting.AppURL, "https://") {
		http.Error(ctx.Resp, "The Drive mounts over HTTPS only", http.StatusForbidden)
		return
	}
	doer := ctx.Doer
	if doer == nil || !ctx.IsBasicAuth || !doer.IsIndividual() || !doer.IsActive || doer.ProhibitLogin {
		ctx.Resp.Header().Set("WWW-Authenticate", `Basic realm="Anorak"`)
		http.Error(ctx.Resp, "Unauthorized", http.StatusUnauthorized)
		return
	}
	scope, isToken := ctx.Data["ApiTokenScope"].(auth_model.AccessTokenScope)
	if !isToken {
		if _, err := auth_model.GetTwoFactorByUID(ctx, doer.ID); err == nil {
			ctx.Resp.Header().Set("WWW-Authenticate", `Basic realm="Anorak"`)
			http.Error(ctx.Resp, "Users with two-factor authentication enabled mount the Drive with a personal access token, not their password", http.StatusUnauthorized)
			return
		} else if !auth_model.IsErrTwoFactorNotEnrolled(err) {
			ctx.ServerError("GetTwoFactorByUID", err)
			return
		}
	}
	if driveDAVCrossSite(ctx.Req) {
		http.Error(ctx.Resp, "Forbidden", http.StatusForbidden)
		return
	}
	a := drivedav.Access{Doer: doer, Write: true, MyDrive: true, RepoDenied: context.PublicOnlyTokenDeniedRepo, Prefix: setting.AppSubURL + "/-/drive"}
	if isToken {
		read, err := scope.HasAnyScope(auth_model.GetRequiredScopes(auth_model.Read, auth_model.AccessTokenScopeCategoryRepository)...)
		if err != nil {
			ctx.ServerError("HasAnyScope", err)
			return
		}
		if !read {
			http.Error(ctx.Resp, "The token needs the repository permission", http.StatusForbidden)
			return
		}
		if a.Write, err = scope.HasAnyScope(auth_model.GetRequiredScopes(auth_model.Write, auth_model.AccessTokenScopeCategoryRepository)...); err != nil {
			ctx.ServerError("HasAnyScope", err)
			return
		}
		if a.PublicOnly, err = scope.PublicOnly(); err != nil {
			ctx.ServerError("PublicOnly", err)
			return
		}
		a.MyDrive = !a.PublicOnly // the repository permission opens the person's own Drive too (TJ question 1)
	}
	req := ctx.Req
	if setting.AppSubURL != "" { // so x/net's hrefs and Destination paths carry it, as clients see them
		req = req.Clone(req.Context())
		req.URL.Path, req.URL.RawPath = setting.AppSubURL+req.URL.Path, ""
	}
	drivedav.Serve(ctx.Resp, req, a)
}

// driveDAVCrossSite reports a change a browser marks as sent from another site. Mount programs send neither header.
func driveDAVCrossSite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, "PROPFIND":
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "cross-site", "same-site":
		return true
	case "same-origin", "none":
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err != nil || u.Host != r.Host
}

// driveDAVParent answers Windows' probes of the folders above the mount.
func driveDAVParent(next string) func(ctx *context.Context) {
	return func(ctx *context.Context) {
		if !setting.AnorakDocs.WebDAV {
			http.Error(ctx.Resp, "Method Not Allowed", http.StatusMethodNotAllowed)
			return
		}
		drivedav.ServeParent(ctx.Resp, ctx.Req, setting.AppSubURL+strings.TrimSuffix(ctx.Req.URL.Path, "/")+"/", next)
	}
}
