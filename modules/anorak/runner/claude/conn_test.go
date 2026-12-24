// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude_test

import (
	"bufio"
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/anorak/runner/claude/claudetest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func connect(t *testing.T, f *claudetest.Fake, h claude.Handler) *claude.Conn {
	stdin, stdout, wait := f.Pipe()
	c := claude.NewConn(stdin, stdout, h)
	t.Cleanup(func() {
		_ = c.Close()
		assert.NoError(t, wait())
	})
	return c
}

// untilResult reads messages until a turn's result.
func untilResult(t *testing.T, c *claude.Conn) []claude.Message {
	t.Helper()
	var msgs []claude.Message
	timeout := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-c.Messages():
			require.True(t, ok, "the output ended before the result: %v", c.Err())
			msgs = append(msgs, m)
			if m.Type == claude.TypeResult {
				return msgs
			}
		case <-timeout:
			t.Fatal("no result")
		}
	}
}

// TestConnTurn plays a turn as the CLI does with partial messages and a PreToolUse hook: streamed text, a tool call
// the hook hands to can_use_tool, which allows it with the input it asked about, one the hook denies, and the result.
func TestConnTurn(t *testing.T) {
	var decisions []claudetest.Decision
	f := &claudetest.Fake{SessionID: "9bfa6957-4c5f-4643-8aad-ccb54671cf00", Model: "claude-haiku-5-5", Turn: func(turn *claudetest.Turn, text string) {
		turn.Text("Hel", "lo")
		decisions = append(decisions, turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "echo hi"}))
		turn.ToolResult("toolu_1", "hi", false)
		decisions = append(decisions, turn.ToolUse("toolu_2", "Write", map[string]string{"file_path": "x"}))
		turn.Text("done")
	}}
	var hooked []claude.HookInput
	var asked []*claude.CanUseTool
	c := connect(t, f, claude.Handler{
		HookCallback: func(_ context.Context, req *claude.HookCallback) (*claude.HookOutput, error) {
			hooked = append(hooked, req.Input)
			if req.Input.ToolName == "Write" {
				return claude.PreToolUse(claude.Deny, "no writes in a plan"), nil
			}
			return claude.PreToolUse(claude.Ask, ""), nil
		},
		CanUseTool: func(_ context.Context, req *claude.CanUseTool) (*claude.PermissionResult, error) {
			asked = append(asked, req)
			return &claude.PermissionResult{Behavior: claude.Allow}, nil
		},
	})
	hooks := map[string][]claude.HookMatcher{"PreToolUse": {{Matcher: "*", HookCallbackIDs: []string{"hook_0"}, Timeout: 60}}}
	ready, err := c.Initialize(t.Context(), hooks)
	require.NoError(t, err)
	assert.Equal(t, "0.0.0-fake", ready.Version)
	assert.Equal(t, hooks, f.Hooks())
	b, err := json.Marshal(ready)
	require.NoError(t, err)
	assert.NotContains(t, string(b), claudetest.Account, "the signed-in account is never kept")

	require.NoError(t, c.SendUser(t.Context(), "go"))
	msgs := untilResult(t, c)
	assert.Equal(t, []string{"go"}, f.UserTexts())

	var types, deltas []string
	for _, m := range msgs {
		types = append(types, m.Type)
		if m.Type == claude.TypeStreamEvent {
			ev, err := m.StreamEvent()
			require.NoError(t, err)
			if ev.Event.Type == "content_block_delta" {
				deltas = append(deltas, ev.Event.Delta.Text)
			}
		}
	}
	assert.Equal(t, claude.TypeSystem, types[0])
	assert.Equal(t, []string{"Hel", "lo", "done"}, deltas)
	sys, err := msgs[0].SystemInit()
	require.NoError(t, err)
	assert.Equal(t, f.SessionID, sys.SessionID)
	assert.Equal(t, f.SessionID, msgs[0].SessionID)
	_, err = msgs[0].Result()
	assert.ErrorAs(t, err, new(*claude.UnexpectedMessageError))

	var tools, results []claude.ContentBlock
	for _, m := range msgs {
		switch m.Type {
		case claude.TypeAssistant:
			a, err := m.Assistant()
			require.NoError(t, err)
			for _, b := range a.Message.Content {
				if b.Type == "tool_use" {
					tools = append(tools, b)
				}
			}
		case claude.TypeUser:
			u, err := m.User()
			require.NoError(t, err)
			blocks, err := u.Blocks()
			require.NoError(t, err)
			results = append(results, blocks...)
		}
	}
	require.Len(t, tools, 2)
	assert.Equal(t, "Bash", tools[0].Name)
	assert.JSONEq(t, `{"command":"echo hi"}`, string(tools[0].Input))
	require.Len(t, results, 1)
	assert.Equal(t, "toolu_1", results[0].ToolUseID)
	assert.JSONEq(t, `"hi"`, string(results[0].Content))

	require.Len(t, hooked, 2)
	assert.Equal(t, "PreToolUse", hooked[0].HookEventName)
	assert.JSONEq(t, `{"command":"echo hi"}`, string(hooked[0].ToolInput))
	require.Len(t, asked, 1, "a call the hook denies never reaches can_use_tool")
	assert.Equal(t, "toolu_1", asked[0].ToolUseID)
	require.Len(t, decisions, 2)
	assert.Equal(t, claude.Allow, decisions[0].Behavior)
	assert.JSONEq(t, `{"command":"echo hi"}`, string(decisions[0].Input), "an allow runs the input it asked about")
	assert.Equal(t, claude.Deny, decisions[1].Behavior)
	assert.Equal(t, "no writes in a plan", decisions[1].Message)

	res, err := msgs[len(msgs)-1].Result()
	require.NoError(t, err)
	assert.Equal(t, claude.ResultSuccess, res.Subtype)
	assert.False(t, res.IsError)
	assert.Equal(t, "done", res.Result)
	assert.Equal(t, int64(88), res.Usage.OutputTokens)
	assert.InDelta(t, 0.0024, res.ModelUsage["claude-haiku-5-5"].CostUSD, 1e-9)
	require.Len(t, res.PermissionDenials, 1)
	assert.Equal(t, "Write", res.PermissionDenials[0].ToolName)
}

