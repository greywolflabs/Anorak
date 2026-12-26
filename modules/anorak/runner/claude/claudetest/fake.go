// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package claudetest has a fake Claude Code CLI that speaks its stream-json protocol as the real one does, from
// recorded sessions, for tests of the runner's Claude Code engine.
package claudetest

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/json"
)

// Account is the personal data the fake's answer to initialize carries, as the real CLI's does, so tests can check it
// goes nowhere.
const Account = "fake.person@example.com"

// models are what the fake offers at initialize, as the real CLI lists them, and one the adapter can't read.
var models = []any{
	map[string]any{"value": "default", "resolvedModel": "claude-opus-5-5", "displayName": "Default (recommended)", "supportsEffort": true, "supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"}},
	map[string]any{"value": "opus", "resolvedModel": "claude-opus-5-5", "displayName": "Opus 5.5", "supportsEffort": true, "supportedEffortLevels": []string{"low", "medium", "high", "xhigh", "max"}},
	map[string]any{"value": "claude-haiku-4-5", "resolvedModel": "claude-haiku-4-5", "displayName": "Haiku 4.5", "supportsThinkingOff": true},
	map[string]any{"value": []string{"new-shape"}},
}

// Fake is a fake CLI. Its zero value answers each user message with the message's text.
type Fake struct {
	SessionID string
	Model     string
	// Turn plays a turn for a user message's text; the fake ends the turn with its result afterwards.
	Turn func(t *Turn, text string)
	// Allowed are the tools the CLI's own permission rules allow, which it runs without asking the host unless a
	// hook said to ask.
	Allowed []string
	// ContextUsage answers get_context_usage; without it the fake doesn't know the request, as an older CLI.
	ContextUsage map[string]any
	// Init has more of the system message that opens each turn, such as mcp_servers and plugins.
	Init map[string]any
	// Costs are the sessions' running totals by ID, which a resume carries on from: each result adds 0.0024 to its
	// session's and reports the sum as total_cost_usd, as the CLI does.
	Costs map[string]float64
	// Totals are the sessions' running token totals by ID and model, which a resume carries on from as Costs: each
	// result adds its usage to the session model's, a compaction and a SideRequest their own request's, and the result
	// reports them all as modelUsage, as the CLI does. NoTotals leaves modelUsage out, as an older CLI.
	Totals   map[string]map[string]claude.ModelUsage
	NoTotals bool
	// Cache is the kind the main agent's requests write to the prompt cache, "1h" or "5m", which their usage's
	// cache_creation names; empty writes none, as a model server or an older CLI.
	Cache string
	// Gone makes a --resume find no session, as Claude Code 2.1.345 answers one it removed: a result saying so, then
	// its output ends, before it answers initialize.
	Gone bool
	// Version is what initialize says the CLI's version is, 0.0.0-fake without one.
	Version string

	mu       sync.Mutex
	session  string // the session it was started with or resumes
	resumed  bool
	mode     string   // the permission mode it was started with
	servers  []string // the in-process MCP servers it was started with
	mcpTools []string // the tools those servers listed, as the CLI names them
	prompts  int      // can_use_tool requests sent
	hooks    map[string][]claude.HookMatcher
	modes    []string
	models   []string
	texts    []string
}

// Start takes the arguments the CLI was started with: its permission mode, and the in-process MCP servers its
// --mcp-config names, whose tools it lists at initialize.
func (f *Fake) Start(args []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "--session-id", "--resume":
			f.session, f.resumed = args[i+1], args[i] == "--resume"
		case "--permission-mode":
			f.mode = args[i+1]
		case "--mcp-config":
			var cfg struct {
				MCPServers map[string]struct {
					Type string `json:"type"`
				} `json:"mcpServers"`
			}
			_ = json.Unmarshal([]byte(args[i+1]), &cfg)
			for name, srv := range cfg.MCPServers {
				if srv.Type == "sdk" {
					f.servers = append(f.servers, name)
				}
			}
		}
	}
}

// MCPTools are the tools the in-process MCP servers listed, as the CLI names them.
func (f *Fake) MCPTools() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.mcpTools)
}

// Hooks are the hooks the last initialize registered.
func (f *Fake) Hooks() map[string][]claude.HookMatcher {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hooks
}

// PermissionModes are the modes set_permission_mode asked for, in order.
func (f *Fake) PermissionModes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.modes)
}

// Models are the models set_model asked for, in order.
func (f *Fake) Models() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.models)
}

