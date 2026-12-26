// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/preview"
	"gitea.dev/services/context"
	"gitea.dev/services/pubsub"

	gitea_ws "github.com/coder/websocket"
)

// AgentTaskPreviewTicket answers the task's driver a picture's ticket for a port of the task's app, opening at a
// path in the panel's view, or coming back to pic (docs/anorak/agents.md, "Getting in to the picture"). Previews off,
// it is not found.
func AgentTaskPreviewTicket(ctx *context.Context) {
	task, ok := agentPreviewTask(ctx)
	if !ok {
		return
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	path := ctx.FormString("path")
	if path == "" {
		path = "/"
	}
	if !preview.ValidPath(path) {
		ctx.JSON(http.StatusBadRequest, api.AgentError{Error: "bad_path", Message: "the path has to be one of the app's"})
		return
	}
	ratio, _ := strconv.ParseFloat(cmpOr(ctx.FormString("ratio"), "1"), 64)
	view := agent.PictureView{Width: ctx.FormInt("width"), Height: ctx.FormInt("height"), Ratio: ratio, Phone: ctx.FormBool("phone")}
	if !view.Valid() {
		ctx.JSON(http.StatusBadRequest, api.AgentError{Error: "bad_view", Message: "the view's width, height or ratio is out of range"})
		return
	}
	t, code, err := preview.IssueTicket(ctx, &preview.TicketRequest{
		Doer: ctx.Doer, Perm: ctx.Repo.Permission, Repo: ctx.Repo.Repository, Task: task, SessionID: ctx.Session.ID(),
		Port: ctx.FormInt("port"), Path: path, View: view, Pic: ctx.FormString("pic"),
	})
	switch {
	case err != nil:
		agentInternalError(ctx, err)
	case code == preview.CodeNoBrowser:
		ctx.JSON(preview.CodeStatus(code), map[string]any{"error": code, "message": preview.CodeText(code), "browser": t.Browser, "upgrade": t.Upgrade})
	case code != "":
		ctx.JSON(preview.CodeStatus(code), api.AgentError{Error: code, Message: preview.CodeText(code)})
	default:
		ctx.JSON(http.StatusOK, t)
	}
}

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// AgentTaskPreviewPicture is the panel's socket of a picture: it opens only with an unused ticket of the session
// that asked for it, from Anorak's own origin, and carries the picture's stream between the panel and the host until
// either ends it. It closes at once on a takeover, the run's end, a sign-out, Preview switched off or the host gone,
// and on any other failed check within preview.RecheckOpen, with a code the panel words.
func AgentTaskPreviewPicture(ctx *context.Context) {
	task, ok := agentPreviewTask(ctx)
	if !ok {
		return
	}
	repo := ctx.Repo.Repository
	s := openAgentsSocket(ctx, func(gocontext.Context, *user_model.User, *repo_model.Repository, access_model.Permission) (gitea_ws.StatusCode, string) {
		return 0, "" // the picture's own checks below
	}, agentsSocketOptions{ownReads: true, sameOrigin: true})
	if s == nil {
		return
	}
	defer s.done()
	// subscribed before the ticket is checked, so nothing that changes it after goes unheard
	taskEvents, stopTask := pubsub.DefaultBroker.Subscribe(anorak_service.AgentTaskTopic(repo.ID, task.Index))
	defer stopTask()
	switches, stopSwitches := pubsub.DefaultBroker.Subscribe(anorak_service.PreviewSwitchTopic)
	defer stopSwitches()

	row, req, code, err := preview.RedeemTicket(ctx, ctx.FormString("ticket"), ctx.Session.ID(), repo.ID, task.Index)
	if err != nil {
		log.Warn("preview: redeeming a picture's ticket failed: %v", err)
		s.close(agent.PictureCloseCode, preview.CodeHostUnreachable)
		return
	}
	if code != "" {
		s.close(agent.PictureCloseCode, code)
		return
	}
	defer preview.DeleteTicket(ctx, row.ID)

	relayCtx, cancelRelay := gocontext.WithCancel(s.ctx)
	defer cancelRelay()
	end := newBrowserPictureEnd(s, cancelRelay)
	s.guard()
	go func() { // a browser gone without a word, while its picture is still, is found within a ping
		ticker := time.NewTicker(AgentsLiveInterval)
		defer ticker.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-ticker.C:
				if !s.ping() {
					s.close(closeAgentsResync, "ping")
					return
				}
			}
		}
	}()
	go guardPicture(s, end, row, taskEvents, switches)
	why := anorak_service.CarryPicture(relayCtx, *req, end)
	code = end.failed()
	if code == "" {
		code = pictureCloseCode(why)
	}
	if code == "" {
		s.close(gitea_ws.StatusNormalClosure, "")
		return
	}
	s.close(agent.PictureCloseCode, code)
}

// guardPicture checks the picture's ticket again, uncached, every preview.RecheckOpen and at once on what this
// process hears that may change it: the task's takeover and its app's events, and Preview switched; a failed check
// closes the tab and then the socket.
func guardPicture(s *agentsSocket, end *browserPictureEnd, row *anorak_model.AgentPreviewPass, taskEvents, switches <-chan []byte) {
	ticker := time.NewTicker(preview.RecheckOpen)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
		case <-switches:
		case msg := <-taskEvents:
			if !mayChangePicture(msg) {
				continue
			}
		}
		checkCtx, cancel := gocontext.WithTimeout(s.ctx, AgentsLiveCheckTimeout)
		code, err := preview.PictureCheck(checkCtx, row)
		cancel()
		if err != nil && s.ctx.Err() == nil {
			log.Warn("preview: checking a picture of run %s port %d failed: %v", row.AppID, row.AppPort, err)
		}
		if code != "" {
			end.fail(code)
			return
		}
	}
}

