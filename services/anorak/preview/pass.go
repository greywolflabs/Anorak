// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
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
	return agent.ValidPagePath(p)
}

// Issue makes a pass and answers the address that redeems it, or the code refusing it: whether the person may is
// told before anything about the app, so others get the same answer whether it runs or not. The caller found
// previews switched on.
func Issue(ctx context.Context, req *PassRequest) (string, string, error) {
	if req.SessionID == "" {
		return "", CodeNotAllowed, nil
	}
	if may, err := driverMay(ctx, req.Doer, req.Perm, req.Repo, req.Task); err != nil || !may {
		return "", CodeNotAllowed, err
	}
	if !DomainMode() { // the Real page needs a preview domain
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
	if err != nil || a == nil {
		return "", "", err
	}
	id, secret := randomHex(16), randomHex(32)
	created := timeutil.TimeStampNow()
	p := &anorak_model.AgentPreviewPass{
		ID: id, SecretHash: anorak_model.PreviewSecretHash(secret), AppID: app.ID, AppPort: req.Port, UserID: req.Doer.ID,
		SessionID: req.SessionID, Tab: req.Tab, Path: req.Path, CreatedUnix: created, ExpiresUnix: created + timeutil.TimeStamp(PassLife/time.Second),
	}
	if err := anorak_model.InsertAgentPreviewPass(ctx, p, created); err != nil {
		return "", "", err
	}
	return a.origin() + enterPath + "?pass=" + id + "." + secret, "", nil
}
