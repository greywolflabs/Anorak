// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckAppOpen(t *testing.T) {
	run := uuid.Must(uuid.NewV7()).String()
	m := TerminalControlMessage{Type: AppOpenRequest, Conn: strings.Repeat("ab", 32), Person: 2, Repo: 7, Kind: WorkspaceBuild, Task: 3, Run: run, Port: 5173}
	require.NoError(t, m.CheckAppOpen())
	terminal := m
	terminal.Run, terminal.Window = "", strings.Repeat("c", 32)
	require.NoError(t, terminal.CheckAppOpen(), "a terminal window's app")
	project := terminal
	project.Kind, project.Task = WorkspaceProjectFolder, 0
	require.NoError(t, project.CheckAppOpen(), "a project folder's terminal app")
	for name, change := range map[string]func(*TerminalControlMessage){
		"short conn":           func(m *TerminalControlMessage) { m.Conn = "ab" },
		"no person":            func(m *TerminalControlMessage) { m.Person = 0 },
		"no repo":              func(m *TerminalControlMessage) { m.Repo = 0 },
		"a build with no task": func(m *TerminalControlMessage) { m.Task = 0 },
		"another kind":         func(m *TerminalControlMessage) { m.Kind = WorkspacePlan },
		"run and window":       func(m *TerminalControlMessage) { m.Window = strings.Repeat("c", 32) },
		"neither":              func(m *TerminalControlMessage) { m.Run = "" },
		"not a run":            func(m *TerminalControlMessage) { m.Run = "x" },
		"port 0":               func(m *TerminalControlMessage) { m.Port = 0 },
		"port too high":        func(m *TerminalControlMessage) { m.Port = 65536 },
		"an attachment's too":  func(m *TerminalControlMessage) { m.Attachment = strings.Repeat("ab", 32) },
		"a terminal's size":    func(m *TerminalControlMessage) { m.Rows = 30 },
		"another type":         func(m *TerminalControlMessage) { m.Type = TerminalAttachRequest },
	} {
		bad := m
		change(&bad)
		assert.ErrorIs(t, bad.CheckAppOpen(), ErrTerminalControl, name)
	}
	failed := TerminalControlMessage{Type: AppOpenFailed, Conn: m.Conn, Code: PreviewNotTheApp}
	require.NoError(t, failed.CheckAppFailed())
	failed.Conn, failed.Req = "", m.Conn
	require.NoError(t, failed.CheckAppFailed(), "of a read")
	failed.Conn = m.Conn
	require.ErrorIs(t, failed.CheckAppFailed(), ErrTerminalControl, "of both")
	failed.Conn, failed.Code = "", "nope"
	assert.ErrorIs(t, failed.CheckAppFailed(), ErrTerminalControl)
	require.NoError(t, (&TerminalControlMessage{Type: AppCloseRequest, Conn: m.Conn}).CheckAppClose())
	assert.ErrorIs(t, (&TerminalControlMessage{Type: AppCloseRequest}).CheckAppClose(), ErrTerminalControl)
}

func TestAppOutput(t *testing.T) {
	m := TerminalControlMessage{Type: AppOutputRequest, Req: strings.Repeat("ab", 32), Run: uuid.Must(uuid.NewV7()).String(), Max: MaxAppOutput}
	require.NoError(t, m.CheckAppOutput())
	for name, change := range map[string]func(*TerminalControlMessage){
		"no read":      func(m *TerminalControlMessage) { m.Req = "" },
		"no run":       func(m *TerminalControlMessage) { m.Run = "" },
		"nothing":      func(m *TerminalControlMessage) { m.Max = 0 },
		"too much":     func(m *TerminalControlMessage) { m.Max++ },
		"a port":       func(m *TerminalControlMessage) { m.Port = 5173 },
		"another type": func(m *TerminalControlMessage) { m.Type = AppOpenRequest },
	} {
		bad := m
		change(&bad)
		assert.ErrorIs(t, bad.CheckAppOutput(), ErrTerminalControl, name)
	}

	assert.Equal(t, "VITE ready\n\t100%\nlink é�", PlainOutput([]byte("\x1b]0;dev\x07\x1b[1;32mVITE\x1b[0m ready\r\n\t 10%\r\t100%\n\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\ \x00é\xff")))
	full := append([]byte("ecret\nnext\n"), bytes.Repeat([]byte("a"), MaxAppOutput)...)
	assert.True(t, strings.HasPrefix(PlainOutput(full), "next\na"), "no line cut in half, which redaction can't know")
	assert.Empty(t, PlainOutput(bytes.Repeat([]byte("a"), MaxAppOutput)), "nor one without an end")
	assert.Equal(t, "ab\ncd\n", OutputTail("ab\ncd\n", 6))
	assert.Equal(t, "cd\n", OutputTail("ab\ncd\n", 5))
	assert.Equal(t, "cd\n", OutputTail("ab\ncd\n", 3))
	assert.Equal(t, "d\n", OutputTail("ab\ncd\n", 2), "one line longer than the limit")
}

