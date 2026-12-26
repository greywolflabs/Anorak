// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// linkApp is an app whose start page is one big link to /next, where typing names the page.
func linkApp(t *testing.T) *hostApp {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	a := &hostApp{port: int(netip.MustParseAddrPort(l.Addr().String()).Port())}
	mux := http.NewServeMux()
	mux.HandleFunc("/next", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>Next</title><input autofocus oninput="document.title = this.value">`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		a.hits.Add(1)
		_, _ = w.Write([]byte(`<!doctype html><title>Start</title><style>body{margin:0}a{display:block;height:100vh}</style><a href="/next">next</a>`))
	})
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return a
}

// TestPreviewBrowserHostStream views a picture in a real box as a panel would: frames at the panel's view, a click
// that follows a link and the address and title it lands on, typing, going back, a capture and a new view.
func TestPreviewBrowserHostStream(t *testing.T) {
	launch, version := testLaunch(t)
	ctx := t.Context()
	app := linkApp(t)
	m := &Pictures{
		Max: agent.DefaultPictures, Unwatched: time.Minute, Idle: time.Minute,
		Start: func(ctx context.Context, _ string, events func(Event)) (*Browser, error) {
			return Start(ctx, launch, os.Getuid(), 1, version, events)
		},
		Resolve:     func(context.Context, string) ([]netip.Addr, error) { return nil, ErrRefused },
		Dial:        func(context.Context, netip.AddrPort) (net.Conn, error) { return nil, ErrRefused },
		Own:         func() []netip.Addr { return nil },
		Server:      func() []netip.AddrPort { return nil },
		HostAcquire: func() (func(), bool) { return func() {}, true },
		Closed:      func(string, string) {},
	}
	m.Begin(ctx)
	defer m.Stop()
	view := agent.PictureView{Width: 800, Height: 600, Ratio: 1}
	p, err := m.Open(ctx, Opening{Pic: "p1", Person: "1", Account: "me", Port: app.port, Path: "/", View: view, Rules: app.rules(), Key: "k"})
	require.NoError(t, err)
	v, err := m.View(ctx, p, view)
	require.NoError(t, err)
	defer v.Close()

	write := func(pm agent.PictureMessage) {
		b, err := json.Marshal(pm)
		require.NoError(t, err)
		require.NoError(t, v.WriteMsg(ctx, agent.PictureMsg{Text: true, Data: b}))
	}
	// wait reads until each of wants has seen what it waits for, in any order
	wait := func(what string, wants ...func(*agent.PictureImage, *agent.PictureMessage) bool) {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for len(wants) > 0 {
			msg, err := v.ReadMsg(rctx)
			require.NoError(t, err, what)
			var img *agent.PictureImage
			var pm *agent.PictureMessage
			if msg.Text {
				pm, err = agent.ParsePictureMessage(msg.Data, false)
			} else {
				img, err = agent.DecodePictureImage(msg.Data)
			}
			require.NoError(t, err, what)
			wants = slices.DeleteFunc(wants, func(want func(*agent.PictureImage, *agent.PictureMessage) bool) bool { return want(img, pm) })
		}
	}
	at := func(path, title string) func(*agent.PictureImage, *agent.PictureMessage) bool {
		return func(_ *agent.PictureImage, pm *agent.PictureMessage) bool {
			return pm != nil && pm.T == agent.PictureMsgAt && pm.Path == path && pm.Title == title
		}
	}
	frameOf := func(w, h int) func(*agent.PictureImage, *agent.PictureMessage) bool {
		return func(img *agent.PictureImage, _ *agent.PictureMessage) bool {
			return img != nil && img.Kind == agent.PictureKindFrame && img.Width == w && img.Height == h
		}
	}

	wait("the start page and its frame", at("/", "Start"), frameOf(800, 600))
	write(agent.PictureMessage{T: agent.PictureMsgPointer, A: "down", X: 100, Y: 100, Button: "left", Buttons: 1, Clicks: 1})
	write(agent.PictureMessage{T: agent.PictureMsgPointer, A: "up", X: 100, Y: 100, Button: "left", Clicks: 1})
	wait("the link's page and its frame", at("/next", "Next"), frameOf(800, 600))

	write(agent.PictureMessage{T: agent.PictureMsgText, Text: "typed"})
	wait("what was typed", at("/next", "typed"))

	write(agent.PictureMessage{T: agent.PictureMsgBack})
	wait("back", func(_ *agent.PictureImage, pm *agent.PictureMessage) bool {
		return pm != nil && pm.T == agent.PictureMsgAt && pm.Path == "/" && pm.Forward
	})

	write(agent.PictureMessage{T: agent.PictureMsgCapture, Nonce: 7})
	wait("the capture", func(img *agent.PictureImage, _ *agent.PictureMessage) bool {
		return img != nil && img.Kind == agent.PictureKindCapture && img.Seq == 7 && img.Width == 800
	})

	write(agent.PictureMessage{T: agent.PictureMsgView, Width: 500, Height: 350, Ratio: 2})
	wait("a frame at the new view, in device pixels", frameOf(1000, 700))
	write(agent.PictureMessage{T: agent.PictureMsgView, Width: 640, Height: 400, Ratio: 1})
	wait("a smaller frame", frameOf(640, 400))

	write(agent.PictureMessage{T: agent.PictureMsgGo, Path: "/next"})
	wait("go", at("/next", "Next"))

	m.Close("p1", CloseServer)
	_, err = v.ReadMsg(ctx)
	end, ok := errors.AsType[*agent.PictureEndError](err)
	require.True(t, ok, err)
	assert.Equal(t, CloseServer, end.Reason)
}
