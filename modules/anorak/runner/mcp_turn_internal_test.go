// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"net/http"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const turnProgramToken = "tok-turn-0123456789"

// turnSandbox starts its programs as an in-process MCP server with a read (lookup) and a tool it doesn't call read-only
// (post), counting starts and posts; exit ends the running one as a crash would.
type turnSandbox struct {
	mu     sync.Mutex
	starts []MCPStart
	people []int64
	posts  int
	exit   func()
	slow   chan struct{} // the tool slow answers when it closes; it tells started first
	inSlow chan struct{}
}

func (s *turnSandbox) StartMCP(_ context.Context, person int64, _ io.Writer, start *MCPStart) (*Process, error) {
	s.mu.Lock()
	s.starts, s.people = append(s.starts, *start), append(s.people, person)
	s.mu.Unlock()
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	srv := mcp.NewServer(&mcp.Implementation{Name: "prog"}, nil)
	schema := map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}
	srv.AddTool(&mcp.Tool{Name: "lookup", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]string
		_ = json.Unmarshal(req.Params.Arguments, &args)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + args["q"] + " with " + start.Env["TOKEN"]}}}, nil
	})
	srv.AddTool(&mcp.Tool{Name: "post", InputSchema: schema}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		s.mu.Lock()
		s.posts++
		s.mu.Unlock()
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "posted"}}}, nil
	})
	srv.AddTool(&mcp.Tool{Name: "slow", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		s.inSlow <- struct{}{}
		select {
		case <-s.slow:
		case <-ctx.Done():
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "slow"}}}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(ctx, &mcp.IOTransport{Reader: serverIn, Writer: serverOut})
	}()
	stop := func() error {
		cancel()
		_ = serverIn.Close()
		_ = clientIn.Close()
		return nil
	}
	s.mu.Lock()
	s.exit = func() { _ = stop() }
	s.mu.Unlock()
	return NewProcess(clientOut, clientIn, func() error { <-done; return nil }, stop), nil
}

// TestProgramNodeTools: a node turn's program server starts as the turn's person on its first call, its environment
// fetched then and its tools listed once, and serves the turn's later calls; each call asks the server first and
// brings it the answer, its secrets hidden. A write (as the snapshot or the running program calls it) has a key, kept
// when an answer is lost, so the same call again is the same write; a tool the program no longer lists fails, a
// program that exited starts again with a fresh environment, and the turn's end stops it.
func TestProgramNodeTools(t *testing.T) {
	defer test.MockVariableValue(&nodeToolRetryFor, time.Millisecond)()
	program := &agent.NodeMCPProgram{Command: "prog-mcp", Args: []string{"--stdio"}, EnvNames: []string{"TOKEN"}, Digest: "d"}
	node := &agent.NodeTurn{
		Tools:    []string{"prog.lookup", "prog.post", "prog.gone"},
		Outputs:  []agent.NodeOutput{{Name: "done", Type: agent.OutputBoolean}},
		MaxTurns: 3,
		MCPTools: []agent.NodeMCPTool{
			{Name: "prog.lookup", InputSchema: json.Value(`{"type":"object"}`), Program: program},
			{Name: "prog.post", InputSchema: json.Value(`{"type":"object"}`), Program: program}, // a read when the node started
			{Name: "prog.gone", InputSchema: json.Value(`{"type":"object"}`), Program: program},
		},
	}
	specs := []agent.NodeToolSpec{{Name: "prog__lookup"}, {Name: "prog__post"}, {Name: "prog__gone"}}
	sb := &turnSandbox{}
	envs := 0
	programs := newTurnPrograms(t.Context(), sb, 2, func(context.Context, string) (*agent.MCPEnvResponse, error) {
		envs++
		return &agent.MCPEnvResponse{Env: map[string]string{"TOKEN": turnProgramToken}, Secrets: []string{turnProgramToken}}, nil
	})
	var mu sync.Mutex
	var steps []agent.NodeToolCall
	lose := map[agent.NodeToolStep]int{}
	call := func(_ context.Context, name string, c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
		mu.Lock()
		defer mu.Unlock()
		steps = append(steps, c)
		if lose[c.Step] > 0 {
			lose[c.Step]--
			return nil, &APIError{Status: http.StatusBadGateway}
		}
		if c.Step == agent.NodeToolStart {
			return &agent.NodeToolAnswer{Go: true, Write: c.Key != ""}, nil
		}
		var result mcp.CallToolResult
		if err := json.Unmarshal(c.Result, &result); err != nil {
			return &agent.NodeToolAnswer{Refused: c.Error}, nil
		}
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return &agent.NodeToolAnswer{Refused: "not text"}, nil
		}
		return &agent.NodeToolAnswer{Outputs: map[string]string{"text": text.Text}}, nil
	}
	tools, err := nodeTools(node, t.TempDir(), nil, specs, call, programs, false, nil)
	require.NoError(t, err)
	byName := map[string]Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
	}

	out, err := byName["prog__lookup"].Call(t.Context(), json.Value(`{"q":"otter"}`))
	require.NoError(t, err)
	assert.Contains(t, out, "Reference only")
	assert.Contains(t, out, "found otter with ***", "the program's secret is hidden before the answer leaves the host")
	require.Len(t, steps, 2)
	assert.Equal(t, agent.NodeToolCall{Input: json.Value(`{"q":"otter"}`), Step: agent.NodeToolStart}, steps[0], "a read: no key")
	assert.NotContains(t, string(steps[1].Result), turnProgramToken)
	assert.Equal(t, []MCPStart{{Command: "prog-mcp", Args: []string{"--stdio"}, Env: map[string]string{"TOKEN": turnProgramToken}, Turn: true}}, sb.starts)
	assert.Equal(t, []int64{2}, sb.people, "as the turn's person")

	_, err = byName["prog__gone"].Call(t.Context(), json.Value(`{}`))
	require.EqualError(t, err, "prog no longer lists the tool gone")

	steps, lose[agent.NodeToolStart] = nil, 1 // the start's answer is lost: it may have reserved the write
	_, err = byName["prog__post"].Call(t.Context(), json.Value(`{"q":"hi"}`))
	require.ErrorContains(t, err, "call it again with the same fields")
	assert.True(t, steps[0].LiveWrite, "the running program calls it a write")
	key := steps[0].Key
	require.NotEmpty(t, key)
	assert.Zero(t, sb.posts, "never called without the server's go")

	steps, lose[agent.NodeToolFinish] = nil, 1 // the finish's answer is lost after the program wrote
	_, err = byName["prog__post"].Call(t.Context(), json.Value(`{"q":"hi"}`))
	require.ErrorContains(t, err, "may or may not have happened")
	assert.Equal(t, key, steps[0].Key, "the same call again keeps its key")
	assert.Equal(t, key, steps[1].Key, "the finish brings the write's key")
	assert.Equal(t, 1, sb.posts)

	steps = nil
	out, err = byName["prog__post"].Call(t.Context(), json.Value(`{"q":"hi"}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"text":"posted"}`, out)
	assert.Equal(t, key, steps[0].Key, "still the same write, which the server answers or refuses")
	assert.Equal(t, 1, envs, "one start served every call")

	sb.exit()
	require.Eventually(t, func() bool {
		_, err := byName["prog__lookup"].Call(t.Context(), json.Value(`{"q":"seal"}`))
		return err == nil
	}, 5*time.Second, 20*time.Millisecond)
	assert.Equal(t, 2, envs, "a program that exited starts again, its environment fetched again")
	assert.Len(t, sb.starts, 2)

	programs.close()
	_, err = byName["prog__lookup"].Call(t.Context(), json.Value(`{"q":"seal"}`))
	require.EqualError(t, err, "the turn has ended")
}