// bytesEnd is an end of channels of bytes: in is what it reads, closed once it finished, out what it was written, nil
// for the other side's finish.
type bytesEnd struct {
	in, out chan []byte
}

func (e *bytesEnd) ReadFrame(ctx context.Context) ([]byte, error) {
	select {
	case b, ok := <-e.in:
		if !ok {
			return nil, io.EOF
		}
		return b, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (e *bytesEnd) WriteFrame(ctx context.Context, b []byte) error {
	select {
	case e.out <- b:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestPumpPreview(t *testing.T) {
	// bytes go both ways; a side's finish comes after what it sent while the other way goes on, and both finishing
	// ends it
	requester := &bytesEnd{in: make(chan []byte, 1), out: make(chan []byte, 4)}
	app := &bytesEnd{in: make(chan []byte, 4), out: make(chan []byte, 2)}
	done := make(chan error, 1)
	go func() { done <- PumpPreview(t.Context(), requester, app) }()
	requester.in <- []byte("GET /")
	assert.Equal(t, "GET /", string(<-app.out))
	app.in <- []byte("200")
	app.in <- []byte("body")
	close(app.in)
	assert.Equal(t, "200", string(<-requester.out))
	assert.Equal(t, "body", string(<-requester.out))
	assert.Nil(t, <-requester.out, "the app finished")
	requester.in <- []byte("more")
	assert.Equal(t, "more", string(<-app.out))
	close(requester.in)
	assert.Nil(t, <-app.out, "the requester finished")
	require.ErrorIs(t, <-done, ErrPreviewEnded)

	// a requester that takes nothing makes the app's side overflow rather than drop or wait
	stalled := &bytesEnd{in: make(chan []byte), out: make(chan []byte)}
	app = &bytesEnd{in: make(chan []byte, TerminalQueueFrames+2), out: make(chan []byte)}
	for range TerminalQueueFrames + 2 {
		app.in <- []byte("x")
	}
	require.ErrorIs(t, PumpPreview(t.Context(), stalled, app), ErrTerminalOverflow)

	// so does one whose writes take longer than the write timeout, once its queue is full
	defer func(was time.Duration) { TerminalWriteTimeout = was }(TerminalWriteTimeout)
	TerminalWriteTimeout = 0
	app = &bytesEnd{in: make(chan []byte, 1), out: make(chan []byte)}
	app.in <- []byte("x")
	require.ErrorIs(t, PumpPreview(t.Context(), stalled, app), context.DeadlineExceeded)
}

// TestPreviewSocketBroken: only PreviewFinished finishes a stream socket; one that breaks without a close is no clean
// end, or a hop would pass a cut-off connection on as finished and the requester wait for it without end.
func TestPreviewSocketBroken(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c, err := websocket.Accept(w, r, nil); err == nil {
			accepted <- c
		}
	}))
	defer srv.Close()
	c, res, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	require.NoError(t, err)
	defer c.CloseNow()
	server := <-accepted
	end := NewPreviewSocketEnd(c)

	require.NoError(t, server.Write(t.Context(), websocket.MessageText, []byte(PreviewFinished)))
	_, err = end.ReadFrame(t.Context())
	require.ErrorIs(t, err, io.EOF)
	require.NoError(t, server.CloseNow())
	_, err = end.ReadFrame(t.Context())
	require.Error(t, err)
	assert.NotErrorIs(t, err, io.EOF)
}
