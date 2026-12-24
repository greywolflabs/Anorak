// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"strconv"
	"sync"

	"gitea.dev/modules/json"
)

// MaxLine is the longest line the CLI may write; a longer one ends the connection. Tool results with images are the
// longest lines it writes.
const MaxLine = 16 * 1024 * 1024

// ErrClosed is a connection whose input was closed, or whose CLI's output ended.
var ErrClosed = errors.New("the claude connection is closed")

// ControlError is a control request the CLI answered with an error.
type ControlError struct{ Message string }

func (e *ControlError) Error() string { return "claude refused the request: " + e.Message }

// Handler answers the control requests the CLI sends. A nil function answers its requests with an error. Each request
// runs in its own goroutine, and its context ends when the CLI cancels it or the connection ends; an answer after that
// is dropped.
type Handler struct {
	CanUseTool   func(ctx context.Context, req *CanUseTool) (*PermissionResult, error)
	HookCallback func(ctx context.Context, req *HookCallback) (*HookOutput, error)
	MCPMessage   func(ctx context.Context, req *MCPMessage) (json.Value, error)
}

// Conn is a connection to a running CLI over its standard input and output.
type Conn struct {
	in      io.WriteCloser
	handler Handler
	msgs    chan Message
	done    chan struct{} // the CLI's output ended
	stopped chan struct{} // the connection is over: closed, or the CLI's output ended
	stop    sync.Once
	inErr   error         // closing the input's, set within stop
	writing chan struct{} // held by the write under way, one at a time so frames never mix

	ctx    context.Context // the inbound requests', ended with the connection
	cancel context.CancelFunc

	mu      sync.Mutex
	next    int
	pending map[string]chan responseBody
	inbound map[string]context.CancelFunc
	err     error  // why the output ended, set before done closes
	failure string // a result's startup_failure_reason, kept also when nobody received it
}