// mayChangePicture reports whether a message of the task's topic is one that can end its picture: a takeover, the
// task closing, or its app's events. The rest, deltas and hints, come many a second.
func mayChangePicture(msg []byte) bool {
	var e struct {
		Kind agent.Kind `json:"kind"`
	}
	if json.Unmarshal(msg, &e) != nil {
		return false
	}
	return slices.Contains(pictureEndingKinds, e.Kind)
}

var pictureEndingKinds = []agent.Kind{
	agent.KindTaskTakeover, agent.KindTaskClosed, agent.KindPreviewStarted, agent.KindPreviewPorts, agent.KindPreviewStopped, agent.KindPreviewCrashed,
}

// pictureCloseCode is the code the panel's socket closes with for why its viewing ended, "" for the panel leaving.
func pictureCloseCode(why error) string {
	refused, isRefused := errors.AsType[*anorak_service.PreviewRefusedError](why)
	end, isEnd := errors.AsType[*agent.PictureEndError](why)
	switch {
	case why == nil, errors.Is(why, agent.ErrPictureLeft), errors.Is(why, gocontext.Canceled):
		return ""
	case isEnd && end.Reason == agent.PictureHostStopped:
		return preview.CodeHostUnreachable
	case isEnd && end.Reason == agent.PictureClosed:
		return preview.CodeEnded
	case isEnd:
		return end.Reason
	case errors.Is(why, agent.ErrTerminalOverflow):
		return preview.CodeSlow
	case errors.Is(why, anorak_service.ErrPreviewBusy):
		return preview.CodeBusy
	case errors.Is(why, anorak_service.ErrPictureUnsupported):
		return preview.CodeNoBrowser
	case isRefused && (refused.Code == agent.PreviewNoApp || refused.Code == agent.PreviewNotTheApp || refused.Code == agent.PreviewRefused):
		return preview.CodeNoApp
	case isRefused && (refused.Code == agent.PreviewBusy || refused.Code == agent.PreviewNoBrowser):
		return refused.Code
	case errors.Is(why, agent.ErrPictureMessage):
		return "bad_message"
	}
	return preview.CodeHostUnreachable
}

// browserPictureEnd is the panel's socket as an end of a picture's stream. It reads ahead from the start, by the
// connection's lifetime, so pings get their answers, at most a queue's worth: a panel that sends more than the host
// takes is slow. Once a check failed its reads answer the tab's close, so the holder closes the tab.
type browserPictureEnd struct {
	s       *agentsSocket
	msgs    chan agent.PictureMsg
	readErr chan error
	stop    chan struct{}
	code    string // why it was stopped, set before stop closes
	cancel  func() // ends the viewing still being opened, or whose tab's close didn't go through in time
}

// pictureCloseGrace is how long a failed check waits for the tab's close to reach the holder before it ends the viewing.
const pictureCloseGrace = 2 * time.Second

func newBrowserPictureEnd(s *agentsSocket, cancel func()) *browserPictureEnd {
	s.conn.SetReadLimit(agent.MaxPictureClip)
	e := &browserPictureEnd{s: s, msgs: make(chan agent.PictureMsg, 64), readErr: make(chan error, 1), stop: make(chan struct{}), cancel: cancel}
	go func() {
		for {
			typ, msg, err := s.conn.Read(s.connCtx)
			if err != nil {
				e.readErr <- agent.PictureSocketErr(err)
				return
			}
			select {
			case e.msgs <- agent.PictureMsg{Text: typ == gitea_ws.MessageText, Data: msg}:
			default:
				e.readErr <- agent.ErrTerminalOverflow
				return
			}
		}
	}()
	return e
}

func (e *browserPictureEnd) fail(code string) {
	select {
	case <-e.stop:
	default:
		e.code = code
		close(e.stop)
		time.AfterFunc(pictureCloseGrace, e.cancel)
	}
}

// failed is the code a check stopped it with, "" if none did.
func (e *browserPictureEnd) failed() string {
	select {
	case <-e.stop:
		return e.code
	default:
		return ""
	}
}

func (e *browserPictureEnd) ReadMsg(ctx gocontext.Context) (agent.PictureMsg, error) {
	select {
	case <-e.stop:
		return agent.PictureMsg{}, &agent.PictureEndError{Reason: agent.PictureClosed}
	default:
	}
	select {
	case m := <-e.msgs:
		return m, nil
	case err := <-e.readErr:
		e.readErr <- err
		return agent.PictureMsg{}, err
	case <-e.stop:
		return agent.PictureMsg{}, &agent.PictureEndError{Reason: agent.PictureClosed}
	case <-ctx.Done():
		return agent.PictureMsg{}, ctx.Err()
	}
}

func (e *browserPictureEnd) WriteMsg(ctx gocontext.Context, m agent.PictureMsg) error {
	typ := gitea_ws.MessageBinary
	if m.Text {
		typ = gitea_ws.MessageText
	}
	return e.s.send(ctx, typ, m.Data)
}