// TestConnInterrupt interrupts a turn while can_use_tool waits for a person: the CLI cancels the request, which ends
// its handler without an answer, the turn ends with an error result, and the session takes the next message.
func TestConnInterrupt(t *testing.T) {
	waiting := make(chan struct{})
	f := &claudetest.Fake{SessionID: "s", Model: "m", Turn: func(turn *claudetest.Turn, text string) {
		if text == "again" {
			turn.Text("back")
			return
		}
		turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "make"})
	}}
	cancelled := make(chan error, 1)
	c := connect(t, f, claude.Handler{CanUseTool: func(ctx context.Context, _ *claude.CanUseTool) (*claude.PermissionResult, error) {
		close(waiting)
		<-ctx.Done()
		cancelled <- ctx.Err()
		return &claude.PermissionResult{Behavior: claude.Allow}, nil
	}})
	_, err := c.Initialize(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, c.SetPermissionMode(t.Context(), "plan"))
	require.NoError(t, c.SetModel(t.Context(), "claude-opus-5-5"))
	assert.Equal(t, []string{"plan"}, f.PermissionModes())
	assert.Equal(t, []string{"claude-opus-5-5"}, f.Models())

	require.NoError(t, c.SendUser(t.Context(), "build it"))
	<-waiting // the turn's messages so far wait in the connection's buffer, which leaves room for the interrupt's answer
	require.NoError(t, c.Interrupt(t.Context()))
	assert.ErrorIs(t, <-cancelled, context.Canceled)
	msgs := untilResult(t, c)
	res, err := msgs[len(msgs)-1].Result()
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Equal(t, claude.ResultErrorDuring, res.Subtype)
	u, err := msgs[len(msgs)-2].User()
	require.NoError(t, err)
	blocks, err := u.Blocks()
	require.NoError(t, err)
	assert.Equal(t, "[Request interrupted by user]", blocks[0].Text)

	require.NoError(t, c.SendUser(t.Context(), "again"))
	msgs = untilResult(t, c)
	res, err = msgs[len(msgs)-1].Result()
	require.NoError(t, err)
	assert.Equal(t, "back", res.Result)
}