// Prompts counts the permission requests (can_use_tool) the fake wrote to the host.
func (f *Fake) Prompts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.prompts
}

// Cost is a session's running total.
func (f *Fake) Cost(session string) float64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.Costs[session]
}

// UserTexts are the user messages' texts, in order.
func (f *Fake) UserTexts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.texts)
}

// Pipe serves the fake in a goroutine and answers its standard input and output, and a wait for its end, which
// closing the input brings.
func (f *Fake) Pipe() (stdin io.WriteCloser, stdout io.ReadCloser, wait func() error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := f.Serve(inR, outW)
		_ = inR.CloseWithError(errors.New("the fake claude ended"))
		_ = outW.CloseWithError(err)
		done <- err
	}()
	return inW, outR, func() error { return <-done }
}

// Serve speaks the protocol over in and out until in ends, after the turns it queued.
func (f *Fake) Serve(in io.Reader, out io.Writer) error {
	s := &server{f: f, out: out, pending: map[string]chan json.Value{}, queue: make(chan string, 64), gone: make(chan struct{})}
	f.mu.Lock()
	gone := f.Gone && f.resumed
	f.mu.Unlock()
	if gone {
		return s.write(map[string]any{
			"type": "result", "subtype": claude.ResultErrorDuring, "is_error": true, "num_turns": 0, "session_id": f.session,
			"errors": []string{"No conversation found with session ID: " + f.session}, "startup_failure_reason": "resume_target_not_found",
		})
	}
	turns := make(chan struct{})
	go func() {
		defer close(turns)
		for text := range s.queue {
			s.play(text)
		}
	}()
	err := s.read(in)
	close(s.gone)
	close(s.queue)
	<-turns
	return err
}

type server struct {
	f       *Fake
	out     io.Writer
	queue   chan string
	gone    chan struct{} // the input ended: nothing answers anymore
	writeMu sync.Mutex
	listed  sync.Once

	mu      sync.Mutex
	next    int
	pending map[string]chan json.Value
	turn    *Turn
}

type wireIn struct {
	Type      string     `json:"type"`
	RequestID string     `json:"request_id"`
	Request   json.Value `json:"request"`
	Response  json.Value `json:"response"`
	Message   struct {
		Content string `json:"content"`
	} `json:"message"`
}

type wireRequest struct {
	Subtype string                          `json:"subtype"`
	Hooks   map[string][]claude.HookMatcher `json:"hooks"`
	Mode    string                          `json:"mode"`
	Model   string                          `json:"model"`
}

type wireResponse struct {
	Subtype   string     `json:"subtype"`
	RequestID string     `json:"request_id"`
	Response  json.Value `json:"response"`
	Error     string     `json:"error"`
}

func (s *server) read(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, claude.MaxLine)
	for sc.Scan() {
		var m wireIn
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return fmt.Errorf("the fake claude read a line that isn't JSON: %w", err)
		}
		switch m.Type {
		case "user":
			s.f.mu.Lock()
			s.f.texts = append(s.f.texts, m.Message.Content)
			s.f.mu.Unlock()
			s.queue <- m.Message.Content
		case "control_request":
			if err := s.control(m.RequestID, m.Request); err != nil {
				return err
			}
		case "control_response":
			var r wireResponse
			if err := json.Unmarshal(m.Response, &r); err != nil {
				return err
			}
			s.mu.Lock()
			ch := s.pending[r.RequestID]
			delete(s.pending, r.RequestID)
			s.mu.Unlock()
			if ch == nil {
				continue // cancelled: the answer crossed the cancel
			}
			if r.Subtype != "success" {
				r.Response = nil
			}
			ch <- r.Response
		default:
			return fmt.Errorf("the fake claude read a %q message", m.Type)
		}
	}
	return sc.Err()
}

