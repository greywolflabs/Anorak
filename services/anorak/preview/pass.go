// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
)

// PassRequest asks for a pass to a port of a task's app, for the frame or a tab, opening at a path.
type PassRequest struct {
	Doer      *user_model.User
	Perm      access_model.Permission
	Repo      *repo_model.Repository
	Task      *anorak_model.AgentTask
	SessionID string
	Port      int
	Path      string
	Tab       bool
}

// ValidPath reports whether a path may open a preview: the app's own, never another site's.
func ValidPath(p string) bool {
	return len(p) <= maxPath && strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "//") && !strings.HasPrefix(p, `/\`) &&
		!strings.HasPrefix(p, reservedPrefix) && !strings.ContainsFunc(p, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// Issue makes a pass and answers the address that redeems it, or the code refusing it: whether the person may is
// told before anything about the app, so others get the same answer whether it runs or not. The caller found
// previews switched on.
func Issue(ctx context.Context, w http.ResponseWriter, r *http.Request, req *PassRequest) (string, string, error) {
	if req.SessionID == "" {
		return "", CodeNotAllowed, nil
	}
	if may, err := driverMay(ctx, req.Doer, req.Perm, req.Repo, req.Task); err != nil || !may {
		return "", CodeNotAllowed, err
	}
	if !DomainMode() && !PortModeAvailable() {
		return "", CodeNotSetUp, nil
	}
	host, serves, err := hostServes(ctx, req.Repo, req.Doer.ID, 0)
	if err != nil || !serves {
		return "", CodeHostUnreachable, err
	}
	if up, err := hostReachable(ctx, host.ID); err != nil || !up {
		return "", CodeHostUnreachable, err
	}
	app, err := anorak_model.LiveAgentAppOfTask(ctx, req.Task.ID)
	if err != nil {
		return "", "", err
	}
	if app == nil || app.HostID != host.ID || app.DriverID != req.Doer.ID || !app.Serves(req.Port) || slices.Contains(anorak_service.ReservedPorts(), req.Port) {
		return "", CodeNoApp, nil
	}
	a, err := claim(ctx, app, req.Port)
	if errors.Is(err, errBusy) {
		return "", CodeBusy, nil
	} else if err != nil || a == nil {
		return "", "", err
	}
	id, secret := randomHex(16), randomHex(32)
	created := timeutil.TimeStampNow()
	p := &anorak_model.AgentPreviewPass{
		ID: id, SecretHash: anorak_model.PreviewSecretHash(secret), AppID: app.ID, AppPort: req.Port, UserID: req.Doer.ID,
		SessionID: req.SessionID, Tab: req.Tab, Path: req.Path, CreatedUnix: created, ExpiresUnix: created + timeutil.TimeStamp(PassLife/time.Second),
	}
	if !DomainMode() {
		if err := capBrowserPasses(ctx, w, r, req.SessionID); err != nil {
			return "", "", err
		}
		browserSecret := randomHex(32)
		p.BrowserHash = anorak_model.PreviewSecretHash(browserSecret)
		http.SetCookie(w, browserCookie(id, browserSecret, int(PassLife/time.Second)))
	}
	if err := anorak_model.InsertAgentPreviewPass(ctx, p, created); err != nil {
		return "", "", err
	}
	return a.origin() + enterPath + "?pass=" + id + "." + secret, "", nil
}

// capBrowserPasses keeps a browser's outstanding passes under maxBrowserPass, dropping the oldest by when the server
// made them, and clears the cookies of passes it no longer has.
func capBrowserPasses(ctx context.Context, w http.ResponseWriter, r *http.Request, sessionID string) error {
	var live []*anorak_model.AgentPreviewPass
	seen := 0
	for _, c := range r.Cookies() {
		id, ok := strings.CutPrefix(c.Name, browserPrefix)
		if !ok || len(id) != 32 || !isHex(id) {
			continue
		}
		if seen++; seen > 4*maxBrowserPass {
			break
		}
		p, err := anorak_model.GetAgentPreviewPass(ctx, id)
		if err != nil {
			return err
		}
		if p == nil || p.RedeemedUnix != 0 || p.SessionID != sessionID {
			http.SetCookie(w, browserCookie(id, "", -1))
			continue
		}
		if !slices.ContainsFunc(live, func(l *anorak_model.AgentPreviewPass) bool { return l.ID == p.ID }) {
			live = append(live, p)
		}
	}
	slices.SortFunc(live, func(x, y *anorak_model.AgentPreviewPass) int { return int(x.CreatedUnix - y.CreatedUnix) })
	for len(live) >= maxBrowserPass {
		if err := anorak_model.DeleteAgentPreviewPass(ctx, live[0].ID); err != nil {
			return err
		}
		http.SetCookie(w, browserCookie(live[0].ID, "", -1))
		live = live[1:]
	}
	return nil
}