// peer is the CLI's side of a connection, written by hand.
type peer struct {
	in  *bufio.Scanner // what the connection writes
	out *io.PipeWriter
}

func connectPeer(t *testing.T, h claude.Handler) (*claude.Conn, *peer) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	c := claude.NewConn(inW, outR, h)
	t.Cleanup(func() {
		_ = c.Close()
		_ = outW.Close()
	})
	return c, &peer{in: bufio.NewScanner(inR), out: outW}
}

// wireLine is a line the connection writes, as far as the tests look.
type wireLine struct {
	RequestID string `json:"request_id"`
	Response  struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	} `json:"response"`
}

func (p *peer) read(t *testing.T) wireLine {
	t.Helper()
	require.True(t, p.in.Scan())
	var m wireLine
	require.NoError(t, json.Unmarshal(p.in.Bytes(), &m))
	return m
}

func (p *peer) write(t *testing.T, line string) {
	t.Helper()
	_, err := io.WriteString(p.out, line+"\n")
	require.NoError(t, err)
}

// TestConnWire covers what a real CLI rarely does: a refused control request, a request the runner doesn't
// handle, stray output, and a line past the limit, which ends the connection and fails what waits on it.
func TestConnWire(t *testing.T) {
	c, p := connectPeer(t, claude.Handler{})

	errc := make(chan error, 1)
	go func() { errc <- c.SetModel(t.Context(), "nope") }()
	req := p.read(t)
	p.write(t, `{"type":"control_response","response":{"subtype":"error","request_id":"`+req.RequestID+`","error":"unknown model"}}`)
	var refused *claude.ControlError
	require.ErrorAs(t, <-errc, &refused)
	assert.Equal(t, "unknown model", refused.Message)

	p.write(t, `{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`)
	resp := p.read(t).Response
	assert.Equal(t, "error", resp.Subtype, "no handler for it")
	assert.Equal(t, "r1", resp.RequestID)

	p.write(t, `{"type":"user","session_id":"s","message":{"content":"cut inside an emoji \ud83d, a stray byte `+"\xff"+`, an escaped \\ud83d"}}`)
	m := <-c.Messages()
	u, err := m.User()
	require.NoError(t, err, "a lone surrogate, as a cut that splits an emoji leaves, doesn't end the session")
	blocks, err := u.Blocks()
	require.NoError(t, err)
	assert.Equal(t, `cut inside an emoji `+"\uFFFD"+`, a stray byte `+"\uFFFD"+`, an escaped \ud83d`, blocks[0].Text)

	p.write(t, "a stray line")
	p.write(t, `{"type":"system","subtype":"status","session_id":"s"}`)
	m = <-c.Messages()
	assert.Equal(t, "status", m.Subtype)

	go func() { errc <- c.Interrupt(context.Background()) }()
	p.read(t)
	go func() {
		_, _ = io.WriteString(p.out, `{"type":"assistant","text":"`+strings.Repeat("x", claude.MaxLine)+"\"}\n")
	}()
	<-c.Done()
	assert.ErrorContains(t, c.Err(), "longer than")
	assert.ErrorIs(t, <-errc, claude.ErrClosed, "a request waiting for its answer ends with the connection")
	_, ok := <-c.Messages()
	assert.False(t, ok)
	assert.ErrorIs(t, c.SendUser(t.Context(), "late"), claude.ErrClosed, "the end of the output ends the connection")
	assert.False(t, p.in.Scan(), "and closes the CLI's input")
}

