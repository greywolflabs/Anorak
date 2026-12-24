// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"errors"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/session"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/pubsub"

	gitea_ws "github.com/coder/websocket"
)

// The live updates of docs/anorak/agents.md ("Live updates"): one socket per open task, for signed-in code readers.

const (
	agentsLiveTimeout = 10 * time.Second

	closeAgentsUnauthenticated gitea_ws.StatusCode = 3000 // as /-/ws: signed out, stop reconnecting
	closeAgentsNotFound        gitea_ws.StatusCode = 4404 // no such task, or no access to it: stop reconnecting
	closeAgentsResync          gitea_ws.StatusCode = 4409 // a message was missed: reconnect and replay from the API
)

// AgentsLiveInterval is how often the socket pings and sends the head, and AgentsLiveCheckInterval how often it
// re-checks the session and access. With AgentsLiveCheckTimeout bounding a check and agentsLiveCloseTimeout the close,
// a lost access closes the socket within 30 seconds. Tests shorten them, and replace AgentsLiveSessionExists.
var (
	AgentsLiveInterval      = 30 * time.Second
	AgentsLiveCheckInterval = 25 * time.Second
	AgentsLiveCheckTimeout  = 3 * time.Second
	AgentsLiveSessionExists = session.Exists
)

// AgentsLiveAfterSubscribe lets a test write between a socket's subscription and its head.
var AgentsLiveAfterSubscribe func()

const agentsLiveCloseTimeout = time.Second

type agentsLiveAction int

const (
	agentsLiveDrop agentsLiveAction = iota
	agentsLiveForward
	agentsLiveResync
)

// agentsLiveFilter passes each durable event once and in order, from the head the socket joined at, and live-only
// events no older than what was sent. A durable event that skips a seq means the broker missed one.
type agentsLiveFilter struct {
	last     int64
	seenHead int64
}

func (f *agentsLiveFilter) message(msg []byte) agentsLiveAction {
	var m struct {
		Type  string `json:"type"`
		Seq   int64  `json:"seq"`
		After int64  `json:"after"`
	}
	if json.Unmarshal(msg, &m) != nil {
		return agentsLiveDrop
	}
	switch {
	case m.Type == "git" || m.Type == "context" || m.Type == "state": // the task's branch moved, its session's context window, or a change with no event
		return agentsLiveForward
	case m.Seq == 0 && m.After >= f.last:
		return agentsLiveForward
	case m.Seq == 0 || m.Seq <= f.last:
		return agentsLiveDrop
	case m.Seq == f.last+1:
		f.last = m.Seq
		return agentsLiveForward
	default:
		return agentsLiveResync
	}
}

// head takes the journal head of a check and reports whether an event the previous check already knew of never
// arrived, such as a dropped final event.
func (f *agentsLiveFilter) head(seq int64) bool {
	behind := f.last < f.seenHead
	f.seenHead = seq
	return behind
}

// AgentsLive streams a task's durable events and live deltas. It sends {"type":"ready","head":N} once subscribed, so
// the client fetches the events up to N from the API, then every event above it, and {"type":"head","seq":N} at every
// check. The socket authenticates with the session only, closes on a logout, and closes within 30 seconds once the
// session ends or the doer can no longer read the task.
func AgentsLive(ctx *context.Context) {
	index := ctx.PathParamInt64("index")
	s := openAgentsSocket(ctx, func(checkCtx gocontext.Context, _ *user_model.User, repo *repo_model.Repository, perm access_model.Permission) (gitea_ws.StatusCode, string) {
		if index <= 0 || !anorak_service.CanReadAgents(checkCtx, perm) {
			return closeAgentsNotFound, "not found"
		}
		if hidden, err := anorak_service.AgentTaskHidden(checkCtx, perm, repo.ID, index); err != nil {
			return gitea_ws.StatusTryAgainLater, "try again"
		} else if hidden {
			return closeAgentsNotFound, "not found"
		}
		return 0, ""
	}, agentsSocketOptions{})
	if s == nil {
		return
	}
	defer s.done()
	repo := ctx.Repo.Repository

	subCtx, cancelSub := gocontext.WithTimeout(ctx, agentsLiveTimeout)
	events, cancelEvents, err := pubsub.DefaultBroker.SubscribeStrict(subCtx, anorak_service.AgentTaskTopic(repo.ID, index))
	cancelSub()
	if err != nil {
		s.close(gitea_ws.StatusTryAgainLater, "try again")
		return
	}
	defer cancelEvents()
	if AgentsLiveAfterSubscribe != nil {
		AgentsLiveAfterSubscribe()
	}

	task, err := anorak_service.GetAgentTask(ctx, repo, index)
	if err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok && ae.Status == http.StatusNotFound {
			s.close(closeAgentsNotFound, "not found")
		} else {
			s.close(gitea_ws.StatusTryAgainLater, "try again") // gone is for good; this may pass
		}
		return
	}
	hider, err := anorak_service.NewReaderHider(ctx, repo.ID, ctx.Doer)
	if err != nil {
		s.close(gitea_ws.StatusTryAgainLater, "try again")
		return
	}
	filter := &agentsLiveFilter{last: task.HeadSeq, seenHead: task.HeadSeq}
	if !s.writeJSON(map[string]any{"type": "ready", "head": task.HeadSeq}) {
		return
	}
	s.guard()

	ticker := time.NewTicker(AgentsLiveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			if !s.ping() {
				return
			}
			task, has, err := anorak_model.GetAgentTask(s.ctx, repo.ID, index) // the projection, which events are published after
			if err != nil {
				s.close(closeAgentsResync, "resync")
				return
			}
			if !has {
				s.close(closeAgentsNotFound, "not found")
				return
			}
			if filter.head(task.HeadSeq) {
				s.close(closeAgentsResync, "resync")
				return
			}
			if !s.writeJSON(map[string]any{"type": "head", "seq": task.HeadSeq}) {
				return
			}
		case payload, ok := <-events:
			if !ok {
				s.close(closeAgentsResync, "resync")
				return
			}
			switch filter.message(payload) {
			case agentsLiveForward:
				if !s.write(hider.Payload(ctx, payload)) {
					return
				}
			case agentsLiveResync:
				s.close(closeAgentsResync, "resync")
				return
			}
		}
	}
}
