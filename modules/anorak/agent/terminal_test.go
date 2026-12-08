// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTerminalFrames writes and reads back every frame the protocol has, and refuses what it hasn't: sizes, lengths
// and types out of bounds, written or read, and a frame cut short.
func TestTerminalFrames(t *testing.T) {
	var b bytes.Buffer
	frames := []TerminalFrame{
		{Type: TerminalData, Data: bytes.Repeat([]byte{'x'}, MaxTerminalData)},
		{Type: TerminalResize, Rows: 1, Cols: MaxTerminalSize},
		{Type: TerminalReady},
		{Type: TerminalClosed, Reason: TerminalOverflow, Status: -1},
		{Type: TerminalClosed, Reason: TerminalReset},
	}
	for _, f := range frames {
		require.NoError(t, WriteTerminalFrame(&b, f))
	}
	for _, want := range frames {
		got, err := ReadTerminalFrame(&b)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	_, err := ReadTerminalFrame(&b)
	require.ErrorIs(t, err, io.EOF, "a clean end between frames")

	for _, f := range []TerminalFrame{
		{Type: TerminalData},
		{Type: TerminalData, Data: make([]byte, MaxTerminalData+1)},
		{Type: TerminalResize, Rows: 0, Cols: 80},
		{Type: TerminalResize, Rows: 24, Cols: MaxTerminalSize + 1},
		{Type: TerminalClosed, Reason: 9},
		{Type: 9},
	} {
		require.ErrorIs(t, WriteTerminalFrame(io.Discard, f), ErrTerminalFrame, "%+v", f)
	}
	for name, raw := range map[string][]byte{
		"unknown type":   {9, 0, 0, 0, 0},
		"empty data":     {byte(TerminalData), 0, 0, 0, 0},
		"too much data":  {byte(TerminalData), 0, 0, 0x80, 1},
		"long resize":    {byte(TerminalResize), 0, 0, 0, 5, 0, 1, 0, 1, 0},
		"zero size":      {byte(TerminalResize), 0, 0, 0, 4, 0, 0, 0, 80},
		"ready with any": {byte(TerminalReady), 0, 0, 0, 1, 0},
		"bad reason":     {byte(TerminalClosed), 0, 0, 0, 5, 7, 0, 0, 0, 0},
	} {
		_, err := ReadTerminalFrame(bytes.NewReader(raw))
		require.ErrorIs(t, err, ErrTerminalFrame, name)
	}
	_, err = ReadTerminalFrame(bytes.NewReader([]byte{byte(TerminalData), 0, 0, 0, 4, 'a'}))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a frame cut short")
	_, err = ReadTerminalFrame(bytes.NewReader([]byte{byte(TerminalData), 0}))
	require.ErrorIs(t, err, io.ErrUnexpectedEOF, "a header cut short")
}

func TestTerminalControlHello(t *testing.T) {
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalHello, Protocol: 1}).CheckHostHello())
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalHello, Protocol: 2}).CheckHostHello(), "a newer host says what it speaks")
	for _, m := range []TerminalControlMessage{{Type: TerminalHello}, {Type: "attach", Protocol: 1}, {Type: TerminalHello, Protocol: 1, Generation: 3}} {
		assert.ErrorIs(t, m.CheckHostHello(), ErrTerminalControl, "%+v", m)
	}
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalHello, Protocol: TerminalControlProtocol, Generation: 3}).CheckServerHello())
	for _, m := range []TerminalControlMessage{{Type: TerminalHello, Protocol: TerminalControlProtocol}, {Type: TerminalHello, Protocol: 2, Generation: 3}} {
		assert.ErrorIs(t, m.CheckServerHello(), ErrTerminalControl, "%+v", m)
	}
}

