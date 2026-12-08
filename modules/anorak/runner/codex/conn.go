// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"

	"gitea.dev/modules/json"
)

// MaxLine is the longest line the server may write; a longer one ends the connection.
const MaxLine = 16 * 1024 * 1024

// ErrClosed is a connection whose input was closed, or whose server's output ended.
var ErrClosed = errors.New("the codex connection is closed")

// Handler answers a request the server sends, in its own goroutine. Its context ends when the server says the request
// was resolved without it, or the connection ends; an answer after that is dropped.
type Handler func(ctx context.Context, method string, params json.Value) (any, error)

// Conn is a JSON-RPC connection to a running app-server over its standard input and output.
type Conn struct {
	in      io.WriteCloser
	handler Handler
	msgs    chan Notification
	done    chan struct{} // the server's output ended
	stopped chan struct{} // the connection is over
	stop    sync.Once
	inErr   error
	writing chan struct{} // held by the write under way, so lines never mix

	ctx    context.Context // the inbound requests', ended with the connection
	cancel context.CancelFunc

	mu      sync.Mutex
	next    int64
	pending map[string]chan *message
	inbound map[string]context.CancelFunc
	err     error
}

// NewConn starts reading out, the server's standard output; in is its standard input.
func NewConn(in io.WriteCloser, out io.Reader, h Handler) *Conn {
	c := &Conn{
		in: in, handler: h,
		msgs: make(chan Notification, 64), done: make(chan struct{}), stopped: make(chan struct{}), writing: make(chan struct{}, 1),
		pending: map[string]chan *message{}, inbound: map[string]context.CancelFunc{},
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	go c.read(out)
	return c
}

// Notifications are the server's notifications in order; the channel closes when its output ends. Reading stops while
// nobody receives, so the goroutine that receives must not wait for a request's answer.
func (c *Conn) Notifications() <-chan Notification { return c.msgs }

// Done closes when the server's output ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the server's output ended, nil at its end; it is set once Done closes.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection: it closes the server's input, which ends the server.
func (c *Conn) Close() error {
	c.stop.Do(func() {
		close(c.stopped)
		c.cancel()
		c.inErr = c.in.Close()
	})
	return c.inErr
}

func (c *Conn) isStopped() bool {
	select {
	case <-c.stopped:
		return true
	default:
		return false
	}
}

// Call sends a request and decodes its answer into result, unless result is nil.
func (c *Conn) Call(ctx context.Context, method string, params, result any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	ch := make(chan *message, 1)
	c.mu.Lock()
	c.next++
	id := c.next
	key := strconv.FormatInt(id, 10)
	c.pending[key] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, key)
		c.mu.Unlock()
	}()
	if err := c.write(ctx, &message{JSONRPC: "2.0", ID: json.Value(key), Method: method, Params: raw}); err != nil {
		return err
	}
	var resp *message
	select {
	case resp = <-ch:
	case <-c.stopped:
		select {
		case resp = <-ch:
		default:
			return ErrClosed
		}
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	if resp.Error != nil {
		return resp.Error
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(resp.Result, result); err != nil {
		return fmt.Errorf("codex's answer to %s: %w", method, err)
	}
	return nil
}

// Notify sends a notification.
func (c *Conn) Notify(ctx context.Context, method string) error {
	return c.write(ctx, &message{JSONRPC: "2.0", Method: method})
}

// write writes one line. A context that ends while the server doesn't read the line ends the connection, as a line
// cut short would garble every one after it.
func (c *Conn) write(ctx context.Context, m *message) error {
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	select {
	case c.writing <- struct{}{}:
	case <-c.stopped:
		return ErrClosed
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	defer func() { <-c.writing }()
	switch {
	case c.isStopped():
		return ErrClosed
	case ctx.Err() != nil:
		return context.Cause(ctx)
	}
	cut := context.AfterFunc(ctx, func() { _ = c.Close() })
	_, err = c.in.Write(append(line, '\n'))
	cutShort := !cut()
	switch {
	case err == nil:
		return nil
	case cutShort:
		return context.Cause(ctx)
	}
	_ = c.Close()
	return fmt.Errorf("%w: %w", ErrClosed, err)
}

func (c *Conn) read(out io.Reader) {
	err := c.readLines(out)
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	_ = c.Close()
	close(c.msgs)
	close(c.done)
}

func (c *Conn) readLines(out io.Reader) error {
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64*1024), MaxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue // not a message: a stray line must not end the session
		}
		line = bytes.Clone(line) // the scanner reuses its buffer
		var m message
		if err := json.Unmarshal(line, &m); err != nil {
			return fmt.Errorf("a line codex wrote isn't JSON-RPC: %w", err)
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			c.serve(&m)
		case m.Method != "":
			if m.Method == NotifyRequestResolved {
				var r ResolvedNotification
				if json.Unmarshal(m.Params, &r) == nil {
					c.mu.Lock()
					cancel := c.inbound[string(r.RequestID)]
					c.mu.Unlock()
					if cancel != nil {
						cancel()
					}
				}
			}
			select {
			case c.msgs <- Notification{Method: m.Method, Params: m.Params}:
			case <-c.stopped:
			}
		case len(m.ID) > 0:
			c.mu.Lock()
			ch := c.pending[string(m.ID)]
			delete(c.pending, string(m.ID))
			c.mu.Unlock()
			if ch != nil {
				ch <- &m
			}
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return fmt.Errorf("codex wrote a line longer than %d bytes", MaxLine)
	}
	return sc.Err()
}

// serve answers a request of the server's in its own goroutine, so a person's approval that takes minutes holds up
// nothing else.
func (c *Conn) serve(m *message) {
	ctx, cancel := context.WithCancel(c.ctx)
	id, method, params := m.ID, m.Method, m.Params
	c.mu.Lock()
	c.inbound[string(id)] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.inbound, string(id))
			c.mu.Unlock()
			cancel()
		}()
		var result any
		err := fmt.Errorf("unsupported request %q", method)
		if c.handler != nil {
			result, err = c.handler(ctx, method, params)
		}
		if ctx.Err() != nil {
			return // resolved without this answer, or the connection ended
		}
		resp := &message{JSONRPC: "2.0", ID: id}
		if err != nil {
			resp.Error = &RPCError{Code: -32603, Message: err.Error()}
		} else if resp.Result, err = json.Marshal(result); err != nil {
			resp.Result, resp.Error = nil, &RPCError{Code: -32603, Message: err.Error()}
		}
		_ = c.write(c.ctx, resp) // a failed write ends the connection
	}()
}
