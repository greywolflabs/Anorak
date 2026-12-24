// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package preview serves a task's app to its driver on a web address of its own (docs/anorak/agents.md, "Preview"):
// the addresses and their listeners, the pass and the cookie, the checks, and the proxy to the app over the relay.
package preview

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/session"
	"gitea.dev/modules/setting"
)

// Codes a refused pass or request answers, which the task page tells apart.
const (
	CodeNotAllowed      = "not_allowed"
	CodeNoApp           = "no_app"
	CodeAppNotAnswering = "app_not_answering"
	CodeHostUnreachable = "host_unreachable"
	CodeBusy            = "busy"
	CodeEnded           = "ended"
	CodeNotSetUp        = "not_set_up"
	CodeTooManyApps     = "too_many_apps"
)

var codeStatus = map[string]int{
	CodeNotAllowed:      http.StatusForbidden,
	CodeNoApp:           http.StatusNotFound,
	CodeAppNotAnswering: http.StatusBadGateway,
	CodeHostUnreachable: http.StatusServiceUnavailable,
	CodeBusy:            http.StatusServiceUnavailable,
	CodeEnded:           http.StatusGone,
	CodeNotSetUp:        http.StatusServiceUnavailable,
	CodeTooManyApps:     http.StatusConflict,
}

// CodeStatus is the HTTP status a code answers with.
func CodeStatus(code string) int { return codeStatus[code] }

var codeText = map[string]string{
	CodeNotAllowed:      "This preview isn't yours to open, or the link was used already. Open it again from the task.",
	CodeNoApp:           "The app isn't running on that port.",
	CodeAppNotAnswering: "The app isn't answering.",
	CodeHostUnreachable: "The agent host can't be reached.",
	CodeBusy:            "Too many previews or connections are open. Close one and try again.",
	CodeEnded:           "This preview has ended. Open it again from the task.",
	CodeTooManyApps:     "You run as many apps as one person may. Stop one first.",
}

// CodeText says what a code means, for the person.
func CodeText(code string) string {
	if code == CodeNotSetUp {
		return "Previews need a preview domain on this server."
	}
	return codeText[code]
}

// Tests shorten these.
var (
	PassLife      = 60 * time.Second
	ClaimLife     = 30 * time.Second
	ClaimRenew    = 10 * time.Second
	CheckCache    = 5 * time.Second
	RecheckOpen   = 20 * time.Second
	SessionExists = session.Exists
	// TLSConfig is Anorak's own when it serves HTTPS itself, which the preview ports serve with too.
	TLSConfig *tls.Config
)

const (
	enterPath       = "/__anorak/enter"
	reservedPrefix  = "/__anorak/"
	cookiePrefix    = "anorak_preview_"
	browserPrefix   = "anorak_pvb_"
	maxBody         = 64 * 1024 * 1024
	maxHeader       = 64 * 1024
	maxPath         = 2 * 1024
	maxBrowserPass  = 16
	errorHeader     = "X-Anorak-Preview-Error"
	serviceWorker   = "Service-Worker"
	secFetchSite    = "Sec-Fetch-Site"
	labelAlphabet   = "abcdefghijklmnopqrstuvwxyz234567"
	labelLength     = 26
	noStore         = "no-store"
	referrerPolicy  = "no-referrer"
	appReferrer     = "same-origin" // no-referrer would make a browser send its own forms' Origin as null
	contentSecurity = "Content-Security-Policy"
)

// processID names this server process in the claims it holds.
var processID = randomHex(16)

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randomLabel() string {
	b := make([]byte, labelLength)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = labelAlphabet[int(b[i])%len(labelAlphabet)]
	}
	return string(b)
}

// DomainMode reports whether previews are served under PREVIEW_DOMAIN rather than on PREVIEW_PORTS.
func DomainMode() bool { return setting.AnorakAgents.PreviewDomain != "" }

// PortModeAvailable reports whether this server can serve preview ports: it has to listen on TCP itself.
func PortModeAvailable() bool {
	return setting.Protocol == setting.HTTP || setting.Protocol == setting.HTTPS
}

func appURL() *url.URL {
	u, _ := url.Parse(setting.AppURL)
	return u
}

// anorakOrigin is the origin allowed to frame a preview.
func anorakOrigin() string {
	u := appURL()
	return u.Scheme + "://" + u.Host
}

// address is where a run's port is served, as the browser sees it.
type address struct {
	id        int64
	port      int    // port mode
	label     string // domain mode
	appID     string
	appPort   int
	repoID    int64
	hostID    int64
	personID  int64
	taskID    int64
	taskIndex int64
	taskLink  string
	kind      agent.WorkspaceKind
	window    string // a terminal app's: its window's execution, the name its host knows it by
}

func taskKind(task *anorak_model.AgentTask) agent.WorkspaceKind {
	return agent.WorkspaceKindOf(task.WorkspaceMode, agent.PhaseBuild)
}

func (a *address) key() string { return a.appID + ":" + strconv.Itoa(a.appPort) }

// host is the address's host as the browser sends it, with a port only when the scheme's default isn't it.
func (a *address) host() string {
	u := appURL()
	if a.label != "" {
		h := a.label + "." + setting.AnorakAgents.PreviewDomain
		if p := u.Port(); p != "" {
			return net.JoinHostPort(h, p)
		}
		return h
	}
	return net.JoinHostPort(u.Hostname(), strconv.Itoa(a.port))
}

func (a *address) origin() string { return appURL().Scheme + "://" + a.host() }

// ownHost reports whether a request's Host is this address's, so nothing reaches it under another name.
func (a *address) ownHost(r *http.Request) bool {
	return sameHostPort(r.Host, a.host(), appURL().Scheme)
}

func sameHostPort(got, want, scheme string) bool {
	return strings.EqualFold(normalHost(got, scheme), normalHost(want, scheme))
}

// normalHost writes a host with its port, the scheme's default when none is given.
func normalHost(h, scheme string) string {
	host, port, err := net.SplitHostPort(h)
	if err != nil {
		host, port = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]"), ""
	}
	if port == "" {
		port = map[string]string{"https": "443"}[scheme]
		if port == "" {
			port = "80"
		}
	}
	return net.JoinHostPort(strings.TrimSuffix(host, "."), port)
}

// refuse answers a code with a small page of its own, which the task page tells apart by the header.
func refuse(w http.ResponseWriter, code, taskLink string) {
	h := w.Header()
	h.Set(errorHeader, code)
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Cache-Control", noStore)
	h.Set("Referrer-Policy", referrerPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(contentSecurity, "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors "+anorakOrigin())
	w.WriteHeader(CodeStatus(code))
	_ = errorPage.Execute(w, map[string]string{"Code": code, "Text": codeText[code], "Task": taskLink})
}

var errorPage = template.Must(template.New("").Parse(`<!DOCTYPE html>
<html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Preview</title></head>
<body style="font-family:sans-serif;margin:2em"><p data-preview-error="{{.Code}}">{{.Text}}</p>
{{if .Task}}<p><a href="{{.Task}}" target="_blank" rel="noopener noreferrer">Go to the task</a></p>{{end}}</body></html>
`))
