// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"context"
	"net/http"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
)

// Codes a picture's ticket or socket answers besides the pass's.
const (
	CodeNoBrowser      = agent.PreviewNoBrowser
	CodeBrowserCrashed = agent.PictureCrashed
	CodeUnwatched      = agent.PictureUnwatched
	CodeSlow           = agent.PictureSlow
)

func init() {
	codeStatus[CodeNoBrowser] = http.StatusConflict
	codeText[CodeNoBrowser] = "This agent host can't show the app as a picture yet."
}

// PictureLease is how long a redeemed ticket's row counts as an open picture unless its socket renews it, which it
// does at every check: a server process that stopped leaves no picture counted for long.
var PictureLease = 2 * RecheckOpen

// TicketRequest asks for a picture's ticket: to open a picture of a port of a task's app at a path in a view, or to
// come back to Pic.
type TicketRequest struct {
	Doer      *user_model.User
	Perm      access_model.Permission
	Repo      *repo_model.Repository
	Task      *anorak_model.AgentTask
	SessionID string
	Port      int
	Path      string
	View      agent.PictureView
	Pic       string
}

// Ticket is a ticket issued, and the picture it opens. Browser is the host's report when it can't show pictures, and
// Upgrade says an upgrade of Anorak fixes it rather than the host's own admins, as the host page's card says.
type Ticket struct {
	Ticket  string                      `json:"ticket,omitempty"`
	Pic     string                      `json:"pic,omitempty"`
	Browser *agent.PreviewBrowserReport `json:"browser,omitempty"`
	Upgrade bool                        `json:"upgrade,omitzero"`
}

// IssueTicket makes a picture's ticket (docs/anorak/agents.md, "Getting in to the picture"), or answers the code
// refusing it in the pass's order: whether the person may comes before anything about the app. The caller found
// previews switched on and checked the path and the view.
func IssueTicket(ctx context.Context, req *TicketRequest) (*Ticket, string, error) {
	if req.SessionID == "" || req.Pic != "" && !agent.ValidTerminalAttachment(req.Pic) {
		return nil, CodeNotAllowed, nil
	}
	if may, err := driverMay(ctx, req.Doer, req.Perm, req.Repo, req.Task); err != nil || !may {
		return nil, CodeNotAllowed, err
	}
	host, serves, err := hostServes(ctx, req.Repo, req.Doer.ID, 0)
	if err != nil || !serves {
		return nil, CodeHostUnreachable, err
	}
	if up, err := hostReachable(ctx, host.ID); err != nil || !up {
		return nil, CodeHostUnreachable, err
	}
	app, err := anorak_model.LiveAgentAppOfTask(ctx, req.Task.ID)
	if err != nil {
		return nil, "", err
	}
	if app == nil || app.HostID != host.ID || app.DriverID != req.Doer.ID || !app.Serves(req.Port) || slices.Contains(anorak_service.ReservedPorts(), req.Port) {
		return nil, CodeNoApp, nil
	}
	if !anorak_service.PreviewBrowserReady(host) {
		return &Ticket{Browser: host.Capabilities.PreviewBrowser, Upgrade: anorak_service.PreviewBrowserFixedByUpgrade(host)}, CodeNoBrowser, nil
	}
	pic := req.Pic
	if pic == "" {
		pic = randomHex(32)
	}
	now := timeutil.TimeStampNow()
	open, err := anorak_model.OpenPictures(ctx, req.Doer.ID, pic, now)
	if err != nil {
		return nil, "", err
	}
	if len(open) >= agent.MaxPicturesPerPerson {
		return nil, CodeBusy, nil
	}
	id, secret := randomHex(16), randomHex(32)
	p := &anorak_model.AgentPreviewPass{
		ID: id, SecretHash: anorak_model.PreviewSecretHash(secret), AppID: app.ID, AppPort: req.Port, UserID: req.Doer.ID,
		SessionID: req.SessionID, Path: req.Path, CreatedUnix: now, ExpiresUnix: now + timeutil.TimeStamp(PassLife/time.Second),
		PassFor: anorak_model.PassForPicture, Pic: pic, View: req.View,
	}
	if err := anorak_model.InsertAgentPreviewPass(ctx, p, now); err != nil {
		return nil, "", err
	}
	// counted again with this one in: two processes asking at once can't both pass the cap
	if open, err = anorak_model.OpenPictures(ctx, req.Doer.ID, "", now); err != nil || len(open) > agent.MaxPicturesPerPerson {
		DeleteTicket(ctx, id)
		if err != nil {
			return nil, "", err
		}
		return nil, CodeBusy, nil
	}
	return &Ticket{Ticket: id + "." + secret, Pic: pic}, "", nil
}

