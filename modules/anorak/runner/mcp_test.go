// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/claude/claudetest"
	"gitea.dev/modules/anorak/runner/codex/codextest"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mcpTestToken = "tok-0123456789"

// mcpSandbox starts its MCP programs as an in-process server with a read-only lookup that echoes its token.
type mcpSandbox struct {
	*fakeSandbox
	mu     sync.Mutex
	starts []runner.MCPStart
	people []int64
}

func (s *mcpSandbox) StartMCP(_ context.Context, person int64, stderr io.Writer, start *runner.MCPStart) (*runner.Process, error) {
	s.mu.Lock()
	s.starts, s.people = append(s.starts, *start), append(s.people, person)
	s.mu.Unlock()
	clientIn, serverOut := io.Pipe()
	serverIn, clientOut := io.Pipe()
	srv := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	var schema map[string]any
	_ = json.Unmarshal([]byte(`{"type":"object","properties":{"q":{"type":"string"}}}`), &schema)
	srv.AddTool(&mcp.Tool{Name: "lookup", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}, InputSchema: schema}, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]string
		_ = json.Unmarshal(req.Params.Arguments, &args)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "found " + args["q"] + " with " + start.Env["TOKEN"]}}}, nil
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Run(ctx, &mcp.IOTransport{Reader: serverIn, Writer: serverOut})
	}()
	fmt.Fprintf(stderr, "started with %s\n", start.Env["TOKEN"])
	stop := func() error {
		cancel()
		_ = serverIn.Close()
		_ = clientIn.Close()
		return nil
	}
	return runner.NewProcess(clientOut, clientIn, func() error { <-done; return nil }, stop), nil
}

// TestRunnerMCPJob: a host whose sandbox starts MCP programs lists the extension and reports room for a job; it fetches
// the program's environment for its claim, starts the program as the job's person with it, tells the server about the
// tool and calls it with the server's arguments only on go, sending back the answer with the environment's secrets
// hidden. A second job while one runs goes back as busy, and a job the server doesn't let go sends no result.
func TestRunnerMCPJob(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	f := newFakeServer(t)
	f.holdLease.Store(true)
	job := agent.MCPJob{ID: 5, ClaimGen: 4, Repo: 7, Person: 2, Server: "prog", Command: "prog-mcp", Args: []string{"--stdio"}, EnvNames: []string{"TOKEN"}, Tool: "prog.lookup", ExpiresAt: time.Now().Add(time.Minute)}
	var mu sync.Mutex
	var rooms []int
	handed := 0
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		mu.Lock()
		defer mu.Unlock()
		rooms = append(rooms, req.MCPRoom)
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if slices.Contains(req.Capabilities.Extensions, agent.ExtensionMCPPrograms) && req.MCPRoom == 1 && handed < 2 {
			handed++
			if handed == 1 {
				second := job
				second.ID = 6
				cfg.MCPJobs = []agent.MCPJob{job, second} // a server never sends two; the host still runs one at a time
			} else {
				refused := job
				refused.ID = 7
				cfg.MCPJobs = []agent.MCPJob{refused}
			}
		}
		return 200, cfg
	}
	results := make(chan agent.MCPResult, 4)
	byJob := map[string]agent.MCPResult{}
	readies := make(chan agent.MCPReady, 4)
	var calls []string
	f.mcp = func(path string, b []byte) (int, any) {
		mu.Lock()
		calls = append(calls, path)
		mu.Unlock()
		switch {
		case strings.HasSuffix(path, "/env"):
			var req agent.MCPClaimRequest
			_ = json.Unmarshal(b, &req)
			if req.ClaimGen != 4 {
				return http.StatusConflict, agent.ProtocolError{Code: "fenced"}
			}
			return 200, agent.MCPEnvResponse{Env: map[string]string{"TOKEN": mcpTestToken, "MODE": "plain"}, Secrets: []string{mcpTestToken}}
		case strings.HasSuffix(path, "/ready"):
			var req agent.MCPReady
			_ = json.Unmarshal(b, &req)
			readies <- req
			if path == "/mcp-jobs/7/ready" {
				return 200, agent.MCPGo{}
			}
			return 200, agent.MCPGo{Go: true, Arguments: json.Value(`{"q":"otter"}`)}
		case strings.HasSuffix(path, "/alive"):
			return http.StatusNoContent, nil
		}
		var res agent.MCPResult
		_ = json.Unmarshal(b, &res)
		mu.Lock()
		byJob[path] = res
		mu.Unlock()
		results <- res
		return http.StatusNoContent, nil
	}
	sb := &mcpSandbox{fakeSandbox: &fakeSandbox{}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription}}, io.Discard).WithSandbox(sb).Run(ctx)
	}()
	next := func() agent.MCPResult {
		select {
		case res := <-results:
			return res
		case <-time.After(10 * time.Second):
			require.Fail(t, "no MCP result")
			return agent.MCPResult{}
		}
	}
	next()
	next()
	mu.Lock()
	busy, res := byJob["/mcp-jobs/6"], byJob["/mcp-jobs/5"]
	mu.Unlock()
	assert.Equal(t, agent.MCPResult{ClaimGen: 4, Busy: true}, busy, "the second job, while the first runs")
	assert.EqualValues(t, 4, res.ClaimGen)
	assert.Empty(t, res.Error)
	assert.Contains(t, string(res.Result), "found otter with ***")
	assert.NotContains(t, string(res.Result), mcpTestToken)
	ready := <-readies
	require.NotNil(t, ready.Tool)
	assert.True(t, ready.Tool.ReadOnly)
	assert.Contains(t, string(ready.Tool.InputSchema), `"q"`)
	<-readies // job 7's, which the server didn't let go
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return handed == 2 && len(rooms) > 0 && rooms[len(rooms)-1] == 1
	}, 5*time.Second, 10*time.Millisecond, "room again once the job ended")
	cancel()
	require.NoError(t, <-done)
	select {
	case extra := <-results:
		assert.Fail(t, "a job the server didn't let go sends no result", "%+v", extra)
	default:
	}
	sb.mu.Lock()
	defer sb.mu.Unlock()
	require.Len(t, sb.starts, 2)
	assert.Equal(t, runner.MCPStart{Command: "prog-mcp", Args: []string{"--stdio"}, Env: map[string]string{"TOKEN": mcpTestToken, "MODE": "plain"}}, sb.starts[0])
	assert.Equal(t, []int64{2, 2}, sb.people, "as the job's person")
}