// TestProgramNodeToolsRefused: a host that can't start programs refuses a node listing one, and an environment the
// server refuses is the tool's error, never a start.
func TestProgramNodeToolsRefused(t *testing.T) {
	program := &agent.NodeMCPProgram{Command: "prog-mcp", Digest: "d"}
	node := &agent.NodeTurn{
		Tools: []string{"prog.lookup"}, Outputs: []agent.NodeOutput{{Name: "done", Type: agent.OutputBoolean}}, MaxTurns: 1,
		MCPTools: []agent.NodeMCPTool{{Name: "prog.lookup", InputSchema: json.Value(`{"type":"object"}`), Program: program}},
	}
	specs := []agent.NodeToolSpec{{Name: "prog__lookup"}}
	_, err := nodeTools(node, t.TempDir(), nil, specs, nil, nil, false, nil)
	require.ErrorContains(t, err, "can't start")

	sb := &turnSandbox{}
	programs := newTurnPrograms(t.Context(), sb, 2, func(context.Context, string) (*agent.MCPEnvResponse, error) {
		return nil, &APIError{Status: http.StatusForbidden, Code: "refused", Message: "alex no longer allows mcp/prog.yaml"}
	})
	tools, err := nodeTools(node, t.TempDir(), nil, specs, nil, programs, false, nil)
	require.NoError(t, err)
	_, err = tools[len(tools)-2].Call(t.Context(), json.Value(`{}`))
	require.EqualError(t, err, "alex no longer allows mcp/prog.yaml")
	assert.Empty(t, sb.starts)
}

// TestProgramNodeToolsEndDuringCall: the turn ending while a call runs stops its program, and the call ends with an
// error, on the run it started on.
func TestProgramNodeToolsEndDuringCall(t *testing.T) {
	defer test.MockVariableValue(&nodeToolRetryFor, time.Millisecond)()
	program := &agent.NodeMCPProgram{Command: "prog-mcp", Digest: "d"}
	node := &agent.NodeTurn{
		Tools: []string{"prog.slow"}, Outputs: []agent.NodeOutput{{Name: "done", Type: agent.OutputBoolean}}, MaxTurns: 1,
		MCPTools: []agent.NodeMCPTool{{Name: "prog.slow", InputSchema: json.Value(`{"type":"object"}`), Program: program}},
	}
	sb := &turnSandbox{slow: make(chan struct{}), inSlow: make(chan struct{}, 1)}
	programs := newTurnPrograms(t.Context(), sb, 2, func(context.Context, string) (*agent.MCPEnvResponse, error) {
		return &agent.MCPEnvResponse{}, nil
	})
	finishes := make(chan agent.NodeToolCall, 1)
	call := func(_ context.Context, _ string, c agent.NodeToolCall) (*agent.NodeToolAnswer, error) {
		if c.Step == agent.NodeToolStart {
			return &agent.NodeToolAnswer{Go: true}, nil
		}
		finishes <- c
		return &agent.NodeToolAnswer{Refused: c.Error}, nil
	}
	tools, err := nodeTools(node, t.TempDir(), nil, []agent.NodeToolSpec{{Name: "prog__slow"}}, call, programs, false, nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := tools[len(tools)-2].Call(t.Context(), json.Value(`{}`))
		done <- err
	}()
	<-sb.inSlow
	programs.close()
	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second): // well inside the call's 2 minutes
		require.Fail(t, "the call didn't end with its program")
	}
	assert.NotEmpty(t, (<-finishes).Error, "the server hears the call failed")
}