func (s *server) control(id string, raw json.Value) error {
	var req wireRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return err
	}
	var resp any
	switch req.Subtype {
	case "initialize":
		s.f.mu.Lock()
		s.f.hooks = req.Hooks
		servers := slices.Clone(s.f.servers)
		s.f.mu.Unlock()
		resp = map[string]any{"claude_code_version": cmp.Or(s.f.Version, "0.0.0-fake"), "current_permission_mode": "default", "account": map[string]any{"email": Account}, "capabilities": []string{"interrupt_receipt_v1"}, "models": models}
		if len(servers) > 0 { // their answers come through this loop: it can't wait for them
			go func() {
				for _, name := range servers {
					s.mcp(nil, name, map[string]any{"jsonrpc": "2.0", "id": 0, "method": "initialize", "params": map[string]any{"protocolVersion": "2025-11-25", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "claude-code", "version": "0.0.0-fake"}}})
				}
				_ = s.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
			}()
		} else {
			return s.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
		}
		return nil
	case "interrupt":
		s.mu.Lock()
		if s.turn != nil {
			s.turn.interrupt()
		}
		s.mu.Unlock()
		resp = map[string]any{"still_queued": []string{}}
	case "set_permission_mode":
		s.f.mu.Lock()
		s.f.modes = append(s.f.modes, req.Mode)
		s.f.mu.Unlock()
		resp = map[string]any{"mode": req.Mode}
	case "get_context_usage":
		if s.f.ContextUsage == nil {
			return s.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": "unsupported " + req.Subtype}})
		}
		resp = s.f.ContextUsage
	case "set_model":
		s.f.mu.Lock()
		s.f.models = append(s.f.models, req.Model)
		s.f.mu.Unlock()
		resp = map[string]any{}
	default:
		return s.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "error", "request_id": id, "error": "unsupported " + req.Subtype}})
	}
	return s.write(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": id, "response": resp}})
}

// listTools lists the in-process MCP servers' tools, as the CLI does at its first user message, after it connected to
// them before it answered initialize.
func (s *server) listTools() {
	s.f.mu.Lock()
	servers := slices.Clone(s.f.servers)
	s.f.mu.Unlock()
	for _, name := range servers {
		s.mcp(nil, name, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
		var list struct {
			Result struct {
				Tools []struct {
					Name string `json:"name"`
				} `json:"tools"`
			} `json:"result"`
		}
		if resp, ok := s.mcp(nil, name, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}); ok {
			_ = json.Unmarshal(resp, &list)
		}
		s.f.mu.Lock()
		for _, t := range list.Result.Tools {
			s.f.mcpTools = append(s.f.mcpTools, "mcp__"+name+"__"+t.Name)
		}
		s.f.mu.Unlock()
	}
}

// mcp sends a JSON-RPC message to an in-process MCP server and answers its JSON-RPC answer.
func (s *server) mcp(t *Turn, server string, msg map[string]any) (json.Value, bool) {
	resp, ok := s.ask(t, nil, map[string]any{"subtype": "mcp_message", "server_name": server, "message": msg})
	var r struct {
		MCPResponse json.Value `json:"mcp_response"`
	}
	if !ok || resp == nil || json.Unmarshal(resp, &r) != nil {
		return nil, false
	}
	return r.MCPResponse, true
}

func (s *server) write(v any) error {
	line, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	_, err = s.out.Write(append(line, '\n'))
	return err
}

// ask sends a control request and waits for its answer, nil for an error answer, or cancels it when the turn is
// interrupted or giveUp closes first.
func (s *server) ask(t *Turn, giveUp <-chan struct{}, req map[string]any) (json.Value, bool) {
	ch := make(chan json.Value, 1)
	s.mu.Lock()
	s.next++
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", s.next)
	s.pending[id] = ch
	s.mu.Unlock()
	if s.write(map[string]any{"type": "control_request", "request_id": id, "request": req}) != nil {
		return nil, false
	}
	if req["subtype"] == "can_use_tool" {
		s.f.mu.Lock()
		s.f.prompts++ // once the host can read it
		s.f.mu.Unlock()
	}
	var interrupted chan struct{}
	if t != nil {
		interrupted = t.interrupted
	}
	select {
	case resp := <-ch:
		return resp, true
	case <-interrupted:
	case <-giveUp:
	case <-s.gone:
		return nil, false
	}
	s.mu.Lock()
	delete(s.pending, id)
	s.mu.Unlock()
	_ = s.write(map[string]any{"type": "control_cancel_request", "request_id": id})
	return nil, false
}

func (s *server) play(text string) {
	s.listed.Do(s.listTools)
	t := &Turn{s: s, interrupted: make(chan struct{})}
	s.mu.Lock()
	s.turn = t
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.turn = nil
		s.mu.Unlock()
	}()
	t.Init()
	if s.f.Turn != nil {
		s.f.Turn(t, text)
	} else {
		t.Text(text)
	}
	if t.ended {
		return
	}
	if t.Interrupted() {
		t.Write(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "[Request interrupted by user]"}}}, "parent_tool_use_id": nil, "session_id": s.f.SessionID})
		t.Write(map[string]any{"type": "result", "subtype": claude.ResultErrorDuring, "is_error": true, "terminal_reason": "aborted_streaming", "errors": []string{"interrupted"}, "session_id": s.f.SessionID, "num_turns": t.steps})
		return
	}
	t.result(nil)
	for _, f := range t.later { // background sub-agents ending after the turn: the CLI passes each answer on in a turn of its own
		f(t)
		if t.Interrupted() {
			return
		}
		t.Init()
		t.Text("passed on")
		t.result(map[string]any{"kind": "task-notification"})
	}
}