// NewConn starts reading out, the CLI's standard output; in is its standard input.
func NewConn(in io.WriteCloser, out io.Reader, h Handler) *Conn {
	c := &Conn{
		in: in, handler: h,
		msgs: make(chan Message, 64), done: make(chan struct{}), stopped: make(chan struct{}), writing: make(chan struct{}, 1),
		pending: map[string]chan responseBody{}, inbound: map[string]context.CancelFunc{},
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	go c.read(out)
	return c
}

// Messages are the CLI's messages in order, other than control messages; the channel closes when its output ends.
// Reading stops while nobody receives, so the goroutine that receives must not wait for a control request's answer.
func (c *Conn) Messages() <-chan Message { return c.msgs }

// Done closes when the CLI's output ends.
func (c *Conn) Done() <-chan struct{} { return c.done }

// StartupFailure waits for the CLI's output to end and answers why it said it couldn't start, empty when it didn't.
func (c *Conn) StartupFailure() string {
	<-c.done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failure
}

// Err is why the CLI's output ended, nil at its end; it is set once Done closes.
func (c *Conn) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Close ends the connection: it closes the CLI's input, which ends the CLI, and drops the messages it writes from
// then on.
func (c *Conn) Close() error { return c.shutdown() }

// shutdown ends the connection once, as Close or the end of the CLI's output does: writes are refused, the input
// closes, which also ends a write the CLI doesn't read, handlers' contexts end, and requests waiting for answers return.
func (c *Conn) shutdown() error {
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

// Initialize registers hooks; it is the first request of a session.
func (c *Conn) Initialize(ctx context.Context, hooks map[string][]HookMatcher) (*InitializeResponse, error) {
	raw, err := c.InitializeRaw(ctx, hooks)
	if err != nil {
		return nil, err
	}
	resp := &InitializeResponse{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, resp); err != nil {
			return nil, fmt.Errorf("claude's answer to initialize: %w", err)
		}
	}
	return resp, nil
}

// InitializeRaw is Initialize with the CLI's answer as it came.
func (c *Conn) InitializeRaw(ctx context.Context, hooks map[string][]HookMatcher) (json.Value, error) {
	return c.request(ctx, &initializeRequest{Subtype: "initialize", Hooks: hooks})
}

// Interrupt stops the current turn, which ends with an error result; the session goes on.
func (c *Conn) Interrupt(ctx context.Context) error {
	_, err := c.request(ctx, &subtypeOnly{Subtype: "interrupt"})
	return err
}

// SetPermissionMode changes the session's permission mode.
func (c *Conn) SetPermissionMode(ctx context.Context, mode string) error {
	_, err := c.request(ctx, &permissionModeRequest{Subtype: "set_permission_mode", Mode: mode})
	return err
}

// ContextUsage asks what is in the session's context, an answer the CLI doesn't document.
func (c *Conn) ContextUsage(ctx context.Context) (*ContextUsage, error) {
	raw, err := c.request(ctx, &subtypeOnly{Subtype: "get_context_usage"})
	if err != nil {
		return nil, err
	}
	u := &ContextUsage{}
	return u, json.Unmarshal(raw, u)
}

// SetModel changes the session's model.
func (c *Conn) SetModel(ctx context.Context, model string) error {
	_, err := c.request(ctx, &modelRequest{Subtype: "set_model", Model: model})
	return err
}

// SendUser sends a user message, which starts a turn, or queues one while a turn runs, with the images after its text.
func (c *Conn) SendUser(ctx context.Context, text string, images ...Image) error {
	var content any = text
	if len(images) > 0 {
		blocks := []contentBlock{{Type: "text", Text: text}}
		for _, img := range images {
			blocks = append(blocks, contentBlock{Type: "image", Source: &imageSource{Type: "base64", MediaType: img.MediaType, Data: base64.StdEncoding.EncodeToString(img.Data)}})
		}
		content = blocks
	}
	return c.write(ctx, &userMessage{Type: TypeUser, Message: userContent{Role: "user", Content: content}})
}

// write writes one line. A context that ends while the CLI doesn't read the line ends the connection, as a line cut
// short would garble every one after it; one that ends before the line starts sends nothing.
func (c *Conn) write(ctx context.Context, v any) error {
	line, err := json.Marshal(v)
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
	cut := context.AfterFunc(ctx, func() { _ = c.shutdown() })
	_, err = c.in.Write(append(line, '\n'))
	cutShort := !cut()
	switch {
	case err == nil:
		return nil
	case cutShort:
		return context.Cause(ctx)
	}
	_ = c.shutdown() // the line may be cut short
	return fmt.Errorf("%w: %w", ErrClosed, err)
}

func (c *Conn) request(ctx context.Context, req any) (json.Value, error) {
	ch := make(chan responseBody, 1)
	c.mu.Lock()
	c.next++
	id := fmt.Sprintf("req_%d_%08x", c.next, rand.Uint32())
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if err := c.write(ctx, &controlRequest{Type: "control_request", RequestID: id, Request: req}); err != nil {
		return nil, err
	}
	var resp responseBody
	select {
	case resp = <-ch:
	case <-c.stopped:
		select {
		case resp = <-ch:
		default:
			return nil, ErrClosed
		}
	case <-ctx.Done():
		return nil, context.Cause(ctx)
	}
	if resp.Subtype != "success" {
		return nil, &ControlError{Message: resp.Error}
	}
	return resp.Response, nil
}

func (c *Conn) read(out io.Reader) {
	err := c.readLines(out)
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	_ = c.shutdown()
	close(c.msgs)
	close(c.done)
}

func (c *Conn) readLines(out io.Reader) error {
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64*1024), MaxLine)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue // not a message: the CLI writes nothing else there, but a stray line must not end the session
		}
		raw := bytes.Clone(line)
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			raw = repairText(raw)
			if json.Unmarshal(raw, &env) != nil {
				return fmt.Errorf("a line claude wrote isn't JSON: %w", err)
			}
		}
		switch env.Type {
		case "control_response":
			var body responseBody
			if err := json.Unmarshal(env.Response, &body); err != nil {
				return fmt.Errorf("a control response claude wrote: %w", err)
			}
			c.mu.Lock()
			ch := c.pending[body.RequestID]
			delete(c.pending, body.RequestID)
			c.mu.Unlock()
			if ch != nil {
				ch <- body
			}
		case "control_request":
			c.serve(env.RequestID, env.Request)
		case "control_cancel_request":
			c.mu.Lock()
			cancel := c.inbound[env.RequestID]
			c.mu.Unlock()
			if cancel != nil {
				cancel()
			}
		default:
			m := Message{Type: env.Type, Subtype: env.Subtype, SessionID: env.SessionID, Raw: raw}
			if r, err := m.Result(); err == nil && r.StartupFailureReason != "" {
				c.mu.Lock()
				c.failure = r.StartupFailureReason
				c.mu.Unlock()
			}
			select {
			case c.msgs <- m:
			case <-c.stopped:
			}
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		return fmt.Errorf("claude wrote a line longer than %d bytes", MaxLine)
	}
	return sc.Err()
}