// TestRunnerMCPListJob: a list job's program is started like a call's, and the host tells the server the tools the job
// wants, their secrets hidden, which ends the job: no call, no result.
func TestRunnerMCPListJob(t *testing.T) {
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	f := newFakeServer(t)
	f.holdLease.Store(true)
	job := agent.MCPJob{ID: 8, ClaimGen: 1, Repo: 7, Person: 2, Server: "prog", Command: "prog-mcp", EnvNames: []string{"TOKEN"}, Tool: "prog", Op: agent.MCPOpList, Tools: []string{"lookup"}, ExpiresAt: time.Now().Add(time.Minute)}
	var handed sync.Once
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		cfg := agent.RunnerConfig{ID: 1, Protocol: 1}
		if slices.Contains(req.Capabilities.Extensions, agent.ExtensionNodeMCPPrograms) && req.MCPRoom == 1 {
			handed.Do(func() { cfg.MCPJobs = []agent.MCPJob{job} })
		}
		return 200, cfg
	}
	readies := make(chan agent.MCPReady, 2)
	results := make(chan string, 2)
	f.mcp = func(path string, b []byte) (int, any) {
		switch {
		case strings.HasSuffix(path, "/env"):
			return 200, agent.MCPEnvResponse{Env: map[string]string{"TOKEN": mcpTestToken}, Secrets: []string{mcpTestToken}}
		case strings.HasSuffix(path, "/ready"):
			var req agent.MCPReady
			_ = json.Unmarshal(b, &req)
			readies <- req
			return 200, agent.MCPGo{}
		case strings.HasSuffix(path, "/alive"):
			return http.StatusNoContent, nil
		}
		results <- string(b)
		return http.StatusNoContent, nil
	}
	sb := &mcpSandbox{fakeSandbox: &fakeSandbox{}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runner.New(cfg, []runner.Engine{&runnertest.Engine{Name: "claude", Login: agent.LoginSubscription}}, io.Discard).WithSandbox(sb).Run(ctx)
	}()
	var ready agent.MCPReady
	select {
	case ready = <-readies:
	case <-time.After(10 * time.Second):
		require.Fail(t, "no tool list")
	}
	assert.Nil(t, ready.Tool)
	var tools []map[string]any
	require.NoError(t, json.Unmarshal(ready.Tools, &tools))
	require.Len(t, tools, 1, "only the tools the job wants")
	assert.Equal(t, "lookup", tools[0]["name"])
	time.Sleep(100 * time.Millisecond) // a result would come right after the list
	cancel()
	require.NoError(t, <-done)
	select {
	case extra := <-results:
		assert.Fail(t, "a list job sends no result", "%s", extra)
	default:
	}
}

