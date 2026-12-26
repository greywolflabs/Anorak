// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/coder/websocket"
)

// A preview's connection (docs/anorak/agents.md, "The relay") rides the host's terminal control socket as a terminal
// does: the server asks with AppOpenRequest, and the host, once it proved the connection is the app's, dials the
// connection's stream, whose binary messages are the connection's bytes and whose text PreviewFinished says one side
// sent all it will, as a TCP half-close does; a normal close ends the connection both ways. Only a host listing ExtensionPreviews is
// asked, and it answers only what it was asked, so neither side meets a message it would close the socket on.

// The control socket's preview messages.
const (
	// AppOpenRequest asks the host for a connection to a port of a task's app, for the person the app runs as.
	AppOpenRequest = "app_open"
	// AppCloseRequest asks the host to end a connection, which it does by closing its stream.
	AppCloseRequest = "app_close"
	// AppOpenFailed is the host saying a connection or an output it was asked for couldn't be made, why in Code.
	AppOpenFailed = "app_failed"
	// AppOutputRequest asks the host for the last Max bytes of the output an agent's app kept there (decision I), which
	// it redacts and answers on the read's stream.
	AppOutputRequest = "app_output"
)

// Why the host couldn't make a connection.
const (
	PreviewNoApp     = "no_app"      // no such running app of that person and task, or the port isn't one of its ports
	PreviewNotTheApp = "not_the_app" // one of Anorak's own ports, or the connection isn't proved the app's
	PreviewRefused   = "refused"     // nothing listens on the port
	PreviewBusy      = "busy"        // the run or the host carries as many connections as it takes
	PreviewError     = "error"       // anything else
)

// PreviewStreamPath + the connection is the host's stream of one connection, under RunnerAPIPrefix.
const PreviewStreamPath = "/previews/stream/"

// PreviewOutputPath + the read is the host's stream of an app's output, under RunnerAPIPrefix.
const PreviewOutputPath = "/previews/output/"

// PreviewConnected is the text message the server process holding the host's control socket sends first to another
// process that asked it for a connection: the host made and proved it; binary messages follow. The host's own stream
// needs none: it dials it only once the connection is proved.
const PreviewConnected = "connected"

// PreviewFinished is the text message saying the side sending it finished sending: the other way goes on.
const PreviewFinished = "finished"

// PreviewCloseOverflow closes a stream whose connection ended because a side fell behind.
const PreviewCloseOverflow websocket.StatusCode = 4413

const (
	// MaxPreviewData bounds a stream message's bytes.
	MaxPreviewData = 32 * 1024
	// MaxPreviewConnsPerRun and MaxPreviewConnsPerHost bound the connections carried at once (decision E).
	MaxPreviewConnsPerRun  = 64
	MaxPreviewConnsPerHost = 256
	// MaxAppOutput bounds a read of an app's output, which is as much as its host keeps.
	MaxAppOutput = 256 * 1024
)

// CheckAppOpen checks an app_open: a fresh connection ID, the person, the repo and the folder, the task whose app it
// is, and the app, by its run for an agent's or by its terminal window's execution for one started in the Terminal.
func (m *TerminalControlMessage) CheckAppOpen() error {
	if m.Type != AppOpenRequest || !ValidTerminalAttachment(m.Conn) || m.Person < 1 || m.Repo < 1 ||
		m.Kind != WorkspaceBuild && m.Kind != WorkspaceProjectFolder || m.Task < 0 || m.Kind == WorkspaceBuild && m.Task < 1 ||
		(m.Run == "") == (m.Window == "") || m.Run != "" && (!ValidID(m.Run) || m.Task < 1) || m.Window != "" && !appWindowRe.MatchString(m.Window) ||
		m.Port < 1 || m.Port > 65535 || m.Attachment != "" || m.Protocol != 0 || m.Generation != 0 || m.Rows != 0 || m.Cols != 0 ||
		m.Code != "" || m.Stage != "" || m.Project != nil || m.Login != nil || m.Req != "" || m.Max != 0 || m.Pic != "" || m.Path != "" || m.View != nil || m.File != "" || m.Name != "" || m.Size != 0 {
		return fmt.Errorf("%w: an app_open", ErrTerminalControl)
	}
	return nil
}

// CheckAppOutput checks an app_output: a fresh read ID, the run whose output it is, and how much of it.
func (m *TerminalControlMessage) CheckAppOutput() error {
	if want := (TerminalControlMessage{Type: AppOutputRequest, Req: m.Req, Run: m.Run, Max: m.Max}); *m != want ||
		!ValidTerminalAttachment(m.Req) || !ValidID(m.Run) || m.Max < 1 || m.Max > MaxAppOutput {
		return fmt.Errorf("%w: an app_output", ErrTerminalControl)
	}
	return nil
}

// CheckAppClose checks an app_close.
func (m *TerminalControlMessage) CheckAppClose() error {
	if m.Type != AppCloseRequest || !ValidTerminalAttachment(m.Conn) {
		return fmt.Errorf("%w: an app_close", ErrTerminalControl)
	}
	return nil
}

