// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

// TerminalEnd is one end of a terminal attachment's path: a socket, or the attachment itself. ReadFrame and WriteFrame
// give up once their context ends, so a pump never waits on an end it stopped.
type TerminalEnd interface {
	ReadFrame(ctx context.Context) (TerminalFrame, error)
	WriteFrame(ctx context.Context, f TerminalFrame) error
}

// Bounds of what waits each way of a pump: a side further behind closes the attachment rather than drop bytes.
const (
	TerminalQueueBytes  = 256 * 1024
	TerminalQueueFrames = 64
)

// TerminalWriteTimeout bounds each frame's write: an end that takes nothing for that long ends the attachment.
var TerminalWriteTimeout = 10 * time.Second

var (
	// ErrTerminalEnded is a pump that ended because the terminal's closed frame went through.
	ErrTerminalEnded = errors.New("the terminal closed")
	// ErrTerminalOverflow is a pump that ended because an end fell too far behind.
	ErrTerminalOverflow = errors.New("an end of the terminal fell behind")
)

// PumpTerminal carries frames both ways between toTerminal, the side asking for the terminal, and fromTerminal, the
// side of the terminal itself, until either end's reading ends, a write fails, a way's queue would pass its bounds,
// or the terminal's closed frame went through. It answers why, ErrTerminalEnded for the last.
func PumpTerminal(ctx context.Context, toTerminal, fromTerminal TerminalEnd) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	carry := func(src, dst TerminalEnd) {
		queue := make(chan TerminalFrame, TerminalQueueFrames)
		var queued atomic.Int64
		wg.Go(func() {
			defer close(queue)
			for {
				f, err := src.ReadFrame(ctx)
				if err != nil {
					cancel(err)
					return
				}
				if queued.Add(int64(len(f.Data))) > TerminalQueueBytes {
					cancel(ErrTerminalOverflow)
					return
				}
				select {
				case queue <- f:
				default:
					cancel(ErrTerminalOverflow)
					return
				}
				if f.Type == TerminalClosed {
					return // the last a terminal sends
				}
			}
		})
		wg.Go(func() {
			for f := range queue {
				writeCtx, stop := context.WithTimeout(ctx, TerminalWriteTimeout)
				err := dst.WriteFrame(writeCtx, f)
				stop()
				queued.Add(-int64(len(f.Data)))
				if err != nil {
					cancel(err)
					return
				}
				if f.Type == TerminalClosed {
					cancel(ErrTerminalEnded)
					return
				}
			}
		})
	}
	carry(toTerminal, fromTerminal)
	carry(fromTerminal, toTerminal)
	wg.Wait()
	return context.Cause(ctx)
}

// TerminalSocketEnd is a stream WebSocket as an end, one frame per binary message, taking only the frames accept
// allows from the other side.
type TerminalSocketEnd struct {
	Conn   *websocket.Conn
	Accept func(TerminalFrameType) bool
}

// FromTerminal accepts what a terminal sends: data, ready, closed.
func FromTerminal(t TerminalFrameType) bool {
	return t == TerminalData || t == TerminalReady || t == TerminalClosed
}

// ToTerminal accepts what a terminal takes: data and resizes.
func ToTerminal(t TerminalFrameType) bool { return t == TerminalData || t == TerminalResize }

// NewTerminalSocketEnd sets the socket's read limit to one frame's, and answers it as an end.
func NewTerminalSocketEnd(conn *websocket.Conn, accept func(TerminalFrameType) bool) *TerminalSocketEnd {
	conn.SetReadLimit(MaxTerminalStreamMessage)
	return &TerminalSocketEnd{Conn: conn, Accept: accept}
}

func (e *TerminalSocketEnd) ReadFrame(ctx context.Context) (TerminalFrame, error) {
	typ, msg, err := e.Conn.Read(ctx)
	if err != nil {
		return TerminalFrame{}, err
	}
	if typ != websocket.MessageBinary {
		return TerminalFrame{}, fmt.Errorf("%w: a text message", ErrTerminalFrame)
	}
	f, err := DecodeTerminalFrame(msg)
	if err == nil && !e.Accept(f.Type) {
		err = fmt.Errorf("%w: type %d this way", ErrTerminalFrame, f.Type)
	}
	return f, err
}

func (e *TerminalSocketEnd) WriteFrame(ctx context.Context, f TerminalFrame) error {
	msg, err := EncodeTerminalFrame(f)
	if err != nil {
		return err
	}
	return e.Conn.Write(ctx, websocket.MessageBinary, msg)
}
