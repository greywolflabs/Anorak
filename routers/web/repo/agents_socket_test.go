// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	gocontext "context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	gitea_ws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// smallBuffers bounds a connection's socket buffers, which the kernel otherwise grows.
func smallBuffers(t *testing.T, c net.Conn) net.Conn {
	if tc, ok := c.(*net.TCPConn); ok {
		assert.NoError(t, tc.SetReadBuffer(64*1024)) // assert: the server accepts on its own goroutine
		assert.NoError(t, tc.SetWriteBuffer(64*1024))
	}
	return c
}

type smallBuffersListener struct {
	net.Listener
	t *testing.T
}

func (l smallBuffersListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return smallBuffers(l.t, c), nil
}

func TestAgentsSocketSendOutlastsItsContext(t *testing.T) {
	big := make([]byte, 4*1024*1024) // far more than the bounded buffers, so the write waits on the reader
	started, cancelled := make(chan struct{}), make(chan struct{})
	sent := make(chan error, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := gitea_ws.Accept(w, r, nil)
		if err != nil {
			return
		}
		connCtx, cancelRead := gocontext.WithCancel(r.Context())
		s := &agentsSocket{conn: conn, connCtx: connCtx, cancelRead: cancelRead, closing: make(chan struct{}), closed: make(chan struct{})}
		s.ctx, s.stop = gocontext.WithCancel(connCtx)
		defer conn.CloseNow()
		defer cancelRead()
		writeCtx, cancel := gocontext.WithTimeout(s.ctx, time.Minute)
		go func() {
			select {
			case <-started:
			case <-writeCtx.Done(): // the handler returned before the client got that far
				return
			}
			cancel() // as a pump stops while its write is on the way
			close(cancelled)
		}()
		sent <- s.send(writeCtx, gitea_ws.MessageBinary, big)
		s.close(closeAgentsResync, "overflow")
	}))
	srv.Listener = smallBuffersListener{srv.Listener, t}
	srv.Start()
	defer srv.Close()

	dial := func(ctx gocontext.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return smallBuffers(t, c), nil
	}
	client := &http.Client{Transport: &http.Transport{DialContext: dial}}
	conn, resp, err := gitea_ws.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &gitea_ws.DialOptions{HTTPClient: client})
	require.NoError(t, err)
	defer conn.CloseNow()
	if resp.Body != nil {
		_ = resp.Body.Close()
	}
	conn.SetReadLimit(-1)
	_, r, err := conn.Reader(t.Context())
	require.NoError(t, err)
	close(started)
	<-cancelled
	n, err := io.Copy(io.Discard, r)
	require.NoError(t, err, "the connection stays")
	assert.EqualValues(t, len(big), n)
	require.NoError(t, <-sent)
	_, _, err = conn.Read(t.Context())
	assert.Equal(t, closeAgentsResync, gitea_ws.CloseStatus(err), "and the close says why")
}

func TestOriginHost(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Example.com:443/sub/": "example.com",
		"http://example.com:80/":       "example.com",
		"http://example.com:443/":      "example.com:443",
		"https://[::1]:443/":           "[::1]",
		"http://localhost:3000/":       "localhost:3000",
	} {
		u, err := url.Parse(raw)
		require.NoError(t, err)
		assert.Equal(t, want, originHost(u), raw)
	}
}

// TestOriginPattern: behind a proxy that hands on another Host, the socket takes ROOT_URL's origin, IPv6 too
func TestOriginPattern(t *testing.T) {
	for _, root := range []string{"https://[::1]:443/", "http://Example.com:80/"} {
		app, err := url.Parse(root)
		require.NoError(t, err)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c, err := gitea_ws.Accept(w, r, &gitea_ws.AcceptOptions{OriginPatterns: []string{originPattern(app)}}); err == nil {
				_ = c.Close(gitea_ws.StatusNormalClosure, "")
			}
		}))
		dial := func(origin string) error {
			c, resp, err := gitea_ws.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), &gitea_ws.DialOptions{HTTPHeader: http.Header{"Origin": {origin}}})
			if resp != nil && resp.Body != nil {
				_ = resp.Body.Close()
			}
			if err == nil {
				_ = c.CloseNow()
			}
			return err
		}
		assert.NoError(t, dial(app.Scheme+"://"+originHost(app)), root)
		assert.Error(t, dial(app.Scheme+"://evil.example"), root)
		srv.Close()
	}
}
