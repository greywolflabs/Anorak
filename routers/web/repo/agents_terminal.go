// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"errors"
	"slices"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	gitea_ws "github.com/coder/websocket"
)

// The terminal of docs/anorak/agents.md ("Terminals"): one socket per open terminal, for a person who may use the
// repo's agents, into their own workspace on the repo's host.

const (
	closeTerminalUnavailable gitea_ws.StatusCode = 4503 // the host is offline, busy or slow: reconnect later
	closeTerminalNeedsChange gitea_ws.StatusCode = 4412 // unmapped, no workspace or no terminals: stop until that changes
	closeTerminalBadRequest  gitea_ws.StatusCode = 4400
)

// terminalMay is whether the doer may keep a terminal socket to the repo open: they may run the repo's agents, which
// run on a host that is online, has terminals and maps them, and, once attached, is still the one attached to.
func terminalMay(attached *atomic.Int64) agentsSocketMay {
	return func(ctx gocontext.Context, doer *user_model.User, repo *repo_model.Repository, perm access_model.Permission) (gitea_ws.StatusCode, string) {
		code, reason, host := terminalMayHost(ctx, doer, repo, perm)
		if code == 0 && attached.Load() != 0 && host.ID != attached.Load() {
			return closeAgentsResync, "host_changed" // the reconnect attaches on the repo's host now
		}
		return code, reason
	}
}

func terminalMayHost(ctx gocontext.Context, doer *user_model.User, repo *repo_model.Repository, perm access_model.Permission) (gitea_ws.StatusCode, string, *anorak_model.AgentRunner) {
	ok, err := anorak_service.CanRunAgents(ctx, doer, perm, repo)
	if err != nil {
		return closeAgentsResync, "resync", nil
	}
	if !ok {
		return closeAgentsNotFound, "not found", nil
	}
	host, err := anorak_service.RepoAgentHostFor(ctx, repo, doer.ID)
	switch {
	case err != nil:
		return closeAgentsResync, "resync", nil
	case host == nil:
		return closeTerminalNeedsChange, noHostReason(ctx, repo), nil
	case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionTerminals):
		return closeTerminalNeedsChange, "unsupported", nil
	case !anorak_service.AgentHostOnline(host):
		return closeTerminalUnavailable, "offline", nil
	}
	if ok, err := anorak_service.AgentHostMaps(ctx, host, doer.ID); err != nil {
		return closeAgentsResync, "resync", nil
	} else if !ok {
		return closeTerminalNeedsChange, agent.TerminalFailureUnmapped, nil
	}
	return 0, "", host
}

// noHostReason is why a person has no host for the repo's terminals: the repo has none, or runs its agents in each
// person's own host and they have none yet.
func noHostReason(ctx gocontext.Context, repo *repo_model.Repository) string {
	if personal, err := anorak_service.RepoRunsPersonal(ctx, repo); err == nil && personal {
		return anorak_service.StartNoOwnHost
	}
	return anorak_service.StartNoHost
}

// terminalCloseFor is the close code and reason of a terminal socket whose attachment ended with why.
func terminalCloseFor(why error) (gitea_ws.StatusCode, string) {
	refused, isRefused := errors.AsType[*anorak_service.TerminalRefusedError](why)
	switch {
	case why == nil || errors.Is(why, agent.ErrTerminalEnded):
		return gitea_ws.StatusNormalClosure, ""
	case errors.Is(why, anorak_service.ErrTerminalAway):
		return closeTerminalUnavailable, "offline"
	case errors.Is(why, anorak_service.ErrTerminalBusy):
		return closeTerminalUnavailable, agent.TerminalFailureBusy
	case errors.Is(why, anorak_service.ErrTerminalTimeout):
		return closeTerminalUnavailable, "timeout"
	case errors.Is(why, agent.ErrTerminalOverflow):
		return closeAgentsResync, "overflow"
	case isRefused && (refused.Code == agent.TerminalFailureUnmapped || refused.Code == agent.TerminalFailureNoWorkspace || refused.Code == agent.TerminalFailureInstalling):
		return closeTerminalNeedsChange, refused.Code
	case isRefused:
		return closeTerminalUnavailable, refused.Code
	}
	return gitea_ws.StatusInternalError, "failed"
}

// browserTerminalEnd is the browser's socket as an end of a terminal. It reads ahead from the start, by the
// connection's lifetime, so pings get their answers while the attachment is still being made, which may take a clone,
// and once the pump stops it closes the socket saying why, which ends a read in progress without dropping the
// connection first. Its writes are the socket's sends, which the pump stopping doesn't drop: it closes the socket
// the same way during a write.
type browserTerminalEnd struct {
	s      *agentsSocket
	frames chan browserFrame // read ahead, at most agent.TerminalQueueFrames of them
	queued atomic.Int64      // and their data's bytes, at most agent.TerminalQueueBytes
	closed atomic.Int32      // the reason of the closed frame it sent, 0 before
	e      *agent.TerminalSocketEnd
	ready  func(ctx gocontext.Context) // called once, as the terminal attached, before the browser hears it
}

type browserFrame struct {
	f   agent.TerminalFrame
	err error
}

