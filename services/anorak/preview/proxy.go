// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"html/template"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
)

// cookieName is the preview's cookie for a run's port, a frame's or a tab's.
func cookieName(a *address, tab bool) string {
	sum := sha256.Sum256([]byte(a.key()))
	name := cookiePrefix + hex.EncodeToString(sum[:8])
	if tab {
		name += "_t"
	}
	return name
}

// splitPass splits a pass or a cookie into its ID and secret.
func splitPass(v string) (id, secret string, ok bool) {
	id, secret, ok = strings.Cut(v, ".")
	return id, secret, ok && len(id) == 32 && len(secret) == 64 && isHex(id) && isHex(secret)
}

func isHex(s string) bool {
	_, err := hex.DecodeString(s)
	return err == nil
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// sameOrigin reports whether an Origin header names the address.
func (a *address) sameOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == appURL().Scheme && u.Path == "" && u.User == nil && sameHostPort(u.Host, a.host(), u.Scheme)
}

func isUpgrade(r *http.Request) bool {
	for _, v := range r.Header.Values("Connection") {
		for t := range strings.SplitSeq(v, ",") {
			if strings.EqualFold(strings.TrimSpace(t), "upgrade") {
				return true
			}
		}
	}
	return false
}

// serve answers a request to a preview address: only its own pages talk to it, with the driver's cookie, checked
// again, and everything else goes to the app.
func serve(w http.ResponseWriter, r *http.Request, s *served) {
	a := s.addr
	if !a.ownHost(r) {
		http.Error(w, "Misdirected Request", http.StatusMisdirectedRequest) // no DNS rebinding through the listener
		return
	}
	ctx := r.Context()
	if r.URL.Path == enterPath {
		enter(w, r, a)
		return
	}
	if r.URL.Path == helperPath {
		serveHelper(w, r, a)
		return
	}
	if strings.HasPrefix(r.URL.Path, reservedPrefix) {
		http.NotFound(w, r)
		return
	}
	origins := r.Header.Values("Origin")
	switch site := r.Header.Get(secFetchSite); {
	case site == "same-site" || site == "cross-site", len(origins) > 1,
		isUpgrade(r) && (len(origins) == 0 || !a.sameOrigin(origins[0])),
		!safeMethod(r.Method) && (len(origins) == 0 || !a.sameOrigin(origins[0])), // browsers send Origin on these
		!DomainMode() && r.Header.Get(serviceWorker) == "script":
		refuseOrHide(w, r, a, CodeNotAllowed)
		return
	}
	value, code := requestCookie(r, a)
	if code != "" {
		refuseOrHide(w, r, a, code)
		return
	}
	id, _, _ := splitPass(value)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer open.add(&openConn{pass: id, addr: a.key(), cancel: cancel})() // before the check, so one failing meanwhile ends it
	if _, code := cookiePass(ctx, value, a); code != "" {
		refuseOrHide(w, r, a, code)
		return
	}
	noteLooked(ctx, a.appID)
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	}
	s.proxy.ServeHTTP(w, r.WithContext(ctx))
}

// refuseOrHide answers a code, or not found when previews are off.
func refuseOrHide(w http.ResponseWriter, r *http.Request, a *address, code string) {
	if on, err := SwitchedOn(r.Context(), a.repoID); err == nil && !on {
		http.NotFound(w, r)
		return
	}
	refuse(w, code, a.taskLink)
}

// requestCookie is the preview cookie a request carries for the address, a frame's or a tab's; one sent twice
// (another set beside it) refuses the request.
func requestCookie(r *http.Request, a *address) (string, string) {
	var found string
	for _, tab := range []bool{false, true} {
		cs := r.CookiesNamed(cookieName(a, tab))
		if len(cs) > 1 {
			return "", CodeNotAllowed
		}
		if len(cs) == 1 && found == "" {
			found = cs[0].Value
		}
	}
	if found == "" {
		return "", CodeNotAllowed
	}
	return found, ""
}

