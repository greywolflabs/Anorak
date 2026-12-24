// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"gitea.dev/modules/setting"
)

// OriginGate keeps a page from another origin, a task's preview above all, from acting as the person signed in to
// Anorak (docs/anorak/agents.md, "Security plan"). It runs before routing, so every route, the API, git, LFS and the
// sockets pass it:
//   - a request from a preview's address is refused, whatever its method;
//   - a browser request carrying Anorak's sign-in cookies that another site or origin started is refused when it would
//     change something (an unsafe method or a socket), and otherwise served signed out unless it is a top-level
//     navigation, so a same-site image, script or frame can't reach a page as the person;
//   - a request carrying two of the same sign-in cookie, which a page on another port of the host can plant, is
//     refused rather than served as either.
func OriginGate() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			origins := req.Header.Values("Origin")
			if len(origins) > 1 || len(origins) == 1 && isPreviewOrigin(origins[0], req.Host) {
				http.Error(w, "Anorak refuses requests from this origin.", http.StatusForbidden)
				return
			}
			sessions, remembers := len(req.CookiesNamed(setting.SessionConfig.CookieName)), len(req.CookiesNamed(setting.CookieRememberName))
			if sessions > 1 || remembers > 1 {
				http.Error(w, "This browser holds two sign-in cookies for this site, which Anorak doesn't accept: clear this site's cookies and sign in again.", http.StatusBadRequest)
				return
			}
			if sessions+remembers > 0 && startedElsewhere(req, origins) {
				if !isSafeMethod(req.Method) || isUpgrade(req) {
					http.Error(w, "Anorak refuses changes that another site or origin started.", http.StatusForbidden)
					return
				}
				if !isTopLevelNavigation(req) {
					dropSignInCookies(req)
					w = &noCookieWriter{ResponseWriter: w} // a fresh session's cookie would replace the person's
				}
			}
			next.ServeHTTP(w, req)
		})
	}
}

func isSafeMethod(method string) bool {
	return method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions
}

// isTopLevelNavigation reports whether a browser loads the request as a window's page: one a frame loads isn't, as
// another site's frames don't carry Anorak's cookies either.
func isTopLevelNavigation(req *http.Request) bool {
	return req.Header.Get("Sec-Fetch-Mode") == "navigate" && req.Header.Get("Sec-Fetch-Dest") == "document"
}

func isUpgrade(req *http.Request) bool {
	return req.Header.Get("Upgrade") != ""
}

// startedElsewhere reports whether a browser says another site or origin started the request: its Fetch Metadata, or
// else an Origin that isn't Anorak's (null included). Requests saying neither, as non-browsers', aren't.
func startedElsewhere(req *http.Request, origins []string) bool {
	switch req.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "":
	default:
		return true
	}
	return len(origins) == 1 && !isOwnOrigin(origins[0], req.Host)
}

// isOwnOrigin reports whether an Origin is ROOT_URL's, or names the host the request came to, as Go's
// CrossOriginProtection takes it (a proxy may hand on another Host).
func isOwnOrigin(origin, host string) bool {
	o, ok := parseOrigin(origin)
	if !ok {
		return false
	}
	if app, ok := parseOrigin(setting.AppURL); ok && o.Scheme == app.Scheme && o.Host == app.Host {
		return true
	}
	return strings.EqualFold(o.Host, host)
}

// isPreviewOrigin reports whether an Origin is a preview's address: a port of PREVIEW_PORTS on Anorak's host name (or
// the one the request came to), or a name under PREVIEW_DOMAIN.
func isPreviewOrigin(origin, host string) bool {
	o, ok := parseOrigin(origin)
	if !ok {
		return false
	}
	name, port := o.Hostname(), originPort(o)
	if setting.AnorakAgents.IsPreviewHost(name) {
		return true
	}
	if !setting.AnorakAgents.IsPreviewPort(port) {
		return false
	}
	reqName, _, err := net.SplitHostPort(host)
	if err != nil {
		reqName = host
	}
	return strings.EqualFold(name, setting.AppDomain) || strings.EqualFold(name, reqName)
}

// parseOrigin reads an Origin's scheme and host, lower case, without its scheme's default port.
func parseOrigin(s string) (*url.URL, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme == "" || u.Host == "" || u.Opaque != "" || u.User != nil {
		return nil, false
	}
	o := &url.URL{Scheme: strings.ToLower(u.Scheme), Host: strings.ToLower(u.Host)}
	if p := u.Port(); p != "" && strconv.Itoa(defaultPort(o.Scheme)) == p {
		o.Host = o.Hostname()
		if strings.Contains(o.Host, ":") {
			o.Host = "[" + o.Host + "]"
		}
	}
	return o, true
}

func originPort(o *url.URL) int {
	if p, err := strconv.Atoi(o.Port()); err == nil {
		return p
	}
	return defaultPort(o.Scheme)
}

func defaultPort(scheme string) int {
	if scheme == "https" {
		return 443
	}
	return 80
}

// dropSignInCookies removes Anorak's sign-in cookies from a request, which is then served as a signed-out visitor's.
func dropSignInCookies(req *http.Request) {
	kept := make([]string, 0, 1)
	for _, c := range req.Cookies() {
		if c.Name != setting.SessionConfig.CookieName && c.Name != setting.CookieRememberName {
			kept = append(kept, c.String())
		}
	}
	req.Header.Del("Cookie")
	if len(kept) > 0 {
		req.Header.Set("Cookie", strings.Join(kept, "; "))
	}
}

// noCookieWriter sends a response without the cookies it would set.
type noCookieWriter struct {
	http.ResponseWriter
	sent bool
}

func (w *noCookieWriter) WriteHeader(code int) {
	if !w.sent {
		w.sent = true
		w.ResponseWriter.Header().Del("Set-Cookie")
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *noCookieWriter) Write(b []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *noCookieWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *noCookieWriter) Flush() {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