func newBrowserTerminalEnd(s *agentsSocket) *browserTerminalEnd {
	b := &browserTerminalEnd{s: s, frames: make(chan browserFrame, agent.TerminalQueueFrames), e: agent.NewTerminalSocketEnd(s.conn, agent.ToTerminal)}
	go func() {
		for {
			f, err := b.e.ReadFrame(s.connCtx)
			if b.queued.Add(int64(len(f.Data))) > agent.TerminalQueueBytes {
				s.close(closeAgentsResync, "overflow") // more than a terminal takes before it is there
				return
			}
			select {
			case b.frames <- browserFrame{f, err}:
			default:
				s.close(closeAgentsResync, "overflow")
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return b
}

func (b *browserTerminalEnd) ReadFrame(ctx gocontext.Context) (agent.TerminalFrame, error) {
	stop := gocontext.AfterFunc(ctx, func() { b.s.close(b.closeFor(gocontext.Cause(ctx))) })
	defer stop()
	select {
	case r := <-b.frames:
		b.queued.Add(-int64(len(r.f.Data)))
		return r.f, r.err
	case <-ctx.Done():
		return agent.TerminalFrame{}, gocontext.Cause(ctx)
	}
}

func (b *browserTerminalEnd) WriteFrame(ctx gocontext.Context, f agent.TerminalFrame) error {
	msg, err := agent.EncodeTerminalFrame(f)
	if err != nil {
		return err
	}
	if b.ready != nil && f.Type == agent.TerminalReady {
		b.ready(ctx)
		b.ready = nil
	}
	stop := gocontext.AfterFunc(ctx, func() { b.s.close(b.closeFor(gocontext.Cause(ctx))) })
	defer stop()
	err = b.s.send(ctx, gitea_ws.MessageBinary, msg)
	if err == nil && f.Type == agent.TerminalClosed {
		b.closed.Store(int32(f.Reason))
	}
	return err
}

// closeFor is terminalCloseFor, telling a terminal that closed for falling behind or failing from one that ended.
func (b *browserTerminalEnd) closeFor(why error) (gitea_ws.StatusCode, string) {
	if errors.Is(why, agent.ErrTerminalEnded) {
		switch agent.TerminalCloseReason(b.closed.Load()) {
		case agent.TerminalOverflow:
			return closeAgentsResync, "overflow"
		case agent.TerminalFailed:
			return closeTerminalUnavailable, agent.TerminalFailureError
		}
	}
	return terminalCloseFor(why)
}

// AgentsTerminal attaches the doer to the terminal of their workspace on the repo's host: their project folder, or
// with task, that task's folder as the task's workspace mode has it, on a terminal of rows by cols. Terminal frames go
// both ways, one per binary message: data and resizes from the browser, ready, data and closed to it. The socket
// authenticates with the session only, takes a handshake only from the site's own origin, and closes on a logout or
// within 30 seconds once the session ends or the doer may no longer use the terminal, with the code and reason the page
// shows. A project folder's Terminal, once attached, is opened from that task, which then shows the app the folder's
// Terminal runs; again is a page's own reconnect, which opens nothing.
func AgentsTerminal(ctx *context.Context) {
	repo := ctx.Repo.Repository
	taskIndex, rows, cols := ctx.FormInt64("task"), ctx.FormInt("rows"), ctx.FormInt("cols")
	var attached atomic.Int64
	s := openAgentsSocket(ctx, terminalMay(&attached), agentsSocketOptions{ownReads: true, sameOrigin: true})
	if s == nil {
		return
	}
	defer s.done()
	req := anorak_service.TerminalRequest{Person: ctx.Doer.ID, Repo: repo.ID, Kind: agent.WorkspaceProjectFolder, Rows: rows, Cols: cols}
	var task *anorak_model.AgentTask
	if taskIndex > 0 {
		var has bool
		var err error
		task, has, err = anorak_model.GetAgentTask(ctx, repo.ID, taskIndex)
		if err != nil || !has || anorak_service.ServerDriven(task) { // a node task's copy is its pipeline run's alone, and a pull request's task has none
			s.close(closeAgentsNotFound, "not found")
			return
		}
		if task.WorkspaceMode.OrDefault() == agent.WorkspaceWorktree {
			req.Kind, req.Task = agent.WorkspaceBuild, taskIndex
		}
	}
	host, err := anorak_service.RepoAgentHostFor(ctx, repo, ctx.Doer.ID)
	if err != nil || host == nil {
		s.close(closeTerminalNeedsChange, noHostReason(ctx, repo))
		return
	}
	req.Host = host.ID
	if req.Check() != nil {
		s.close(closeTerminalBadRequest, "bad request")
		return
	}
	attached.Store(host.ID)
	var opened func(gocontext.Context)
	if req.Kind == agent.WorkspaceProjectFolder && !ctx.FormBool("again") {
		opened = func(ctx gocontext.Context) {
			ctx, cancel := gocontext.WithTimeout(gocontext.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := anorak_service.NoteFolderTerminalOpened(ctx, host, req.Person, req.Repo, task); err != nil {
				log.Error("note that user %d opened the terminal of their folder of repo %d: %v", req.Person, req.Repo, err)
			}
		}
	}
	carryTerminal(s, req, opened)
}

// carryTerminal carries the terminal req asks for on the socket until either ends, and closes the socket saying why. It
// calls ready, if any, once the terminal attached.
func carryTerminal(s *agentsSocket, req anorak_service.TerminalRequest, ready func(gocontext.Context)) {
	end := newBrowserTerminalEnd(s) // its reads answer the pings below
	end.ready = ready
	s.guard()
	go func() { // a browser gone without a word, while its terminal is quiet, is found within a ping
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
	err := anorak_service.OpenTerminal(s.ctx, req, end)
	code, reason := end.closeFor(err)
	_, peerClosed := errors.AsType[gitea_ws.CloseError](err)
	if code == gitea_ws.StatusInternalError && !peerClosed && !errors.Is(err, gocontext.Canceled) { // the page only says "interrupted"
		log.Warn("terminal of user %d in repo %d on host %d failed: %v", req.Person, req.Repo, req.Host, err)
	}
	s.close(code, reason)
}
