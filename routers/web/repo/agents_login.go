// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	gitea_ws "github.com/coder/websocket"
)

// signInMay is who may sign in to an engine on the host a sign-in socket names: the doer, while the instance's policy
// lets them use agents, on a host they may sign in on (anorak_service.MaySignInOnHost) that offers sign-in terminals,
// runs the engine and is online. Whether another host exists, offers sign-in or is online isn't the doer's to learn:
// for a host they may not sign in on, whatever else holds, the answer is unmapped.
func signInMay(hostID int64, engine string) agentsSocketMay {
	return func(ctx gocontext.Context, doer *user_model.User, _ *repo_model.Repository, _ access_model.Permission) (gitea_ws.StatusCode, string) {
		if ok, err := anorak_service.CanConnectAgents(ctx, doer); err != nil {
			return closeAgentsResync, "resync"
		} else if !ok {
			return closeAgentsNotFound, "not found"
		}
		host, has, err := db.GetByID[anorak_model.AgentRunner](ctx, hostID)
		if err != nil {
			return closeAgentsResync, "resync"
		}
		may := false
		if has {
			if may, err = anorak_service.MaySignInOnHost(ctx, host, doer); err != nil {
				return closeAgentsResync, "resync"
			}
		}
		switch {
		case !may:
			return closeTerminalNeedsChange, agent.TerminalFailureUnmapped
		case !slices.Contains(host.Capabilities.Extensions, agent.ExtensionEngineLogin) ||
			!slices.ContainsFunc(host.Capabilities.Engines, func(e agent.EngineInfo) bool { return e.Name == engine }):
			return closeTerminalNeedsChange, "unsupported"
		case !anorak_service.AgentHostOnline(host):
			return closeTerminalUnavailable, "offline"
		}
		return 0, ""
	}
}

// AgentsSignIn runs the doer's sign-in to an engine, or sign-out, on a host that maps them: the engine's own program,
// which the host picks, on a terminal of rows by cols, carried as a workspace's terminal is
//. The socket authenticates with the session only, takes a
// handshake only from the site's own origin, and closes on a logout or within 30 seconds once the doer may no longer
// sign in there.
func AgentsSignIn(ctx *context.Context) {
	hostID, engine, action := ctx.FormInt64("host"), ctx.FormString("engine"), ctx.FormString("action")
	s := openAgentsSocket(ctx, signInMay(hostID, engine), agentsSocketOptions{ownReads: true, sameOrigin: true, repoless: true})
	if s == nil {
		return
	}
	defer s.done()
	req := anorak_service.TerminalRequest{
		Host: hostID, Person: ctx.Doer.ID, Rows: ctx.FormInt("rows"), Cols: ctx.FormInt("cols"),
		Login: &agent.TerminalLogin{Engine: engine, Action: action},
	}
	if req.Check() != nil {
		s.close(closeTerminalBadRequest, "bad request")
		return
	}
	carryTerminal(s, req, nil)
}
