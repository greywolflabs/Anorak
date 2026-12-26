// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	gocontext "context"
	"net/http"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	gitea_ws "github.com/coder/websocket"
)

// AnorakPreviewOpen is another process asking, for a requester it serves, for a connection to a task's app through the
// host control socket this process holds: its first message is the request; this process answers "connected" once
// the host proved the connection, then the connection's bytes go both ways. It never forwards again.
func AnorakPreviewOpen(ctx *context.PrivateContext) {
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	conn.SetReadLimit(4 * 1024)
	readCtx, cancel := gocontext.WithTimeout(ctx, anorakTerminalRequestTimeout)
	typ, b, err := conn.Read(readCtx)
	cancel()
	var req anorak_service.PreviewRequest
	if err != nil || typ != gitea_ws.MessageText || json.Unmarshal(b, &req) != nil || req.Check() != nil {
		_ = conn.Close(gitea_ws.StatusPolicyViolation, "bad request")
		return
	}
	err = anorak_service.RelayPreview(ctx, req, agent.NewPreviewSocketEnd(conn), func() error {
		return conn.Write(ctx, gitea_ws.MessageText, []byte(agent.PreviewConnected))
	})
	anorak_service.ClosePreviewSocket(conn, err)
}

// AnorakPreviewStream is another process carrying here a host's stream for a connection this process waits for,
// answered "connected" once it is one, then the connection's bytes. It never forwards again.
func AnorakPreviewStream(ctx *context.PrivateContext) {
	hostID, err := strconv.ParseInt(ctx.Req.Header.Get(anorak_service.TerminalHostHeader), 10, 64)
	id := ctx.PathParam("conn")
	if err != nil || hostID < 1 || !agent.ValidTerminalAttachment(id) {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	err = anorak_service.AcceptPreviewStream(ctx, hostID, id, agent.NewPreviewSocketEnd(conn), func() error {
		return conn.Write(ctx, gitea_ws.MessageText, []byte(agent.PreviewConnected))
	})
	anorak_service.ClosePreviewSocket(conn, err)
}

// AnorakPictureOpen is another process asking, for a panel's socket it holds, a viewing of a picture from the host
// whose control socket this process holds: the first message is the request, answered "connected" once the host's
// stream came, then the viewing's messages. It never forwards again.
func AnorakPictureOpen(ctx *context.PrivateContext) {
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPictureSocketEnd(conn)
	defer end.Stop()
	readCtx, cancel := gocontext.WithTimeout(ctx, anorakTerminalRequestTimeout)
	typ, b, err := conn.Read(readCtx)
	cancel()
	var req anorak_service.PictureRequest
	if err != nil || typ != gitea_ws.MessageText || len(b) > 4*1024 || json.Unmarshal(b, &req) != nil || req.Check() != nil {
		_ = conn.Close(gitea_ws.StatusPolicyViolation, "bad request")
		return
	}
	err = anorak_service.RelayPicture(ctx, req, end, func() error {
		return conn.Write(ctx, gitea_ws.MessageText, []byte(agent.PreviewConnected))
	})
	anorak_service.ClosePictureSocket(conn, err)
}

// AnorakPictureStream is another process carrying here a host's stream for a viewing this process waits for, answered
// "connected" once it is one, then the viewing's messages. It never forwards again.
func AnorakPictureStream(ctx *context.PrivateContext) {
	hostID, err := strconv.ParseInt(ctx.Req.Header.Get(anorak_service.TerminalHostHeader), 10, 64)
	id := ctx.PathParam("conn")
	if err != nil || hostID < 1 || !agent.ValidTerminalAttachment(id) {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	conn, err := gitea_ws.Accept(ctx.Resp, ctx.Req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPictureSocketEnd(conn)
	defer end.Stop()
	err = anorak_service.AcceptPictureStream(ctx, hostID, id, end, func() error {
		return conn.Write(ctx, gitea_ws.MessageText, []byte(agent.PreviewConnected))
	})
	anorak_service.ClosePictureSocket(conn, err)
}