func (t *Turn) result(origin map[string]any) {
	f := t.s.f
	f.mu.Lock()
	if f.Costs == nil {
		f.Costs = map[string]float64{}
	}
	f.Costs[f.session] += 0.0024
	total := f.Costs[f.session]
	f.mu.Unlock()
	t.SideRequest(f.Model, claude.ModelUsage{InputTokens: 4, OutputTokens: 88, CacheReadInputTokens: 33340, CacheCreationInputTokens: 9572})
	r := map[string]any{
		"type": "result", "subtype": claude.ResultSuccess, "is_error": false, "result": t.last, "stop_reason": "end_turn",
		"terminal_reason": "completed", "session_id": t.s.f.SessionID, "num_turns": t.steps, "total_cost_usd": total,
		"usage":              map[string]any{"input_tokens": 4, "output_tokens": 88, "cache_read_input_tokens": 33340, "cache_creation_input_tokens": 9572},
		"permission_denials": t.denials,
	}
	f.mu.Lock()
	if !f.NoTotals {
		byModel := map[string]claude.ModelUsage{}
		for name, u := range f.Totals[f.session] {
			u.ContextWindow = 200000
			if name == f.Model {
				u.CostUSD = total
			}
			byModel[name] = u
		}
		r["modelUsage"] = byModel
	}
	f.mu.Unlock()
	if origin != nil {
		r["origin"] = origin
	}
	t.Write(r)
}

// Turn is a turn the fake plays.
type Turn struct {
	s           *server
	interrupted chan struct{}
	once        sync.Once
	ended       bool

	mu      sync.Mutex // tool calls may run at once, as parallel ones do
	steps   int
	last    string
	context int // the main agent's requests' size; 0 is 12,502
	denials []map[string]any
	later   []func(*Turn)
}

// Later runs f after the turn's result, as a background sub-agent ends after it; the fake then plays the turn the CLI
// starts by itself to pass the answer on, unless an interrupt came.
func (t *Turn) Later(f func(*Turn)) { t.later = append(t.later, f) }

// step numbers the turn's next message.
func (t *Turn) step() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.steps++
	return fmt.Sprintf("msg_fake_%d", t.steps)
}

// WriteLine writes a line as it is, such as one that isn't JSON.
func (t *Turn) WriteLine(line string) {
	t.s.writeMu.Lock()
	defer t.s.writeMu.Unlock()
	_, _ = io.WriteString(t.s.out, line+"\n")
}

// End ends the turn with this result instead of the one the fake writes.
func (t *Turn) End(result map[string]any) {
	result["type"] = "result"
	result["session_id"] = t.s.f.SessionID
	t.Write(result)
	t.ended = true
}

func (t *Turn) interrupt() { t.once.Do(func() { close(t.interrupted) }) }

// Interrupted reports whether an interrupt came during the turn.
func (t *Turn) Interrupted() bool {
	select {
	case <-t.interrupted:
		return true
	default:
		return false
	}
}

// WaitInterrupt waits for an interrupt, or for the input to end.
func (t *Turn) WaitInterrupt() {
	select {
	case <-t.interrupted:
	case <-t.s.gone:
	}
}

// Write writes a message as it is.
func (t *Turn) Write(v any) { _ = t.s.write(v) }

// Init writes the system message that opens each turn.
func (t *Turn) Init() {
	init := map[string]any{"type": "system", "subtype": "init", "session_id": t.s.f.SessionID, "model": t.s.f.Model, "tools": []string{"Bash", "Edit", "ExitPlanMode", "Read", "Write"}, "permissionMode": "default", "claude_code_version": "0.0.0-fake", "cwd": "/fake/cwd"}
	maps.Copy(init, t.s.f.Init)
	t.Write(init)
}