// repairText replaces what the JSON decoder refuses in strings with U+FFFD: invalid UTF-8, and the lone surrogate
// escapes a JavaScript string cut inside an emoji leaves, as a tool's output cut to a length can be.
func repairText(line []byte) []byte {
	line = bytes.ToValidUTF8(line, []byte("\uFFFD"))
	surrogate := func(b []byte, lo, hi rune) bool {
		if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
			return false
		}
		r, err := strconv.ParseUint(string(b[2:6]), 16, 16)
		return err == nil && rune(r) >= lo && rune(r) <= hi
	}
	out := make([]byte, 0, len(line))
	for i := 0; i < len(line); {
		switch {
		case line[i] != '\\' || i+1 == len(line):
			out = append(out, line[i])
			i++
		case surrogate(line[i:], 0xD800, 0xDBFF) && surrogate(line[i+6:], 0xDC00, 0xDFFF):
			out = append(out, line[i:i+12]...)
			i += 12
		case surrogate(line[i:], 0xD800, 0xDFFF):
			out = append(out, `\ufffd`...)
			i += 6
		default:
			out = append(out, line[i:i+2]...) // any other escape, \\ included, so its second byte never starts one
			i += 2
		}
	}
	return out
}

// serve answers an inbound control request in its own goroutine, so a person's approval that takes minutes holds up
// nothing else.
func (c *Conn) serve(id string, raw json.Value) {
	ctx, cancel := context.WithCancel(c.ctx)
	c.mu.Lock()
	c.inbound[id] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.inbound, id)
			c.mu.Unlock()
			cancel()
		}()
		resp, err := c.dispatch(ctx, raw)
		if ctx.Err() != nil {
			return // the CLI cancelled it, or the connection ended: nobody waits for the answer
		}
		body := responseBody{Subtype: "success", RequestID: id, Response: resp}
		if err != nil {
			body = responseBody{Subtype: "error", RequestID: id, Error: err.Error()}
		}
		_ = c.write(c.ctx, &controlResponse{Type: "control_response", Response: body}) // a failed write ends the connection
	}()
}

func (c *Conn) dispatch(ctx context.Context, raw json.Value) (json.Value, error) {
	var req subtypeOnly
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	switch req.Subtype {
	case "can_use_tool":
		if c.handler.CanUseTool == nil {
			break
		}
		var r CanUseTool
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		res, err := c.handler.CanUseTool(ctx, &r)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return nil, errors.New("no answer")
		}
		if res.Behavior == Allow && len(res.UpdatedInput) == 0 {
			res.UpdatedInput = r.Input // the CLI runs the tool with the input an allow names
		}
		return json.Marshal(res)
	case "hook_callback":
		if c.handler.HookCallback == nil {
			break
		}
		var r HookCallback
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		res, err := c.handler.HookCallback(ctx, &r)
		if err != nil {
			return nil, err
		}
		if res == nil {
			return nil, errors.New("no answer")
		}
		return json.Marshal(res)
	case "mcp_message":
		if c.handler.MCPMessage == nil {
			break
		}
		var r MCPMessage
		if err := json.Unmarshal(raw, &r); err != nil {
			return nil, err
		}
		res, err := c.handler.MCPMessage(ctx, &r)
		if err != nil {
			return nil, err
		}
		return json.Marshal(&mcpResponse{MCPResponse: res})
	}
	return nil, fmt.Errorf("unsupported control request %q", req.Subtype)
}
