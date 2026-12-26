// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hostApp is an app run on a loopback port, counting the requests it answers.
type hostApp struct {
	port int
	hits atomic.Int64
}

func newHostApp(t *testing.T) *hostApp {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	a := &hostApp{port: int(netip.MustParseAddrPort(l.Addr().String()).Port())}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		a.hits.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = fmt.Fprint(w, "<!doctype html><title>app</title>ok")
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return a
}

func (a *hostApp) rules() Rules {
	return Rules{
		AppPorts: func() []int { return []int{a.port} },
		DialApp: func(ctx context.Context, port int) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", "127.0.0.1:"+strconv.Itoa(port))
		},
		Alive: func() string { return "" },
	}
}

// TestPreviewBrowserHostPictures opens pictures in real boxes: a second run's picture takes the spare the first one
// left and reaches only its own run's port, an unwatched picture closes, and the spare stops once idle. The timers
// are seconds here where the host's are a minute and ten.
func TestPreviewBrowserHostPictures(t *testing.T) {
	launch, version := testLaunch(t)
	ctx := t.Context()
	first, second := newHostApp(t), newHostApp(t)

	var mu sync.Mutex
	var boxes []*Browser
	var closed []string
	m := &Pictures{
		Max: agent.DefaultPictures, Unwatched: 3 * time.Second, Idle: 4 * time.Second,
		Start: func(ctx context.Context, _ string, events func(Event)) (*Browser, error) {
			b, err := Start(ctx, launch, os.Getuid(), 1, version, events)
			if err == nil {
				mu.Lock()
				boxes = append(boxes, b)
				mu.Unlock()
			}
			return b, err
		},
		Resolve:     func(context.Context, string) ([]netip.Addr, error) { return nil, ErrRefused },
		Dial:        func(context.Context, netip.AddrPort) (net.Conn, error) { return nil, ErrRefused },
		Own:         func() []netip.Addr { return nil },
		Server:      func() []netip.AddrPort { return nil },
		HostAcquire: func() (func(), bool) { return func() {}, true },
		Closed: func(pic, code string) {
			mu.Lock()
			closed = append(closed, pic+":"+code)
			mu.Unlock()
		},
	}
	m.Begin(ctx)
	defer m.Stop()
	started := func() int { mu.Lock(); defer mu.Unlock(); return len(boxes) }
	view := agent.PictureView{Width: 800, Height: 600, Ratio: 1}

	p1, err := m.Open(ctx, Opening{Pic: "p1", Person: "1", Account: "me", Port: first.port, Path: "/", View: view, Rules: first.rules()})
	require.NoError(t, err)
	require.True(t, m.Attach("p1"))
	require.Eventually(t, func() bool { return first.hits.Load() > 0 }, 30*time.Second, 100*time.Millisecond)
	require.Eventually(t, func() bool { return started() == 2 }, 30*time.Second, 100*time.Millisecond, "the spare")
	m.Close("p1", CloseServer)
	<-p1.box.b.Done()
	hits := first.hits.Load()

	p2, err := m.Open(ctx, Opening{Pic: "p2", Person: "1", Account: "me", Port: second.port, Path: "/", View: view, Rules: second.rules()})
	require.NoError(t, err)
	mu.Lock()
	spare := boxes[1]
	mu.Unlock()
	assert.Same(t, spare, p2.box.b, "the second run's picture takes the spare")
	require.True(t, m.Attach("p2"))
	var res struct {
		Result struct {
			Value string `json:"value"`
		} `json:"result"`
	}
	fetch := func(port int) string {
		expr := fmt.Sprintf(`fetch("http://localhost:%d/").then(r => "status " + r.status, e => "failed")`, port)
		require.NoError(t, p2.CDP().Call(ctx, p2.Tab().Session, "Runtime.evaluate", map[string]any{"expression": expr, "awaitPromise": true, "returnByValue": true}, &res))
		return res.Result.Value
	}
	require.Eventually(t, func() bool { return second.hits.Load() > 0 }, 30*time.Second, 100*time.Millisecond)
	assert.Equal(t, "status 200", fetch(second.port))
	assert.Equal(t, "failed", fetch(first.port), "the first run's port, through the reused box")
	assert.Equal(t, hits, first.hits.Load())

	m.Detach("p2")
	require.Eventually(t, func() bool { mu.Lock(); defer mu.Unlock(); return len(closed) == 2 }, 10*time.Second, 100*time.Millisecond)
	mu.Lock()
	assert.Equal(t, []string{"p1:" + CloseServer, "p2:" + CloseUnwatched}, closed)
	last := boxes[len(boxes)-1]
	mu.Unlock()
	select {
	case <-last.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("the spare didn't stop once the account was idle")
	}
	assert.Zero(t, m.Count())
}