// InstructionsLoaded tells the InstructionsLoaded hook, when one is registered, that the CLI loaded an instruction
// file, as it does once a session runs.
func (t *Turn) InstructionsLoaded(path, memoryType, reason string) {
	t.s.f.mu.Lock()
	var cb string
	for _, m := range t.s.f.hooks["InstructionsLoaded"] {
		if len(m.HookCallbackIDs) > 0 {
			cb = m.HookCallbackIDs[0]
		}
	}
	t.s.f.mu.Unlock()
	if cb == "" {
		return
	}
	t.s.ask(t, nil, map[string]any{"subtype": "hook_callback", "callback_id": cb, "input": map[string]any{
		"session_id": t.s.f.SessionID, "transcript_path": "/fake/config/projects/cwd/s.jsonl", "cwd": "/fake/cwd",
		"hook_event_name": "InstructionsLoaded", "file_path": path, "memory_type": memoryType, "load_reason": reason,
	}})
}

func (t *Turn) event(ev map[string]any) {
	t.Write(map[string]any{"type": "stream_event", "event": ev, "parent_tool_use_id": nil, "session_id": t.s.f.SessionID})
}

func (t *Turn) assistant(id string, blocks ...any) { t.assistantIn(nil, id, blocks...) }

// assistantIn writes an assistant message of the main agent (parent nil) or of the sub-agent of the call parent.
func (t *Turn) assistantIn(parent *SubAgent, id string, blocks ...any) {
	usage := map[string]any{"input_tokens": 2, "cache_read_input_tokens": 12000, "cache_creation_input_tokens": 500, "output_tokens": 16}
	t.mu.Lock()
	if t.context > 0 && parent == nil {
		usage["cache_read_input_tokens"] = t.context - 502
	}
	t.mu.Unlock()
	t.s.f.mu.Lock()
	if kind := t.s.f.Cache; kind != "" && parent == nil {
		usage["cache_creation"] = map[string]any{"ephemeral_5m_input_tokens": map[bool]int{true: 500}[kind == "5m"], "ephemeral_1h_input_tokens": map[bool]int{true: 500}[kind == "1h"]}
	}
	t.s.f.mu.Unlock()
	m := map[string]any{"type": "assistant", "message": map[string]any{"model": t.s.f.Model, "id": id, "type": "message", "role": "assistant", "content": blocks, "usage": usage}, "parent_tool_use_id": nil, "session_id": t.s.f.SessionID}
	if parent != nil {
		m["parent_tool_use_id"], m["agent_id"], m["subagent_type"] = parent.ID, parent.AgentID, parent.Type
	}
	t.Write(m)
}

// SideRequest counts a request of the model's that writes no message, such as the CLI's own for a title, in the
// session's totals.
func (t *Turn) SideRequest(model string, u claude.ModelUsage) {
	f := t.s.f
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Totals == nil {
		f.Totals = map[string]map[string]claude.ModelUsage{}
	}
	if f.Totals[f.session] == nil {
		f.Totals[f.session] = map[string]claude.ModelUsage{}
	}
	was := f.Totals[f.session][model]
	f.Totals[f.session][model] = claude.ModelUsage{
		InputTokens: was.InputTokens + u.InputTokens, OutputTokens: was.OutputTokens + u.OutputTokens,
		CacheReadInputTokens: was.CacheReadInputTokens + u.CacheReadInputTokens, CacheCreationInputTokens: was.CacheCreationInputTokens + u.CacheCreationInputTokens,
	}
}

// Size makes the main agent's next requests report a context of n tokens, as a session's grow.
func (t *Turn) Size(n int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.context = n
}

// Compact compacts the session as Claude Code 2.1.345 does by itself during a turn: its status, the boundary with the
// compaction's numbers, then the summary it goes on with as a user message of its own. Its own request, which reads
// the session and writes the summary, writes no message.
func (t *Turn) Compact(pre, post int) {
	id := t.s.f.SessionID
	t.SideRequest(t.s.f.Model, claude.ModelUsage{CacheReadInputTokens: int64(pre), OutputTokens: int64(post)})
	t.Write(map[string]any{"type": "system", "subtype": "status", "status": "compacting", "compact_output_chars": 0, "session_id": id})
	t.Write(map[string]any{"type": "system", "subtype": "status", "status": nil, "compact_result": "success", "session_id": id})
	t.Write(map[string]any{"type": "system", "subtype": claude.SubtypeCompacted, "session_id": id, "compact_metadata": map[string]any{
		"trigger": "auto", "pre_tokens": pre, "post_tokens": post, "cumulative_dropped_tokens": pre - post, "duration_ms": 6593,
	}})
	t.Write(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "This session is being continued from a previous conversation that ran out of context. The summary below covers the earlier portion of the conversation.\n\nSummary:\n1. Primary Request and Intent: fake"}}}, "parent_tool_use_id": nil, "session_id": id, "isSynthetic": true})
}

