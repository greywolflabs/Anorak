// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package previewbrowser is the host's side of the preview browser (docs/anorak/agents.md, "The preview browser"):
// DevTools over Chrome's pipe, and the gate every connection of its pages goes through.
package previewbrowser

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"gitea.dev/modules/json"
)

// maxMessage bounds one DevTools message from Chrome: a screencast frame at the frame cap, base64, fits with room.
const maxMessage = 32 * 1024 * 1024

// writeWithin bounds one write to Chrome: a Chrome that stops reading its pipe is stuck, and ends with the pipe.
const writeWithin = 10 * time.Second

// ErrClosed is DevTools' pipe gone: Chrome stopped.
var ErrClosed = errors.New("the preview browser stopped")

// CDPError is an error DevTools answered a command with.
type CDPError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *CDPError) Error() string { return fmt.Sprintf("devtools: %s (%d)", e.Message, e.Code) }

// Event is a DevTools event, for the session it names (empty for the browser's own).
type Event struct {
	Session string
	Method  string
	Params  json.Value
}

type command struct {
	ID        int64  `json:"id"`
	SessionID string `json:"sessionId,omitzero"`
	Method    string `json:"method"`
	Params    any    `json:"params,omitzero"`
}

type inbound struct {
	ID        int64      `json:"id"`
	SessionID string     `json:"sessionId"`
	Method    string     `json:"method"`
	Params    json.Value `json:"params"`
	Result    json.Value `json:"result"`
	Error     *CDPError  `json:"error"`
}

type reply struct {
	result json.Value
	err    error
}

// CDP is DevTools over Chrome's --remote-debugging-pipe: messages are JSON, each ended by a NUL byte, commands to
// Chrome on one pipe and answers and events back on the other. Only the commands this package sends go over it.
type CDP struct {
	w       io.WriteCloser
	writeMu sync.Mutex
	mu      sync.Mutex
	next    int64
	waiting map[int64]chan reply
	events  func(Event)
	done    chan struct{}
	err     error
}

// NewCDP speaks DevTools over the two pipes, handing every event to events (called on the reading goroutine, so it
// mustn't block) until the pipe closes.
func NewCDP(r io.ReadCloser, w io.WriteCloser, events func(Event)) *CDP {
	c := &CDP{w: w, waiting: map[int64]chan reply{}, events: events, done: make(chan struct{})}
	go c.read(r)
	return c
}

func (c *CDP) read(r io.ReadCloser) {
	defer r.Close()
	br := bufio.NewReaderSize(r, 64*1024)
	err := ErrClosed
	for {
		b, rerr := readMessage(br)
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) {
				err = fmt.Errorf("%w: %w", ErrClosed, rerr)
			}
			break
		}
		var m inbound
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID != 0 {
			c.mu.Lock()
			ch := c.waiting[m.ID]
			delete(c.waiting, m.ID)
			c.mu.Unlock()
			if ch != nil {
				if m.Error != nil {
					ch <- reply{err: m.Error}
				} else {
					ch <- reply{result: m.Result}
				}
			}
			continue
		}
		if m.Method != "" && c.events != nil {
			c.events(Event{Session: m.SessionID, Method: m.Method, Params: m.Params})
		}
	}
	c.mu.Lock()
	c.err = err
	for id, ch := range c.waiting {
		ch <- reply{err: err}
		delete(c.waiting, id)
	}
	c.mu.Unlock()
	close(c.done)
}

// readMessage reads up to the next NUL, at most maxMessage bytes.
func readMessage(br *bufio.Reader) ([]byte, error) {
	var b []byte
	for {
		chunk, err := br.ReadSlice(0)
		b = append(b, chunk...)
		if len(b) > maxMessage {
			return nil, errors.New("a devtools message too large")
		}
		if err == nil {
			return b[:len(b)-1], nil
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return nil, err
		}
	}
}

// Done is closed once DevTools' pipe has closed.
func (c *CDP) Done() <-chan struct{} { return c.done }

// Call sends a command, for session (empty for the browser), and decodes its result into out unless out is nil.
func (c *CDP) Call(ctx context.Context, session, method string, params, out any) error {
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.next++
	id := c.next
	c.waiting[id] = ch
	c.mu.Unlock()
	b, err := json.Marshal(command{ID: id, SessionID: session, Method: method, Params: params})
	if err == nil {
		c.writeMu.Lock()
		if f, ok := c.w.(interface{ SetWriteDeadline(time.Time) error }); ok {
			_ = f.SetWriteDeadline(time.Now().Add(writeWithin))
		}
		if _, err = c.w.Write(append(b, 0)); err != nil {
			_ = c.w.Close() // a message cut short leaves the pipe unusable
		}
		c.writeMu.Unlock()
	}
	if err != nil {
		c.forget(id)
		return fmt.Errorf("%w: %w", ErrClosed, err)
	}
	select {
	case r := <-ch:
		if r.err != nil || out == nil {
			return r.err
		}
		return json.Unmarshal(r.result, out)
	case <-ctx.Done():
		c.forget(id)
		return ctx.Err()
	}
}

func (c *CDP) forget(id int64) {
	c.mu.Lock()
	delete(c.waiting, id)
	c.mu.Unlock()
}

// Close closes the pipe to Chrome, which then exits.
func (c *CDP) Close() error { return c.w.Close() }
