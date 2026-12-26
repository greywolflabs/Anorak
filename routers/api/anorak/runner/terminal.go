// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"

	gitea_ws "github.com/coder/websocket"
	"github.com/go-chi/chi/v5"
)

// Close codes of a host's terminal control socket.
const (
	closeControlProtocol gitea_ws.StatusCode = 4400 // a message the protocol doesn't allow
	closeControlRefused  gitea_ws.StatusCode = 4401 // the host's credentials or state no longer allow it
	closeControlHeld     gitea_ws.StatusCode = 4409 // another connection of the host holds its control
	closeControlLost     gitea_ws.StatusCode = 4410 // this connection's claim of the control was lost
)

// TerminalControlPing is how often the server pings a host's control socket, each ping answered within half of it,
// and TerminalControlCheck how often it checks the host's credentials and state again. Tests shorten them.
var (
	TerminalControlPing  = 10 * time.Second
	TerminalControlCheck = 25 * time.Second
)

const (
	terminalControlHelloTimeout = 10 * time.Second
	terminalControlCheckTimeout = 3 * time.Second
)

// terminalControl serves a host's terminal control socket (docs/anorak/agents.md, "Terminal relay"): it claims the
// host's control for this process, refusing while another connection holds it, says hello with the claim's
// generation, and keeps the socket while the claim holds, the host answers its pings and its credentials and state
// still allow it. The claim is released when the socket ends.
func terminalControl(w http.ResponseWriter, req *http.Request) {
	host := runnerOf(req)
	conn, err := gitea_ws.Accept(w, req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	conn.SetReadLimit(agent.MaxTerminalControlMessage)

	control, err := anorak_service.ClaimTerminalControl(req.Context(), host.ID)
	if errors.Is(err, anorak_service.ErrTerminalControlHeld) {
		_ = conn.Close(closeControlHeld, "held by another connection")
		return
	}
	if err != nil {
		_ = conn.Close(gitea_ws.StatusTryAgainLater, "try again")
		return
	}
	defer control.Release() // also on the paths that drop the connection without a close
	// The connection's reads, writes and pings go by its own lifetime, not the claim's: cancelling a read in progress
	// drops the connection, which would beat the close that says why.
	connCtx, endConn := context.WithCancel(req.Context())
	defer endConn()
	// the claim goes first, so a peer that never answers the close handshake doesn't keep it
	closeWith := func(code gitea_ws.StatusCode, reason string) {
		control.Release()
		_ = conn.Close(code, reason)
	}

	helloCtx, cancel := context.WithTimeout(connCtx, terminalControlHelloTimeout)
	hello, err := readControl(helloCtx, conn)
	cancel()
	if err != nil {
		closeControlFor(closeWith, err)
		return
	}
	if hello.CheckHostHello() != nil || hello.Protocol < agent.TerminalControlProtocol {
		closeWith(closeControlProtocol, "bad hello")
		return
	}
	if writeControl(connCtx, conn, &agent.TerminalControlMessage{Type: agent.TerminalHello, Protocol: agent.TerminalControlProtocol, Generation: control.Generation}) != nil {
		return
	}

	// by the connection's lifetime too: a requester giving up mid-write mustn't drop the host's whole socket
	release := anorak_service.HoldTerminalControl(control, func(_ context.Context, m *agent.TerminalControlMessage) error {
		return writeControl(connCtx, conn, m)
	})
	defer release()
	readErr := make(chan error, 1)
	go func() { // reading also takes in the host's pongs
		for {
			m, err := readControl(connCtx, conn)
			if err == nil && m.CheckFailed() != nil && m.CheckAck() != nil && m.CheckAppFailed() != nil {
				err = agent.ErrTerminalControl
			}
			if err != nil {
				readErr <- err
				return
			}
			if m.Type == agent.AppOpenFailed {
				anorak_service.PreviewAppMessage(host.ID, m)
			} else {
				anorak_service.TerminalAttachMessage(host.ID, m)
			}
		}
	}()
	uuid := req.Header.Get(agent.RunnerUUIDHeader)
	token, _ := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	ping, check := time.NewTicker(TerminalControlPing), time.NewTicker(TerminalControlCheck)
	defer ping.Stop()
	defer check.Stop()
	shutdown := graceful.GetManager().ShutdownContext().Done()
	for {
		select {
		case <-control.Context().Done():
			closeWith(closeControlLost, "claim lost")
			return
		case <-shutdown:
			closeWith(gitea_ws.StatusGoingAway, "shutting down")
			return
		case err := <-readErr:
			closeControlFor(closeWith, err)
			return
		case <-ping.C:
			pingCtx, cancel := context.WithTimeout(connCtx, TerminalControlPing/2)
			err := conn.Ping(pingCtx)
			cancel()
			if err != nil {
				return // the deferred release frees the claim at once
			}
		case <-check.C:
			checkCtx, cancel := context.WithTimeout(control.Context(), terminalControlCheckTimeout)
			current, err := anorak_service.AuthenticateRunner(checkCtx, uuid, token)
			allowed := err == nil && current.Active() && anorak_service.AgentsOn(checkCtx)
			cancel()
			if !allowed {
				closeWith(closeControlRefused, "refused")
				return
			}
		}
	}
}

// readControl reads one control message, which must be JSON text.
func readControl(ctx context.Context, conn *gitea_ws.Conn) (*agent.TerminalControlMessage, error) {
	typ, b, err := conn.Read(ctx)
	if err != nil {
		return nil, err
	}
	var m agent.TerminalControlMessage
	if typ != gitea_ws.MessageText || json.Unmarshal(b, &m) != nil {
		return nil, agent.ErrTerminalControl
	}
	return &m, nil
}

func writeControl(ctx context.Context, conn *gitea_ws.Conn, m *agent.TerminalControlMessage) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, terminalControlHelloTimeout)
	defer cancel()
	return conn.Write(writeCtx, gitea_ws.MessageText, b)
}