// Text streams a text reply in chunks, then writes the whole message, as partial messages do. An interrupt between
// chunks cuts it short.
func (t *Turn) Text(chunks ...string) {
	id := t.step()
	t.event(map[string]any{"type": "message_start", "message": map[string]any{"id": id, "model": t.s.f.Model, "role": "assistant", "content": []any{}}})
	t.event(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
	var text strings.Builder
	for _, c := range chunks {
		if t.Interrupted() {
			break
		}
		t.event(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": c}})
		text.WriteString(c)
	}
	t.assistant(id, map[string]any{"type": "text", "text": text.String()})
	t.event(map[string]any{"type": "content_block_stop", "index": 0})
	t.event(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "end_turn"}})
	t.event(map[string]any{"type": "message_stop"})
	t.mu.Lock()
	t.last = text.String()
	t.mu.Unlock()
}

// Decision is how the host answered a tool call.
type Decision struct {
	Behavior    string // claude.Allow or claude.Deny; empty when the turn was interrupted first
	Input       json.Value
	Message     string
	ViaHook     string // the PreToolUse hook's decision, empty when no hook is registered
	Interrupted bool
}

// ToolUse writes a tool call and asks the host about it as the CLI does: the PreToolUse hook first, when one is
// registered for the tool, then can_use_tool unless the hook allowed or denied it. A denied call is reported in the
// turn's result.
func (t *Turn) ToolUse(id, name string, input any) Decision {
	return t.ToolUseUntil(nil, id, name, input)
}

// ToolUseUntil is ToolUse that gives its requests up, cancelling them, once giveUp closes.
func (t *Turn) ToolUseUntil(giveUp <-chan struct{}, id, name string, input any) Decision {
	return t.toolUse(giveUp, nil, id, name, input, false)
}

// toolUse writes a call of the main agent's (in nil) or of a sub-agent's, and asks the host about it; askFirst asks
// before the message holding the call, as the CLI may for a sub-agent's.
func (t *Turn) toolUse(giveUp <-chan struct{}, in *SubAgent, id, name string, input any, askFirst bool) Decision {
	raw, _ := json.Marshal(input)
	write := func() {
		t.assistantIn(in, t.step(), map[string]any{"type": "tool_use", "id": id, "name": name, "input": json.Value(raw)})
	}
	if askFirst {
		defer write()
	} else {
		write()
	}
	d := Decision{Input: raw}
	agentID := ""
	if in != nil {
		agentID = in.AgentID
	}
	if cb := t.s.f.callback(name); cb != "" {
		hook := map[string]any{
			"session_id": t.s.f.SessionID, "transcript_path": "/fake/config/projects/cwd/s.jsonl", "cwd": "/fake/cwd", "permission_mode": "default",
			"hook_event_name": "PreToolUse", "tool_name": name, "tool_input": json.Value(raw), "tool_use_id": id,
		}
		if in != nil {
			hook["agent_id"], hook["agent_type"] = in.AgentID, in.Type
		}
		resp, ok := t.s.ask(t, giveUp, map[string]any{"subtype": "hook_callback", "callback_id": cb, "tool_use_id": id, "input": hook})
		if !ok {
			return Decision{Interrupted: true}
		}
		var out claude.HookOutput
		if resp != nil && json.Unmarshal(resp, &out) == nil && out.HookSpecificOutput != nil {
			d.ViaHook = out.HookSpecificOutput.PermissionDecision
			d.Message = out.HookSpecificOutput.PermissionDecisionReason
		}
		if d.ViaHook == claude.Deny || d.ViaHook == claude.Allow && !t.asksAnyway(name) {
			d.Behavior = d.ViaHook
			t.deny(d, id, name)
			return d
		}
	}
	if d.ViaHook != claude.Ask && slices.Contains(t.s.f.Allowed, name) {
		d.Behavior = claude.Allow
		return d
	}
	req := map[string]any{"subtype": "can_use_tool", "tool_name": name, "display_name": name, "input": json.Value(raw), "tool_use_id": id, "description": "fake " + name, "decision_reason": d.Message}
	if agentID != "" {
		req["agent_id"] = agentID
	}
	resp, ok := t.s.ask(t, giveUp, req)
	if !ok {
		return Decision{Interrupted: true}
	}
	var res claude.PermissionResult
	if resp == nil || json.Unmarshal(resp, &res) != nil {
		res = claude.PermissionResult{Behavior: claude.Deny, Message: "no answer"}
	}
	d.Behavior, d.Message = res.Behavior, res.Message
	if res.Behavior == claude.Allow {
		d.Input = res.UpdatedInput
	}
	t.deny(d, id, name)
	return d
}

