// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A node turn's program MCP servers (docs/anorak/agents.md "Program tools in node turns"): the host starts one as the
// turn's person the first time the agent calls one of its tools, keeps it for the turn, and asks the server before and
// after each call.

// turnPrograms are a node turn's running program servers, stopped when the turn ends.
type turnPrograms struct {
	ctx    context.Context // the turn's: a program outlives the call that starts it
	sb     MCPSandbox
	person int64
	env    func(ctx context.Context, server string) (*agent.MCPEnvResponse, error)

	mu     sync.Mutex
	closed bool
	slots  map[string]*programSlot
}

// programSlot is a server's place in the turn: its current run, one start at a time.
type programSlot struct {
	mu  sync.Mutex
	run *programRun
}

// programRun is one start of a program server, fixed once started, so a call holds the run it started on whatever
// happens to the slot meanwhile: its tools as it listed them, and what hides its secrets.
type programRun struct {
	p       *Process
	cs      *mcp.ClientSession
	tools   map[string]*mcp.Tool
	mask    func(string) string
	stderr  *tailBuffer
	exited  chan struct{}
	stopped chan struct{} // closed by stop, which ends the calls still on it
	once    sync.Once
}

func newTurnPrograms(ctx context.Context, sb MCPSandbox, person int64, env func(context.Context, string) (*agent.MCPEnvResponse, error)) *turnPrograms {
	return &turnPrograms{ctx: ctx, sb: sb, person: person, env: env, slots: map[string]*programSlot{}}
}

// close stops every program the turn started; a call still on one gets its error.
func (t *turnPrograms) close() {
	t.mu.Lock()
	t.closed = true
	slots := t.slots
	t.slots = map[string]*programSlot{}
	t.mu.Unlock()
	for _, slot := range slots {
		slot.mu.Lock()
		if slot.run != nil {
			slot.run.stop()
		}
		slot.mu.Unlock()
	}
}

func (r *programRun) running() bool {
	select {
	case <-r.exited:
		return false
	default:
		return true
	}
}

func (r *programRun) stop() {
	r.once.Do(func() {
		close(r.stopped)
		if r.cs != nil {
			_ = r.cs.Close()
		}
		_ = r.p.Stop()
		select {
		case <-r.exited:
		case <-time.After(mcpStopWaiting):
		}
	})
}

// run is the server's running program, started now when it isn't: its environment fetched from the server, which
// checks the turn's person may start it, then its tools listed once.
func (t *turnPrograms) run(ctx context.Context, server string, program *agent.NodeMCPProgram) (*programRun, error) {
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return nil, errors.New("the turn has ended")
	}
	slot := t.slots[server]
	if slot == nil {
		slot = &programSlot{}
		t.slots[server] = slot
	}
	t.mu.Unlock()
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.run != nil && slot.run.running() {
		return slot.run, nil
	}
	if slot.run != nil {
		slot.run.stop()
		slot.run = nil
	}
	r, err := t.start(ctx, server, program)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	closed := t.closed
	t.mu.Unlock()
	if closed { // the turn ended while it started
		r.stop()
		return nil, errors.New("the turn has ended")
	}
	slot.run = r
	return r, nil
}

func (t *turnPrograms) start(ctx context.Context, server string, program *agent.NodeMCPProgram) (*programRun, error) {
	env, err := t.env(ctx, server)
	if err != nil {
		return nil, nodeToolError(err, false)
	}
	r := &programRun{mask: maskValues(env.Secrets), stderr: &tailBuffer{n: agent.MCPStderrTail}, exited: make(chan struct{}), stopped: make(chan struct{})}
	failed := func(format string, args ...any) error {
		msg := r.mask(fmt.Sprintf(format, args...))
		if r.p != nil {
			r.stop()
		}
		if tail := strings.TrimSpace(r.mask(r.stderr.String())); tail != "" {
			msg += "\nIts error output ended with:\n" + tail
		}
		return errors.New(msg)
	}
	p, err := t.sb.StartMCP(t.ctx, t.person, r.stderr, &MCPStart{Command: program.Command, Args: program.Args, Env: env.Env, Turn: true})
	if err != nil {
		return nil, failed("%s couldn't start on the agent host: %v", server, err)
	}
	r.p = p
	go func() {
		_ = p.Wait()
		close(r.exited)
	}()
	sctx, scancel := context.WithTimeout(ctx, agent.MCPStartTimeout)
	defer scancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "anorak", Version: Version}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}})
	cs, err := client.Connect(sctx, &mcp.IOTransport{Reader: p.Stdout, Writer: p.Stdin, MaxLineLength: agent.MCPAnswerCap}, nil)
	if err != nil {
		return nil, failed("%s didn't start an MCP session: %s", server, mcpError(sctx, err))
	}
	r.cs = cs
	lctx, lcancel := context.WithTimeout(ctx, agent.MCPListTimeout)
	defer lcancel()
	tools, err := listTools(lctx, cs)
	if err != nil {
		return nil, failed("Anorak couldn't list the tools of %s: %s", server, mcpError(lctx, err))
	}
	r.tools = make(map[string]*mcp.Tool, len(tools))
	for _, tool := range tools {
		r.tools[tool.Name] = tool
	}
	return r, nil
}