// TestConnUserImages sends a user message with images as content blocks after its text, and one without as plain text.
func TestConnUserImages(t *testing.T) {
	c, p := connectPeer(t, claude.Handler{})
	go func() {
		_ = c.SendUser(t.Context(), "match this", claude.Image{MediaType: "image/png", Data: []byte("png")})
	}()
	require.True(t, p.in.Scan())
	assert.JSONEq(t, `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"match this"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"cG5n"}}]},"parent_tool_use_id":null,"session_id":""}`, p.in.Text())
	go func() { _ = c.SendUser(t.Context(), "go") }()
	require.True(t, p.in.Scan())
	assert.JSONEq(t, `{"type":"user","message":{"role":"user","content":"go"},"parent_tool_use_id":null,"session_id":""}`, p.in.Text())
}

// TestConnClose ends a connection while a handler waits for a person and a request waits for its answer, and the
// CLI's output stays open: both return, and the handler's request gets no answer.
func TestConnClose(t *testing.T) {
	started := make(chan struct{})
	ended := make(chan error, 1)
	c, p := connectPeer(t, claude.Handler{CanUseTool: func(ctx context.Context, _ *claude.CanUseTool) (*claude.PermissionResult, error) {
		close(started)
		<-ctx.Done()
		ended <- ctx.Err()
		return &claude.PermissionResult{Behavior: claude.Allow}, nil
	}})
	p.write(t, `{"type":"control_request","request_id":"r1","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{}}}`)
	<-started
	errc := make(chan error, 1)
	go func() { errc <- c.SetModel(context.Background(), "m") }()
	p.read(t)
	require.NoError(t, c.Close())
	assert.ErrorIs(t, <-ended, context.Canceled)
	assert.ErrorIs(t, <-errc, claude.ErrClosed)
	assert.False(t, p.in.Scan(), "no answer follows the close")
	assert.ErrorIs(t, c.SendUser(t.Context(), "late"), claude.ErrClosed)
	p.write(t, `{"type":"result","subtype":"error_during_execution","is_error":true,"startup_failure_reason":"resume_target_not_found"}`)
	require.NoError(t, p.out.Close())
	assert.Equal(t, "resume_target_not_found", c.StartupFailure(), "kept though the connection had closed")
}

// stuckInput is a CLI's input it never reads: a write waits until the input closes.
type stuckInput struct {
	entered, closed   chan struct{}
	entering, closing sync.Once
}

func (s *stuckInput) Write([]byte) (int, error) {
	s.entering.Do(func() { close(s.entered) })
	<-s.closed
	return 0, io.ErrClosedPipe
}

func (s *stuckInput) Close() error {
	s.closing.Do(func() { close(s.closed) })
	return nil
}

// TestConnStuckInput is a CLI that stops reading its input: a context that ended sends nothing, one that ends while
// waiting for another write returns, and one that ends during a write ends the connection, which frees the rest.
func TestConnStuckInput(t *testing.T) {
	in := &stuckInput{entered: make(chan struct{}), closed: make(chan struct{})}
	outR, outW := io.Pipe()
	t.Cleanup(func() { _ = outW.Close() })
	c := claude.NewConn(in, outR, claude.Handler{})

	ended, cancel := context.WithCancel(t.Context())
	cancel()
	assert.ErrorIs(t, c.Interrupt(ended), context.Canceled)
	select {
	case <-in.entered:
		t.Fatal("a request whose context ended was sent")
	default:
	}

	writing, cancelWrite := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- c.Interrupt(writing) }()
	<-in.entered
	waiting, cancelWaiting := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancelWaiting()
	assert.ErrorIs(t, c.SetModel(waiting, "m"), context.DeadlineExceeded)
	select {
	case err := <-errc:
		t.Fatalf("the write ended early: %v", err)
	default:
	}
	queued := make(chan error, 1)
	go func() { queued <- c.SetPermissionMode(context.Background(), "plan") }()
	cancelWrite()
	assert.ErrorIs(t, <-errc, context.Canceled)
	assert.ErrorIs(t, <-queued, claude.ErrClosed, "the cut-short write ended the connection")
	assert.ErrorIs(t, c.SendUser(t.Context(), "late"), claude.ErrClosed)
}