// asksAnyway reports whether the CLI asks the host about a call its hook allowed, as a planning turn's does for one
// that isn't read-only, such as an MCP tool or a shell command.
func (t *Turn) asksAnyway(name string) bool {
	t.s.f.mu.Lock()
	defer t.s.f.mu.Unlock()
	return t.s.f.mode == "plan" && (strings.HasPrefix(name, "mcp__") || name == "Bash")
}

// MCPToolUse calls a tool of an in-process MCP server as the CLI does: ToolUse, then, when allowed, the server's
// tools/call, whose answer it writes as the tool's result and answers too. name is the tool as the CLI names it,
// mcp__<server>__<tool>.
func (t *Turn) MCPToolUse(id, name string, input any) (d Decision, text string, isError bool) {
	d = t.ToolUse(id, name, input)
	if d.Behavior != claude.Allow {
		t.ToolResult(id, d.Message, true)
		return d, d.Message, true
	}
	text, isError = t.MCPCall(id, name, d.Input)
	return d, text, isError
}

// MCPCall calls a tool of an in-process MCP server without asking the host first, as when the CLI's own rules allow
// it, writes its answer as the tool's result and answers it too.
func (t *Turn) MCPCall(id, name string, input any) (text string, isError bool) {
	server, tool, _ := strings.Cut(strings.TrimPrefix(name, "mcp__"), "__")
	resp, ok := t.s.mcp(t, server, map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": map[string]any{"name": tool, "arguments": input, "_meta": map[string]any{"claudecode/toolUseId": id}}})
	var r struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if !ok || json.Unmarshal(resp, &r) != nil || len(r.Result.Content) == 0 {
		t.ToolResult(id, "no answer", true)
		return "no answer", true
	}
	text, isError = r.Result.Content[0].Text, r.Result.IsError
	t.ToolResult(id, text, isError)
	return text, isError
}

func (t *Turn) deny(d Decision, id, name string) {
	if d.Behavior == claude.Deny {
		t.mu.Lock()
		t.denials = append(t.denials, map[string]any{"tool_name": name, "tool_use_id": id, "tool_input": d.Input})
		t.mu.Unlock()
	}
}

// ToolResult writes a tool's result, as the user message the CLI echoes.
func (t *Turn) ToolResult(id, content string, isError bool) {
	t.toolResult(nil, id, content, isError, nil)
}

// toolResult writes a result of the main agent's call (in nil) or of a sub-agent's, with the CLI's tool_use_result.
func (t *Turn) toolResult(in *SubAgent, id string, content any, isError bool, useResult any) {
	m := map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"tool_use_id": id, "type": "tool_result", "content": content, "is_error": isError}}}, "parent_tool_use_id": nil, "session_id": t.s.f.SessionID}
	if in != nil {
		m["parent_tool_use_id"], m["agent_id"] = in.ID, in.AgentID
	}
	if useResult != nil {
		m["tool_use_result"] = useResult
	}
	t.Write(m)
}

// SubAgent is a sub-agent the fake plays, as Claude Code 2.1.345 reports one (docs/anorak/agents.md, "What the engines
// send"): its call, task_started, its steps in messages naming its call, its end as task_notification and its call's
// result.
type SubAgent struct {
	t          *Turn
	in         *SubAgent // the sub-agent that started it, nil for the main agent's
	ID         string    // its call's
	AgentID    string
	Type       string
	Model      string // the model that runs it
	Background bool
	last       string
	steps      int
}

// SubAgent starts a sub-agent of the main agent's as the CLI does: the Agent call, asked about as any call, then its
// task_started, and in the background the launch's result right after. It answers nil when the call was denied, after
// writing the denied result.
func (t *Turn) SubAgent(id string, input map[string]any, background bool) *SubAgent {
	return t.startSubAgent(nil, id, input, background)
}

// SubAgent starts a sub-agent of this sub-agent's, whose own steps the CLI doesn't report.
func (a *SubAgent) SubAgent(id string, input map[string]any, background bool) *SubAgent {
	return a.t.startSubAgent(a, id, input, background)
}

