// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	gocontext "context"
	"net/http"
	"strconv"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	gitea_ws "github.com/coder/websocket"
)

const anorakTerminalRequestTimeout = 10 * time.Second

// AnorakTerminalOpen is another process asking, for a browser it serves, for an attachment through the host control
// socket this process holds: its first message is the request, then terminal frames go both ways. It never forwards
// again.
func AnorakTerminalOpen(ctx *context.PrivateContext) {
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	conn.SetReadLimit(4 * 1024)
	readCtx, cancel := gocontext.WithTimeout(ctx, anorakTerminalRequestTimeout)
	typ, b, err := conn.Read(readCtx)
	cancel()
	var req anorak_service.TerminalRequest
	if err != nil || typ != gitea_ws.MessageText || json.Unmarshal(b, &req) != nil || req.Check() != nil {
		_ = conn.Close(gitea_ws.StatusPolicyViolation, "bad request")
		return
	}
	err = anorak_service.RelayTerminal(ctx, req, agent.NewTerminalSocketEnd(conn, agent.ToTerminal))
	anorak_service.CloseTerminalSocket(conn, err)
}

// AnorakTerminalStream is another process carrying here a host's stream for an attachment this process waits for.
// It never forwards again.
func AnorakTerminalStream(ctx *context.PrivateContext) {
	hostID, err := strconv.ParseInt(ctx.Req.Header.Get(anorak_service.TerminalHostHeader), 10, 64)
	attachment := ctx.PathParam("attachment")
	if err != nil || hostID < 1 || !agent.ValidTerminalAttachment(attachment) {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	err = anorak_service.AcceptTerminalStream(ctx, hostID, attachment, agent.NewTerminalSocketEnd(conn, agent.FromTerminal))
	anorak_service.CloseTerminalSocket(conn, err)
}