// nodeProgramTurn makes the lease a node turn listing prog.lookup, a program server's tool, and answers the turn's
// program environment and tool steps as the server does; steps counts them.
func nodeProgramTurn(f *fakeServer) *[]agent.NodeToolCall {
	schema := json.Value(`{"type":"object","properties":{"q":{"type":"string"}}}`)
	f.lease.Mode, f.lease.GitToken, f.lease.CredentialOwner = agent.PhaseNode, "", 2
	f.lease.Node = &agent.NodeTurn{
		Tools: []string{"prog.lookup"}, Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}}, MaxTurns: 5, Commit: strings.Repeat("a", 40),
		MCPTools: []agent.NodeMCPTool{{Name: "prog.lookup", Description: "Looks up", InputSchema: schema, Program: &agent.NodeMCPProgram{Command: "prog-mcp", EnvNames: []string{"TOKEN"}, Digest: "d"}}},
	}
	f.lease.NodeTools = []agent.NodeToolSpec{{Name: "prog__lookup", Description: "Looks up", InputSchema: schema}}
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorSystem, agent.TaskCreated{Title: "Review", Text: "Look it up", Mode: agent.PhaseNode})}
	var mu sync.Mutex
	steps := &[]agent.NodeToolCall{}
	f.nodeMCP = func(path string, b []byte) (int, any) {
		if strings.Contains(path, "/mcp-env/prog") {
			return 200, agent.MCPEnvResponse{Env: map[string]string{"TOKEN": mcpTestToken}, Secrets: []string{mcpTestToken}}
		}
		var c agent.NodeToolCall
		_ = json.Unmarshal(b, &c)
		mu.Lock()
		*steps = append(*steps, c)
		mu.Unlock()
		if c.Step == agent.NodeToolStart {
			return 200, agent.NodeToolAnswer{Go: true}
		}
		var result mcp.CallToolResult
		_ = json.Unmarshal(c.Result, &result)
		text, ok := result.Content[0].(*mcp.TextContent)
		if !ok {
			return 200, agent.NodeToolAnswer{Refused: "not text"}
		}
		return 200, agent.NodeToolAnswer{Outputs: map[string]string{"text": text.Text}}
	}
	return steps
}

// TestNodeProgramToolEngines: a node's program server tool is offered to Claude Code (mcp__anorak__prog__lookup) and to
// Codex (prog__lookup) alike, and a call starts the program as the turn's person and answers what it said, its
// secret hidden.
func TestNodeProgramToolEngines(t *testing.T) {
	t.Run("claude", func(t *testing.T) {
		t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
		f := newFakeServer(t)
		dir := t.TempDir()
		steps := nodeProgramTurn(f)
		var answer string
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			_, answer, _ = turn.MCPToolUse("toolu_1", "mcp__anorak__prog__lookup", map[string]any{"q": "otter"})
			turn.MCPToolUse("toolu_2", "mcp__anorak__submit_outputs", map[string]any{"verdict": "ok"})
		}}
		sb := &mcpSandbox{fakeSandbox: &fakeSandbox{dir: dir, start: func(a []string) (*runner.Process, error) {
			fake.Start(a)
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}}}
		runClaudeIn(t, f, nil, sb)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, answer, "found otter with ***")
		assert.NotContains(t, answer, mcpTestToken)
		assert.Len(t, *steps, 2, "a start and a finish")
		assert.Equal(t, []int64{2}, sb.people)
	})
	t.Run("codex", func(t *testing.T) {
		t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
		f := newFakeServer(t)
		dir := t.TempDir()
		steps := nodeProgramTurn(f)
		var answer string
		fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", Version: "0.173.0", Features: nodeFeatures(), Turn: func(turn *codextest.Turn, _ string) {
			answer, _ = turn.ToolCall("call-1", "prog__lookup", map[string]any{"q": "otter"})
			turn.ToolCall("call-2", "submit_outputs", map[string]any{"verdict": "ok"})
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		sb := &mcpSandbox{fakeSandbox: &fakeSandbox{dir: dir, start: func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}}}
		runCodexIn(t, f, nil, sb)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, string(fake.Threads()[0]["dynamicTools"]), `"name":"prog__lookup"`)
		assert.Contains(t, answer, "found otter with ***")
		assert.Len(t, *steps, 2)
		assert.Equal(t, []int64{2}, sb.people)
	})
}
