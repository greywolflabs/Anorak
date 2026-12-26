// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// filesApp is an app with one 100px row each for: copying, a download, a file input, a link to a new window and a
// field that shows what was pasted. Its title says what happened last.
func filesApp(t *testing.T) *hostApp {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	a := &hostApp{port: int(netip.MustParseAddrPort(l.Addr().String()).Port())}
	mux := http.NewServeMux()
	mux.HandleFunc("/users", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="users.csv"`)
		_, _ = w.Write([]byte("a,b\n1,2\n"))
	})
	mux.HandleFunc("/help", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>Help</title><style>button{position:fixed;inset:0}</style><button onclick="window.close()">close</button>`))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>Files</title>
<style>body{margin:0}body>*{position:fixed;left:0;width:400px;height:100px;margin:0;display:block}</style>
<button style="top:0" onclick="navigator.clipboard.writeText('from the app')">copy</button>
<a style="top:100px" href="/users">download</a>
<input style="top:200px" type="file" multiple accept=".txt" onchange="document.title = [...this.files].map(f => f.name + ':' + f.size).join(',')">
<a style="top:300px" href="/help" target="_blank">help</a>
<input style="top:400px" oninput="document.title = 'pasted:' + this.value">`))
	})
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: mux}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return a
}

// TestPreviewBrowserHostFiles copies, pastes, downloads, uploads and shows a new window in a real box.
func TestPreviewBrowserHostFiles(t *testing.T) {
	launch, version := testLaunch(t)
	ctx := t.Context()
	app := filesApp(t)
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
	click := func(y float64) {
		write(agent.PictureMessage{T: agent.PictureMsgPointer, A: "down", X: 100, Y: y, Button: "left", Buttons: 1, Clicks: 1})
		write(agent.PictureMessage{T: agent.PictureMsgPointer, A: "up", X: 100, Y: y, Button: "left", Clicks: 1})
	}
	// wait reads until a text message matches want, and answers it
	wait := func(what string, want func(*agent.PictureMessage) bool) *agent.PictureMessage {
		rctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for {
			msg, err := v.ReadMsg(rctx)
			require.NoError(t, err, what)
			if !msg.Text {
				continue
			}
			pm, err := agent.ParsePictureMessage(msg.Data, false)
			require.NoError(t, err, what)
			if want(pm) {
				return pm
			}
		}
	}
	titled := func(path, title string) func(*agent.PictureMessage) bool {
		return func(pm *agent.PictureMessage) bool {
			return pm.T == agent.PictureMsgAt && pm.Path == path && (title == "" || pm.Title == title)
		}
	}
	of := func(typ string) func(*agent.PictureMessage) bool {
		return func(pm *agent.PictureMessage) bool { return pm.T == typ }
	}

	wait("the start page", titled("/", "Files"))

	click(50)
	copied := wait("the app's copied text", of(agent.PictureMsgCopied))
	assert.Equal(t, "from the app", copied.Text)

	click(450)
	write(agent.PictureMessage{T: agent.PictureMsgPaste, Text: "pasted text"})
	wait("the pasted text", titled("/", "pasted:pasted text"))

	click(150)
	dl := wait("the download", of(agent.PictureMsgDownload))
	assert.Equal(t, "users.csv", dl.Name)
	assert.EqualValues(t, 8, dl.Size)
	f, name, size, err := m.Download("p1", "1", dl.ID)
	require.NoError(t, err)
	b, err := io.ReadAll(f)
	f.Close()
	require.NoError(t, err)
	assert.Equal(t, "a,b\n1,2\n", string(b))
	assert.EqualValues(t, 8, size)
	assert.Equal(t, "users.csv", name)
	_, _, _, err = m.Download("p1", "2", dl.ID)
	assert.ErrorIs(t, err, ErrNotOpen)

	click(250)
	chooser := wait("the file picker", of(agent.PictureMsgChooser))
	assert.True(t, chooser.Multiple)
	assert.Equal(t, ".txt", chooser.Accept)
	_, err = m.Upload("p1", "1", strings.Repeat("0", 32), "a.txt", 3, strings.NewReader("abc"))
	assert.ErrorIs(t, err, ErrNoChooser)
	_, err = m.Upload("p1", "1", chooser.ID, "short.txt", 9, strings.NewReader("abc"))
	require.Error(t, err)
	a, err := m.Upload("p1", "1", chooser.ID, "a.txt", 3, strings.NewReader("abc"))
	require.NoError(t, err)
	b2, err := m.Upload("p1", "1", chooser.ID, "a.txt", 4, strings.NewReader("abcd"))
	require.NoError(t, err)
	write(agent.PictureMessage{T: agent.PictureMsgChooser, ID: chooser.ID, Files: []string{a, b2}})
	wait("the chosen files", titled("/", "a.txt:3,a.txt:4"))

	click(350)
	window := wait("the new window", of(agent.PictureMsgWindow))
	write(agent.PictureMessage{T: agent.PictureMsgShowWindow, ID: window.ID})
	wait("the window shown", titled("/help", "Help"))
	click(300)
	wait("back to the page that opened it", titled("/", ""))
	write(agent.PictureMessage{T: agent.PictureMsgShowWindow, ID: window.ID})
}