func TestTerminalControlAttach(t *testing.T) {
	id := strings.Repeat("ab", 32)
	ok := TerminalControlMessage{Type: TerminalAttachRequest, Attachment: id, Person: 2, Repo: 7, Kind: WorkspaceProjectFolder, Rows: 30, Cols: 100}
	require.NoError(t, ok.CheckOpen())
	task := ok
	task.Kind, task.Task = WorkspaceBuild, 3
	require.NoError(t, task.CheckOpen())
	for name, change := range map[string]func(*TerminalControlMessage){
		"short id":       func(m *TerminalControlMessage) { m.Attachment = id[:62] },
		"upper id":       func(m *TerminalControlMessage) { m.Attachment = strings.ToUpper(id) },
		"no person":      func(m *TerminalControlMessage) { m.Person = 0 },
		"project task":   func(m *TerminalControlMessage) { m.Task = 1 },
		"build no task":  func(m *TerminalControlMessage) { m.Kind = WorkspaceBuild },
		"plan":           func(m *TerminalControlMessage) { m.Kind, m.Task = WorkspacePlan, 1 },
		"too many rows":  func(m *TerminalControlMessage) { m.Rows = MaxTerminalSize + 1 },
		"no cols":        func(m *TerminalControlMessage) { m.Cols = 0 },
		"code on attach": func(m *TerminalControlMessage) { m.Code = TerminalFailureBusy },
	} {
		m := ok
		change(&m)
		assert.ErrorIs(t, m.CheckOpen(), ErrTerminalControl, name)
	}
	login := TerminalControlMessage{Type: TerminalAttachRequest, Attachment: id, Person: 2, Rows: 30, Cols: 100, Login: &TerminalLogin{Engine: "claude", Action: EngineLogin}}
	require.NoError(t, login.CheckOpen())
	for name, change := range map[string]func(*TerminalControlMessage){
		"repo":      func(m *TerminalControlMessage) { m.Repo = 7 },
		"workspace": func(m *TerminalControlMessage) { m.Kind = WorkspaceProjectFolder },
		"task":      func(m *TerminalControlMessage) { m.Task = 3 },
		"engine":    func(m *TerminalControlMessage) { m.Login = &TerminalLogin{Engine: "Claude Code", Action: EngineLogin} },
		"action":    func(m *TerminalControlMessage) { m.Login = &TerminalLogin{Engine: "claude", Action: "setup-token"} },
		"no person": func(m *TerminalControlMessage) { m.Person = 0 },
	} {
		m := login
		change(&m)
		assert.ErrorIs(t, m.CheckOpen(), ErrTerminalControl, "sign-in: "+name)
	}
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalAttachFailed, Attachment: id, Code: TerminalFailureNoWorkspace}).CheckFailed())
	assert.ErrorIs(t, (&TerminalControlMessage{Type: TerminalAttachFailed, Attachment: id, Code: "why not"}).CheckFailed(), ErrTerminalControl)
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalDetachRequest, Attachment: id}).CheckDetach())
}

// chanEnd is an end of channels: in is what it reads, out what it was written.
type chanEnd struct {
	in, out chan TerminalFrame
}

func (e *chanEnd) ReadFrame(ctx context.Context) (TerminalFrame, error) {
	select {
	case f, ok := <-e.in:
		if !ok {
			return TerminalFrame{}, io.EOF
		}
		return f, nil
	case <-ctx.Done():
		return TerminalFrame{}, ctx.Err()
	}
}