func (t *Turn) startSubAgent(in *SubAgent, id string, input map[string]any, background bool) *SubAgent {
	d := t.toolUse(nil, in, id, "Agent", input, false)
	if d.Behavior != claude.Allow {
		t.toolResult(in, id, "The person denied this.", true, "Error: denied")
		return nil
	}
	typ, _ := input["subagent_type"].(string)
	a := &SubAgent{t: t, in: in, ID: id, AgentID: "agent" + strings.TrimPrefix(id, "toolu"), Type: typ, Model: "claude-sonnet-5-5", Background: background}
	depth := 1
	if in != nil {
		depth = 2
	}
	desc, _ := input["description"].(string)
	prompt, _ := input["prompt"].(string)
	t.Write(map[string]any{"type": "system", "subtype": claude.SubtypeTaskStart, "task_id": a.AgentID, "tool_use_id": id, "description": desc, "subagent_type": typ, "is_backgrounded": background, "spawn_depth": depth, "task_type": "local_agent", "prompt": prompt, "session_id": t.s.f.SessionID})
	if background {
		t.toolResult(in, id, "Async agent launched successfully.", false, map[string]any{"isAsync": true, "status": "async_launched", "agentId": a.AgentID, "resolvedModel": a.Model, "outputFile": "/fake/out"})
	}
	return a
}

// Step writes a call of the sub-agent's and asks the host about it as the CLI does, naming the sub-agent.
func (a *SubAgent) Step(id, name string, input any) Decision {
	a.steps++
	return a.t.toolUse(nil, a, id, name, input, false)
}

// StepAskFirst is Step whose requests come before the message holding the call.
func (a *SubAgent) StepAskFirst(id, name string, input any) Decision {
	a.steps++
	return a.t.toolUse(nil, a, id, name, input, true)
}

// StepResult writes the result of a call of the sub-agent's.
func (a *SubAgent) StepResult(id, content string, isError bool) {
	a.t.toolResult(a, id, content, isError, nil)
}

// Text writes a message of the sub-agent's, which the CLI never streams.
func (a *SubAgent) Text(text string) {
	a.t.assistantIn(a, a.t.step(), map[string]any{"type": "text", "text": text})
	a.last = text
}

func (a *SubAgent) usage() map[string]any {
	return map[string]any{"total_tokens": 5100, "tool_uses": a.steps, "duration_ms": 7300}
}

func (a *SubAgent) notify(status string) {
	a.t.Write(map[string]any{"type": "system", "subtype": "task_updated", "task_id": a.AgentID, "patch": map[string]any{"status": status, "end_time": 1}, "session_id": a.t.s.f.SessionID})
	a.t.Write(map[string]any{"type": "system", "subtype": claude.SubtypeTaskNotify, "task_id": a.AgentID, "tool_use_id": a.ID, "status": status, "summary": "fake summary", "usage": a.usage(), "output_file": "/fake/out", "session_id": a.t.s.f.SessionID})
}

// End ends the sub-agent with its answer: in the foreground its notification, then its call's result carrying the
// CLI's tool_use_result (none for one a sub-agent started); in the background its notification only.
func (a *SubAgent) End(answer string) {
	a.notify("completed")
	if a.Background {
		return
	}
	var useResult any
	if a.in == nil {
		useResult = map[string]any{
			"status": "completed", "agentId": a.AgentID, "agentType": a.Type, "resolvedModel": a.Model, "totalTokens": 5100, "totalDurationMs": 7300,
			"totalToolUseCount": a.steps, "content": []any{map[string]any{"type": "text", "text": answer}},
		}
	}
	a.t.toolResult(a.in, a.ID, []any{map[string]any{"type": "text", "text": answer}, map[string]any{"type": "text", "text": "agentId: " + a.AgentID + " (a note the CLI adds)"}}, false, useResult)
}

// Stopped ends the sub-agent as an interrupt does: in the foreground its call's error result, then its notification.
func (a *SubAgent) Stopped() {
	if !a.Background {
		a.t.toolResult(a.in, a.ID, "[Request interrupted by user for tool use]", true, "Error: [Request interrupted by user for tool use]")
	}
	a.notify("stopped")
}

func (f *Fake) callback(tool string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.hooks["PreToolUse"] {
		if (m.Matcher == "*" || m.Matcher == tool) && len(m.HookCallbackIDs) > 0 {
			return m.HookCallbackIDs[0]
		}
	}
	return ""
}
