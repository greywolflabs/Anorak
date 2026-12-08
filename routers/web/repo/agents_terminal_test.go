// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// gatedConn holds its next write once armed, until the gate opens.
type gatedConn struct {
	net.Conn
	armed      atomic.Bool
	held, gate chan struct{}
}

func (c *gatedConn) Write(p []byte) (int, error) {
	if c.armed.CompareAndSwap(true, false) {
		close(c.held)
		<-c.gate
	}
	return c.Conn.Write(p)
}

type gatedListener struct {
	net.Listener
	conns chan *gatedConn
}

func (l gatedListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	g := &gatedConn{Conn: c, held: make(chan struct{}), gate: make(chan struct{})}
	l.conns <- g
	return g, nil
}

func TestBrowserTerminalEndClosesWhenItsPumpStopsMidWrite(t *testing.T) {
	data := strings.Repeat("x", agent.MaxTerminalData)
	conns := make(chan *gatedConn, 1)
	written := make(chan error, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := gitea_ws.Accept(w, r, nil)
		if err != nil {
			return
		}
		gated := <-conns
		connCtx, cancelRead := gocontext.WithCancel(r.Context())
		s := &agentsSocket{conn: conn, connCtx: connCtx, cancelRead: cancelRead, closing: make(chan struct{}), closed: make(chan struct{})}
		s.ctx, s.stop = gocontext.WithCancel(connCtx)
		defer conn.CloseNow()
		defer cancelRead()
		end := newBrowserTerminalEnd(s)
		pumpCtx, stopPump := gocontext.WithCancelCause(connCtx)
		defer stopPump(nil)
		writeCtx, stopWrite := gocontext.WithTimeout(pumpCtx, time.Minute)
		defer stopWrite()
		gated.armed.Store(true)
		go func() {
			written <- end.WriteFrame(writeCtx, agent.TerminalFrame{Type: agent.TerminalData, Data: []byte(data)})
		}()
		select {
		case <-gated.held:
		case <-time.After(10 * time.Second): // the write never reached the connection, which the client reports
			return
		}
		stopPump(agent.ErrTerminalOverflow) // as the other way falls behind while this write is on its way
		close(gated.gate)
		select {
		case <-s.closed:
		case <-time.After(10 * time.Second):
		}
	}))
	srv.Listener = gatedListener{srv.Listener, conns}
	srv.Start()
	defer srv.Close()

	ctx, cancel := gocontext.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, resp, err := gitea_ws.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	require.NoError(t, err)
	defer conn.CloseNow()
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	conn.SetReadLimit(agent.MaxTerminalStreamMessage)
	_, msg, err := conn.Read(ctx)
	require.NoError(t, err, "the connection stays for the frame on its way")
	f, err := agent.DecodeTerminalFrame(msg)
	require.NoError(t, err)
	assert.Equal(t, data, string(f.Data))
	require.NoError(t, <-written)
	_, _, err = conn.Read(ctx)
	assert.Equal(t, closeAgentsResync, gitea_ws.CloseStatus(err), "and the pump's end closes the socket, saying why")
}