func (e *chanEnd) WriteFrame(ctx context.Context, f TerminalFrame) error {
	select {
	case e.out <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestPumpTerminal(t *testing.T) {
	// frames go through both ways, and the terminal's closed ends it after going through
	browser := &chanEnd{in: make(chan TerminalFrame, 1), out: make(chan TerminalFrame, 4)}
	term := &chanEnd{in: make(chan TerminalFrame, 4), out: make(chan TerminalFrame, 1)}
	done := make(chan error, 1)
	go func() { done <- PumpTerminal(t.Context(), browser, term) }()
	browser.in <- TerminalFrame{Type: TerminalData, Data: []byte("ls\n")}
	assert.Equal(t, "ls\n", string((<-term.out).Data))
	term.in <- TerminalFrame{Type: TerminalData, Data: []byte("a b")}
	term.in <- TerminalFrame{Type: TerminalClosed, Reason: TerminalEnded}
	assert.Equal(t, "a b", string((<-browser.out).Data))
	assert.Equal(t, TerminalClosed, (<-browser.out).Type)
	require.ErrorIs(t, <-done, ErrTerminalEnded)

	// a browser that takes nothing makes the terminal's side overflow rather than drop or wait
	stalled := &chanEnd{in: make(chan TerminalFrame), out: make(chan TerminalFrame)}
	term = &chanEnd{in: make(chan TerminalFrame, TerminalQueueFrames+2), out: make(chan TerminalFrame)}
	for range TerminalQueueFrames + 2 {
		term.in <- TerminalFrame{Type: TerminalData, Data: []byte("x")}
	}
	require.ErrorIs(t, PumpTerminal(t.Context(), stalled, term), ErrTerminalOverflow)

	// one end leaving ends it with that end's reason
	browser = &chanEnd{in: make(chan TerminalFrame), out: make(chan TerminalFrame)}
	close(browser.in)
	require.ErrorIs(t, PumpTerminal(t.Context(), browser, &chanEnd{in: make(chan TerminalFrame), out: make(chan TerminalFrame)}), io.EOF)
}

func TestDecodeTerminalFrame(t *testing.T) {
	msg, err := EncodeTerminalFrame(TerminalFrame{Type: TerminalData, Data: []byte("hi")})
	require.NoError(t, err)
	f, err := DecodeTerminalFrame(msg)
	require.NoError(t, err)
	assert.Equal(t, "hi", string(f.Data))
	_, err = DecodeTerminalFrame(append(msg, 0))
	assert.ErrorIs(t, err, ErrTerminalFrame, "one frame per message")
	_, err = DecodeTerminalFrame(msg[:4])
	assert.ErrorIs(t, err, ErrTerminalFrame)
}

func TestTerminalControlProject(t *testing.T) {
	id := strings.Repeat("cd", 32)
	project := &TerminalProject{Owner: "o", Name: "r", Branch: "main", BaseSHA: strings.Repeat("a", 40), Token: TerminalTokenPrefix + strings.Repeat("0", 120)}
	m := TerminalControlMessage{Type: TerminalAttachRequest, Attachment: id, Person: 2, Repo: 7, Kind: WorkspaceProjectFolder, Rows: 30, Cols: 100, Project: project}
	require.NoError(t, m.CheckOpen())
	for name, change := range map[string]func(*TerminalProject){
		"a path in the owner": func(p *TerminalProject) { p.Owner = "o/../x" },
		"a dot name":          func(p *TerminalProject) { p.Name = ".." },
		"no branch":           func(p *TerminalProject) { p.Branch = "" },
		"short sha":           func(p *TerminalProject) { p.BaseSHA = "abc" },
		"another token":       func(p *TerminalProject) { p.Token = "anorak-push-0" },
	} {
		p := *project
		change(&p)
		bad := m
		bad.Project = &p
		assert.ErrorIs(t, bad.CheckOpen(), ErrTerminalControl, name)
	}
	build := m
	build.Kind, build.Task = WorkspaceBuild, 1
	assert.ErrorIs(t, build.CheckOpen(), ErrTerminalControl, "only a project folder is made")
	assert.Equal(t, "https://forge.example/sub/o/r.git", project.CloneURL("https://forge.example/sub/"), "cloned from the host's own server")
	assert.NoError(t, (&TerminalControlMessage{Type: TerminalAttachAck, Attachment: id, Stage: TerminalPreparing}).CheckAck())
	assert.ErrorIs(t, (&TerminalControlMessage{Type: TerminalAttachAck, Attachment: id, Stage: "done"}).CheckAck(), ErrTerminalControl)
}