// closeControlFor closes the socket after a read failed: as a protocol error for a message the protocol doesn't allow,
// and without a close of its own when the connection itself failed.
func closeControlFor(closeWith func(gitea_ws.StatusCode, string), err error) {
	if errors.Is(err, agent.ErrTerminalControl) {
		closeWith(closeControlProtocol, "unexpected message")
	}
}

// terminalStream takes the host's stream of an attachment the server asked it for: one terminal frame per binary
// message, carried to the attachment's requester wherever the host's control socket is held.
func terminalStream(w http.ResponseWriter, req *http.Request) {
	host, attachment := runnerOf(req), chi.URLParam(req, "attachment")
	if !agent.ValidTerminalAttachment(attachment) {
		http.NotFound(w, req)
		return
	}
	conn, err := gitea_ws.Accept(w, req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer conn.CloseNow() //nolint:errcheck // best-effort close
	err = anorak_service.TerminalStream(req.Context(), host.ID, attachment, agent.NewTerminalSocketEnd(conn, agent.FromTerminal))
	anorak_service.CloseTerminalSocket(conn, err)
}

// previewStream takes the host's stream of a preview's connection the server asked it for, once the host proved the
// connection is the app's, or of an app's output: the bytes as binary messages, carried to its requester wherever the host's
// control socket is held.
func previewStream(w http.ResponseWriter, req *http.Request) {
	host, conn := runnerOf(req), chi.URLParam(req, "conn")
	if !agent.ValidTerminalAttachment(conn) {
		http.NotFound(w, req)
		return
	}
	ws, err := gitea_ws.Accept(w, req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer ws.CloseNow() //nolint:errcheck // best-effort close
	err = anorak_service.PreviewStream(req.Context(), host.ID, conn, agent.NewPreviewSocketEnd(ws))
	anorak_service.ClosePreviewSocket(ws, err)
}

// pictureStream takes the host's stream of a picture's viewing it was asked for, carried to the panel.
func pictureStream(w http.ResponseWriter, req *http.Request) {
	host, conn := runnerOf(req), chi.URLParam(req, "conn")
	if !agent.ValidTerminalAttachment(conn) {
		http.NotFound(w, req)
		return
	}
	ws, err := gitea_ws.Accept(w, req, nil)
	if err != nil {
		return // Accept answered the request
	}
	defer ws.CloseNow() //nolint:errcheck // best-effort close
	end := agent.NewPictureSocketEnd(ws)
	defer end.Stop()
	err = anorak_service.PictureStream(req.Context(), host.ID, conn, end)
	anorak_service.ClosePictureSocket(ws, err)
}