// CheckAppFailed checks an app_failed, of a connection, a read or a picture's viewing.
func (m *TerminalControlMessage) CheckAppFailed() error {
	if m.Type == AppOpenFailed && (m.Conn == "") != (m.Req == "") && ValidTerminalAttachment(m.Conn+m.Req) && ValidPictureFailure(m.Code) {
		return nil
	}
	return fmt.Errorf("%w: an app_failed", ErrTerminalControl)
}

// ValidPreviewFailure reports whether code is one a host answers.
func ValidPreviewFailure(code string) bool {
	switch code {
	case PreviewNoApp, PreviewNotTheApp, PreviewRefused, PreviewBusy, PreviewError:
		return true
	}
	return false
}

var (
	// ErrPreviewEnded is a connection ended cleanly: both sides finished, or one closed it.
	ErrPreviewEnded = errors.New("the connection ended")
	// errPreviewData is a stream message the protocol has no place for.
	errPreviewData = errors.New("not a preview stream message")
)

// PreviewEnd is one end of a preview's connection: a stream socket, the app's connection, the requester's. ReadFrame
// answers io.EOF once that side finished sending, and ErrPreviewEnded once it closed; WriteFrame of nil finishes
// sending to it.
type PreviewEnd interface {
	ReadFrame(ctx context.Context) ([]byte, error)
	WriteFrame(ctx context.Context, data []byte) error
}

// PumpPreview carries a connection's bytes both ways between a and b, with the terminal's bounds, a side's finish
// after what it sent: until both finished or one closed it (ErrPreviewEnded), a read or write fails, or a way's queue
// would pass its bounds (ErrTerminalOverflow), as a side that falls behind is closed rather than its bytes dropped.
func PumpPreview(ctx context.Context, a, b PreviewEnd) error {
	err := pumpFrames[[]byte](ctx, a, b, pumpRules[[]byte]{
		size:        func(d []byte) int { return len(d) },
		last:        func([]byte) bool { return false },
		eofFinishes: true,
	})
	if err == nil {
		return ErrPreviewEnded
	}
	return err
}

// PreviewSocketEnd is a stream WebSocket as an end: binary messages of 1 to MaxPreviewData bytes, then PreviewFinished.
type PreviewSocketEnd struct{ Conn *websocket.Conn }

// NewPreviewSocketEnd sets the socket's read limit to one message's, and answers it as an end.
func NewPreviewSocketEnd(conn *websocket.Conn) *PreviewSocketEnd {
	conn.SetReadLimit(MaxPreviewData)
	return &PreviewSocketEnd{Conn: conn}
}

func (e *PreviewSocketEnd) ReadFrame(ctx context.Context) ([]byte, error) {
	typ, msg, err := e.Conn.Read(ctx)
	switch {
	case websocket.CloseStatus(err) == websocket.StatusNormalClosure:
		return nil, ErrPreviewEnded
	case errors.Is(err, io.EOF):
		return nil, io.ErrUnexpectedEOF // a socket that broke never finished: only PreviewFinished does
	case err != nil:
		return nil, err
	case typ == websocket.MessageText && string(msg) == PreviewFinished:
		return nil, io.EOF
	case typ != websocket.MessageBinary || len(msg) == 0:
		return nil, errPreviewData
	}
	return msg, nil
}

func (e *PreviewSocketEnd) WriteFrame(ctx context.Context, data []byte) error {
	if data == nil {
		return e.Conn.Write(ctx, websocket.MessageText, []byte(PreviewFinished))
	}
	return e.Conn.Write(ctx, websocket.MessageBinary, data)
}

// ReadPreviewConnected reads the first message of a stream from the side holding the app's connection.
func ReadPreviewConnected(ctx context.Context, conn *websocket.Conn) error {
	typ, msg, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	if typ != websocket.MessageText || string(msg) != PreviewConnected {
		return errPreviewData
	}
	return nil
}

// PreviewConnEnd is the app's connection as an end, which finishes with CloseWrite. A read or write in progress ends
// with its context.
type PreviewConnEnd struct {
	Conn interface {
		net.Conn
		CloseWrite() error
	}
	buf []byte
}

func (e *PreviewConnEnd) ReadFrame(ctx context.Context) ([]byte, error) {
	stop := context.AfterFunc(ctx, func() { _ = e.Conn.SetReadDeadline(time.Now()) })
	defer stop()
	if e.buf == nil {
		e.buf = make([]byte, MaxPreviewData)
	}
	n, err := e.Conn.Read(e.buf)
	switch {
	case n > 0:
		return bytes.Clone(e.buf[:n]), nil // an error with it comes again with the next read
	case errors.Is(err, io.EOF):
		return nil, io.EOF
	case err == nil:
		return nil, io.ErrNoProgress
	}
	return nil, err
}

func (e *PreviewConnEnd) WriteFrame(ctx context.Context, data []byte) error {
	if data == nil {
		return e.Conn.CloseWrite()
	}
	deadline, _ := ctx.Deadline() // none: no deadline
	_ = e.Conn.SetWriteDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { _ = e.Conn.SetWriteDeadline(time.Now()) })
	defer stop()
	_, err := e.Conn.Write(data)
	return err
}