// programNodeTool is a node's tool of a program server, as the node's snapshot describes it: the host starts the
// program and calls it, the server saying before each call whether it may, a write reserved under the call's key as
// for any node tool, and taking the answer after it.
func programNodeTool(spec agent.NodeToolSpec, tool agent.NodeMCPTool, programs *turnPrograms, call nodeToolCaller, open *openCalls) Tool {
	server, toolName, _ := strings.Cut(tool.Name, ".")
	return Tool{
		Name:        spec.Name,
		Description: spec.Description,
		InputSchema: spec.InputSchema,
		Call: func(ctx context.Context, input json.Value) (string, error) {
			var fields map[string]any
			if json.Unmarshal(input, &fields) != nil {
				return "", errors.New("give the fields as a JSON object")
			}
			s, err := programs.run(ctx, server, tool.Program)
			if err != nil {
				return "", err
			}
			live, ok := s.tools[toolName]
			if !ok {
				return "", fmt.Errorf("%s no longer lists the tool %s", server, toolName)
			}
			liveWrite := live.Annotations == nil || !live.Annotations.ReadOnlyHint
			write := tool.Write || liveWrite
			canonical, _ := json.MarshalDeterministic(fields) // sorted, so the same fields are the same call
			id := spec.Name + "\x00" + string(canonical)
			start := agent.NodeToolCall{Input: input, Step: agent.NodeToolStart, LiveWrite: liveWrite}
			if write {
				start.Key = open.take(id)
			}
			answer, err := retryNodeTool(ctx, func(ctx context.Context) (*agent.NodeToolAnswer, error) { return call(ctx, spec.Name, start) })
			if err != nil {
				if write { // a lost answer may have reserved it: the same call again finds that out
					open.unanswered(id, start.Key)
				}
				return "", nodeToolError(err, write)
			}
			if !answer.Go {
				return nodeToolText(answer, write)
			}
			finish := agent.NodeToolCall{Input: input, Step: agent.NodeToolFinish, LiveWrite: liveWrite}
			if answer.Write {
				finish.Key = start.Key
			}
			cctx, ccancel := context.WithTimeout(ctx, agent.MCPCallTimeout)
			go func() {
				select {
				case <-s.stopped:
				case <-s.exited:
				case <-cctx.Done():
				}
				ccancel()
			}()
			result, err := s.cs.CallTool(cctx, &mcp.CallToolParams{Name: toolName, Arguments: rawArgs(input)})
			ccancel()
			switch {
			case err != nil:
				finish.Error = s.mask(mcpError(cctx, err))
				if !s.running() {
					finish.Stderr = s.mask(s.stderr.String())
				}
			default:
				b, err := json.Marshal(result)
				masked := s.mask(string(b))
				if err != nil || len(masked) > agent.MCPAnswerCap || !json.Valid([]byte(masked)) {
					finish.Error = fmt.Sprintf("its answer is over %d MiB, or a secret in it couldn't be hidden", agent.MCPAnswerCap/1024/1024)
				} else {
					finish.Result = json.Value(masked)
				}
			}
			done, err := retryNodeTool(ctx, func(ctx context.Context) (*agent.NodeToolAnswer, error) { return call(ctx, spec.Name, finish) })
			if err != nil {
				if answer.Write {
					open.unanswered(id, start.Key)
				}
				return "", nodeToolError(err, answer.Write)
			}
			return nodeToolText(done, write)
		},
	}
}