// enter redeems a pass: the address's cookie, then a page moving to the pass's path on the preview's own origin, so
// the pass leaves the address bar and the history.
func enter(w http.ResponseWriter, r *http.Request, a *address) {
	ctx := r.Context()
	if r.Method != http.MethodGet {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}
	if on, err := SwitchedOn(ctx, a.repoID); err != nil || !on {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", noStore)
	h.Set("Referrer-Policy", referrerPolicy)
	id, secret, ok := splitPass(r.URL.Query().Get("pass"))
	if !ok {
		refuse(w, CodeNotAllowed, a.taskLink)
		return
	}
	browserSecret, browserOK := "", DomainMode()
	if !DomainMode() {
		cs := r.CookiesNamed(browserPrefix + id)
		http.SetCookie(w, browserCookie(id, "", -1)) // spent, whatever comes of it
		if len(cs) == 1 {
			browserSecret, browserOK = cs[0].Value, true
		}
	}
	p, err := anorak_model.GetAgentPreviewPass(ctx, id)
	if err != nil {
		log.Warn("preview: reading a pass failed: %v", err)
		refuse(w, CodeEnded, a.taskLink)
		return
	}
	if p == nil || p.RedeemedUnix != 0 || p.ExpiresUnix < now() || !anorak_model.PreviewSecretMatches(secret, p.SecretHash) ||
		p.AppID != a.appID || p.AppPort != a.appPort || !browserOK || !DomainMode() && !anorak_model.PreviewSecretMatches(browserSecret, p.BrowserHash) {
		refuse(w, CodeNotAllowed, a.taskLink)
		return
	}
	if !a.claimHolds(ctx) || !passHolds(ctx, p) {
		endPass(ctx, p.ID)
		refuse(w, CodeEnded, a.taskLink)
		return
	}
	cookieSecret := randomHex(32)
	won, err := anorak_model.RedeemAgentPreviewPass(ctx, p, anorak_model.PreviewSecretHash(cookieSecret), now())
	if err != nil || !won {
		if err != nil {
			log.Warn("preview: redeeming a pass failed: %v", err)
		}
		refuse(w, CodeNotAllowed, a.taskLink)
		return
	}
	http.SetCookie(w, previewCookie(cookieName(a, p.Tab), p.ID+"."+cookieSecret, p.Tab))
	nonce := randomHex(16)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(contentSecurity, "default-src 'none'; script-src 'nonce-"+nonce+"'; frame-ancestors "+anorakOrigin())
	_ = enterPage.Execute(w, map[string]string{"Nonce": nonce, "Path": p.Path})
}

var enterPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Preview</title>
<script nonce="{{.Nonce}}">location.replace({{.Path}})</script></head><body></body></html>
`))

// previewCookie is the preview's own cookie. Port mode: Strict, as Anorak and every preview are one site. Domain
// mode: a frame's is partitioned under Anorak's site, a tab's Lax.
func previewCookie(name, value string, tab bool) *http.Cookie {
	c := &http.Cookie{Name: name, Value: value, Path: "/", HttpOnly: true, Secure: appURL().Scheme == "https"}
	switch {
	case !DomainMode():
		c.SameSite = http.SameSiteStrictMode
	case tab:
		c.SameSite, c.Secure = http.SameSiteLaxMode, true
	default:
		c.SameSite, c.Secure, c.Partitioned = http.SameSiteNoneMode, true, true
	}
	return c
}

// browserCookie is port mode's second secret of a pass, on Anorak's host, which every port of it gets.
func browserCookie(id, secret string, maxAge int) *http.Cookie {
	return &http.Cookie{ //nolint:gosec // Secure only when Anorak is served over https: a browser drops a Secure cookie on http
		Name: browserPrefix + id, Value: secret, Path: "/", MaxAge: maxAge, HttpOnly: true,
		Secure: appURL().Scheme == "https", SameSite: http.SameSiteStrictMode,
	}
}

func newTransport(a *address) *http.Transport {
	req := anorak_service.PreviewRequest{Host: a.hostID, Person: a.personID, Repo: a.repoID, Kind: a.kind, Task: a.taskIndex, Run: a.appID, Port: a.appPort}
	if a.window != "" { // the run is the server's own: the host knows the window, a project folder's as no task's
		req.Run, req.Window = "", a.window
		if a.kind == agent.WorkspaceProjectFolder {
			req.Task = 0
		}
	}
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			c, err := anorak_service.DialPreview(ctx, req)
			if err != nil {
				return nil, err
			}
			return c, nil
		},
		MaxIdleConnsPerHost:    8,
		IdleConnTimeout:        120 * time.Second,
		ExpectContinueTimeout:  time.Second,
		DisableCompression:     true, // bodies pass as the app sent them
		MaxResponseHeaderBytes: maxHeader,
	}
}

func newProxy(s *served) http.Handler {
	a := s.addr
	appHost := "localhost:" + strconv.Itoa(a.appPort)
	return &httputil.ReverseProxy{
		Transport:     s.transport,
		FlushInterval: -1,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", appHost, appHost
			rewriteRequest(pr.Out, a)
		},
		ModifyResponse: func(res *http.Response) error {
			rewriteResponse(res.Header, a)
			addHelper(res, a)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
				http.Error(w, "Request Entity Too Large", http.StatusRequestEntityTooLarge)
				return
			}
			if r.Context().Err() != nil {
				return // the browser went, or a check ended the preview
			}
			code := dialCode(err)
			log.Debug("preview: run %s port %d: %s", a.appID, a.appPort, code)
			refuse(w, code, a.taskLink)
		},
	}
}

// dialCode is the code for why a request couldn't reach the app.
func dialCode(err error) string {
	if refused, ok := errors.AsType[*anorak_service.PreviewRefusedError](err); ok {
		switch refused.Code {
		case agent.PreviewNoApp, agent.PreviewNotTheApp:
			return CodeNoApp
		case agent.PreviewBusy:
			return CodeBusy
		}
		return CodeAppNotAnswering
	}
	switch {
	case errors.Is(err, anorak_service.ErrPreviewBusy):
		return CodeBusy
	case errors.Is(err, anorak_service.ErrTerminalAway), errors.Is(err, anorak_service.ErrTerminalUnknown),
		errors.Is(err, anorak_service.ErrPreviewUnsupported), errors.Is(err, anorak_service.ErrPreviewTimeout):
		return CodeHostUnreachable
	}
	return CodeAppNotAnswering
}

// anorakCookie reports whether a cookie is Anorak's own or a preview's, which never reach an app nor come from one.
func anorakCookie(name string) bool {
	switch name {
	case setting.SessionConfig.CookieName, setting.CookieRememberName, "redirect_to", "lang", "gitea_disbnr", "gitea_theme", "_csrf":
		return true
	}
	return strings.HasPrefix(name, cookiePrefix) || strings.HasPrefix(name, browserPrefix)
}

// rewriteRequest makes a request the app's: its own host and origin, without Anorak's cookies and credentials or
// anything naming the person.
func rewriteRequest(out *http.Request, a *address) {
	h := out.Header
	for _, k := range []string{"Authorization", "Proxy-Authorization", "X-Real-Ip", "Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto", serviceWorker} {
		h.Del(k)
	}
	if o := h.Get("Origin"); o != "" && a.sameOrigin(o) {
		h.Set("Origin", "http://localhost:"+strconv.Itoa(a.appPort))
	}
	var kept []string
	for _, c := range out.Cookies() {
		if !anorakCookie(c.Name) {
			kept = append(kept, c.Name+"="+c.Value)
		}
	}
	h.Del("Cookie")
	if len(kept) > 0 {
		h.Set("Cookie", strings.Join(kept, "; "))
	}
	if pageLoad(out) {
		h.Set("Accept-Encoding", "identity") // the helper goes into the page
	}
	h.Set("X-Forwarded-Host", a.host())
	h.Set("X-Forwarded-Proto", appURL().Scheme)
}

// rewriteResponse makes an answer the preview's: redirects to the app's own address point at the preview, and
// nothing in it can reach Anorak's cookies, pin or wipe the host, or let another site frame it.
func rewriteResponse(h http.Header, a *address) {
	for _, k := range []string{"Location", "Content-Location"} {
		if v := h.Get(k); v != "" {
			h.Set(k, rewriteLocation(v, a))
		}
	}
	var cookies []string
	for _, v := range h.Values("Set-Cookie") {
		c, err := http.ParseSetCookie(v)
		if err != nil || anorakCookie(c.Name) {
			continue
		}
		c.Domain = "" // host-only: never Anorak's or another preview's
		if s := c.String(); s != "" {
			cookies = append(cookies, s)
		}
	}
	h.Del("Set-Cookie")
	for _, c := range cookies {
		h.Add("Set-Cookie", c)
	}
	for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Set-Login", "Service-Worker-Allowed", "X-Frame-Options"} {
		h.Del(k)
	}
	var policies []string
	for _, v := range h.Values(contentSecurity) {
		if p := withoutFrameAncestors(v); p != "" {
			policies = append(policies, p)
		}
	}
	h.Del(contentSecurity)
	for _, p := range policies {
		h.Add(contentSecurity, p)
	}
	h.Add(contentSecurity, "frame-ancestors "+anorakOrigin())
	h.Set("Referrer-Policy", appReferrer)
	h.Set("Cache-Control", noStore)
}

// withoutFrameAncestors drops frame-ancestors from a header's policies, keeping the rest.
func withoutFrameAncestors(header string) string {
	return eachPolicy(header, func(directives []string) []string {
		return slices.DeleteFunc(directives, func(d string) bool {
			name, _, _ := strings.Cut(d, " ")
			return strings.EqualFold(name, "frame-ancestors")
		})
	})
}

// rewriteLocation points a URL naming the app's own address at the preview; any other passes as it is.
func rewriteLocation(v string, a *address) string {
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "" {
		return v
	}
	host, port := u.Hostname(), u.Port()
	if port == "" || port != strconv.Itoa(a.appPort) || host != "localhost" && host != "127.0.0.1" && host != "::1" {
		return v
	}
	u.Scheme, u.Host = appURL().Scheme, a.host()
	return u.String()
}