// RedeemTicket spends a ticket for a socket of the session that asked for it, opened on the task's address, and
// answers its row, which backs the socket until DeleteTicket, and the viewing to ask the host for; or the code
// refusing it.
func RedeemTicket(ctx context.Context, value, sessionID string, repoID, taskIndex int64) (*anorak_model.AgentPreviewPass, *anorak_service.PictureRequest, string, error) {
	id, secret, ok := splitPass(value)
	if !ok || sessionID == "" {
		return nil, nil, CodeNotAllowed, nil
	}
	p, err := anorak_model.GetAgentPreviewPass(ctx, id)
	if err != nil || p == nil || p.PassFor != anorak_model.PassForPicture || !anorak_model.PreviewSecretMatches(secret, p.SecretHash) {
		return nil, nil, CodeNotAllowed, err
	}
	app, err := anorak_model.GetAgentApp(ctx, p.AppID)
	if err != nil || app == nil || app.RepoID != repoID || app.TaskIndex != taskIndex {
		return nil, nil, CodeNotAllowed, err
	}
	now := timeutil.TimeStampNow()
	if won, err := anorak_model.RedeemPictureTicket(ctx, id, sessionID, now, now.AddDuration(PictureLease)); err != nil || !won {
		return nil, nil, CodeNotAllowed, err
	}
	p.RedeemedUnix = now
	if code, err := PictureCheck(ctx, p); code != "" || err != nil {
		DeleteTicket(ctx, p.ID)
		return nil, nil, code, err
	}
	task, has, err := anorak_model.GetAgentTaskByID(ctx, app.TaskID)
	if err != nil || !has {
		DeleteTicket(ctx, p.ID)
		return nil, nil, CodeEnded, err
	}
	req := &anorak_service.PictureRequest{
		Host: app.HostID, Person: app.DriverID, Repo: app.RepoID, Kind: taskKind(task), Task: task.Index, Run: app.ID, Port: p.AppPort,
		Pic: p.Pic, Path: p.Path, View: p.View,
	}
	if app.Window != "" { // a terminal's app: the host knows its window, a project folder's as no task's
		req.Run, req.Window = "", app.Window
		if req.Kind == agent.WorkspaceProjectFolder {
			req.Task = 0
		}
	}
	return p, req, "", nil
}

// LivePicture is the open picture pic of the session's person on the task, for its files: its socket's ticket, which
// PictureCheck holds, and its app; or the code refusing it.
func LivePicture(ctx context.Context, sessionID string, userID int64, pic string, repoID, taskIndex int64) (*anorak_model.AgentApp, string, error) {
	if sessionID == "" || !agent.ValidTerminalAttachment(pic) {
		return nil, CodeNotAllowed, nil
	}
	p, err := anorak_model.LivePicture(ctx, sessionID, userID, pic, timeutil.TimeStampNow())
	if err != nil || p == nil {
		return nil, CodeEnded, err
	}
	app, err := anorak_model.GetAgentApp(ctx, p.AppID)
	if err != nil || app == nil || app.RepoID != repoID || app.TaskIndex != taskIndex {
		return nil, CodeNotAllowed, err
	}
	if code, err := PictureCheck(ctx, p); code != "" || err != nil {
		return nil, code, err
	}
	return app, "", nil
}

// DeleteTicket drops a redeemed ticket's row as its socket closes.
func DeleteTicket(ctx context.Context, id string) {
	if err := anorak_model.DeleteAgentPreviewPass(context.WithoutCancel(ctx), id); err != nil {
		log.Warn("preview: deleting a picture's ticket failed: %v", err)
	}
}

// PictureCheck checks a picture's redeemed ticket afresh, uncached, as an open preview's pass is checked, renewing
// its lease: "" while it holds, else the code the socket closes with. An error that keeps it from reading leaves the
// socket open, to be checked again.
func PictureCheck(ctx context.Context, p *anorak_model.AgentPreviewPass) (string, error) {
	app, err := anorak_model.GetAgentApp(ctx, p.AppID)
	switch {
	case err != nil:
		return "", err
	case app == nil || !app.Live():
		return CodeEnded, nil
	case !app.Serves(p.AppPort):
		return CodeNoApp, nil
	case app.DriverID != p.UserID:
		return CodeNotAllowed, nil
	}
	if on, err := SwitchedOn(ctx, app.RepoID); err != nil || !on {
		return orCode(err, CodeEnded)
	}
	task, has, err := anorak_model.GetAgentTaskByID(ctx, app.TaskID)
	if err != nil || !has {
		return orCode(err, CodeEnded)
	}
	if exists, err := SessionExists(p.SessionID); err != nil || !exists {
		return orCode(err, CodeNotAllowed)
	}
	doer, err := user_model.GetUserByID(ctx, p.UserID)
	if user_model.IsErrUserNotExist(err) {
		return CodeNotAllowed, nil
	} else if err != nil {
		return "", err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, app.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return CodeEnded, nil
	} else if err != nil {
		return "", err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return "", err
	}
	if may, err := driverMay(ctx, doer, perm, repo, task); err != nil || !may {
		return orCode(err, CodeNotAllowed)
	}
	host, serves, err := hostServes(ctx, repo, doer.ID, app.HostID)
	if err != nil || !serves {
		return orCode(err, CodeHostUnreachable)
	}
	if allowed, err := anorak_service.PreviewsAllowed(ctx, repo, host); err != nil || !allowed {
		return orCode(err, CodeNotAllowed)
	}
	if !anorak_service.PreviewBrowserReady(host) {
		return CodeNoBrowser, nil
	}
	if p.RedeemedUnix != 0 {
		if held, err := anorak_model.RenewPictureTicket(ctx, p.ID, timeutil.TimeStampNow().AddDuration(PictureLease)); err != nil || !held {
			return orCode(err, CodeEnded)
		}
	}
	return "", nil
}

func orCode(err error, code string) (string, error) {
	if err != nil {
		return "", err
	}
	return code, nil
}
