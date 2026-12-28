// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package codextest has a fake `codex app-server` that speaks its JSON-RPC protocol as the real one does, from recorded
// sessions, for tests of the runner's Codex engine.
package codextest

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/json"
)

// MCPServer is an MCP server the account's configuration names. A stubborn one ignores being turned off.
type MCPServer struct {
	Name     string
	Tools    []string
	Stubborn bool
	Plugin   string // the plugin's ID when a plugin brings it
	HTTP     bool
}

// Feature is one of the fake's features, which a thread's configuration turns on or off unless it is Stubborn.
type Feature struct {
	Name     string
	Stage    string
	Enabled  bool
	Stubborn bool
}

// Fake is a fake app-server. Its zero value answers each turn with the turn's text.
type Fake struct {
	ThreadID string
	Model    string
	// Turn plays a turn for its text; the fake completes the turn afterwards.
	Turn       func(t *Turn, text string)
	MCPServers []MCPServer
	// InstructionSources are the instruction files a thread loads, under /fake/cwd and /fake/.codex.
	InstructionSources []string
	// Skills answer skills/list; without them the fake doesn't know the method, as an older Codex.
	Skills []codex.Skill
	// RefuseTurn, when set, is the error turn/start answers instead of starting the turn.
	RefuseTurn *codex.RPCError
	// Version is what its user agent says, 0.0.0-fake without one.
	Version string
	// Cwd and Home are the thread's folder and the Codex home it reports, /fake/cwd and /fake/.codex without them.
	Cwd, Home string
	// Features answer experimentalFeature/list; without them the fake doesn't know the method, as an older Codex.
	Features []Feature
	// Sandbox, when set, is the sandbox type every thread reports, whatever it asked for, as a Codex ignoring the ask.
	Sandbox string
	// RefuseResume, when set, is the error thread/resume answers, as for a thread Codex no longer has.
	RefuseResume *codex.RPCError
	// RateLimits answer account/rateLimits/read; without them it answers as Codex does for a sign-in that isn't on a
	// plan. HoldRateLimits never answers it.
	RateLimits     map[string]any
	HoldRateLimits bool

	mu      sync.Mutex
	turnN   int            // the turns so far, whose IDs go on across the fake's processes as a thread's do
	latest  map[string]any // the thread's latest request's usage, which a resume reports again
	client  codex.ClientInfo
	threads []map[string]json.Value // thread/start and thread/resume params, with "method"
	turns   []codex.TurnStartParams
	steers  []string
	stopped []string
}

// Earlier makes the thread's latest request one of an earlier turn, as of a thread an earlier process ran.
func (f *Fake) Earlier(turnID string, input, cached, output int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	last := map[string]any{"inputTokens": input, "cachedInputTokens": cached, "cacheWriteInputTokens": 0, "outputTokens": output, "reasoningOutputTokens": 0, "totalTokens": input + output}
	f.latest = map[string]any{"threadId": f.ThreadID, "turnId": turnID, "tokenUsage": map[string]any{"last": last, "total": last, "modelContextWindow": 400000}}
}

func (f *Fake) nextTurn() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.turnN++
	return fmt.Sprintf("turn-%d", f.turnN)
}

// Interrupted are the threads whose turns the client interrupted, in order.
func (f *Fake) Interrupted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.stopped)
}

// Client is what initialize said of the client.
func (f *Fake) Client() codex.ClientInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.client
}

// Threads are the params of thread/start and thread/resume, in order, each with its method under "method".
func (f *Fake) Threads() []map[string]json.Value {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.threads)
}

// Turns are the params of turn/start, in order.
func (f *Fake) Turns() []codex.TurnStartParams {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.turns)
}

// Pipe serves the fake in a goroutine and answers its standard input and output, and a wait for its end, which
// closing the input brings.
func (f *Fake) Pipe() (stdin io.WriteCloser, stdout io.ReadCloser, wait func() error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := f.Serve(inR, outW)
		_ = inR.CloseWithError(errors.New("the fake codex ended"))
		_ = outW.CloseWithError(err)
		done <- err
	}()
	return inW, outR, func() error { return <-done }
}

// Serve speaks the protocol over in and out until in ends, after the turn it plays.
func (f *Fake) Serve(in io.Reader, out io.Writer) error {
	s := &server{f: f, out: out, pending: map[string]chan json.Value{}, gone: make(chan struct{}), disabled: map[string]bool{}, features: map[string]bool{}, subs: map[string]*Turn{}, reads: map[string]*Sub{}}
	err := s.read(in)
	close(s.gone)
	s.turns.Wait()
	return err
}

type server struct {
	f       *Fake
	out     io.Writer
	gone    chan struct{}
	writeMu sync.Mutex
	turns   sync.WaitGroup

	mu       sync.Mutex
	next     int
	pending  map[string]chan json.Value
	turn     *Turn
	again    map[string]any   // the usage a resumed thread reports again before its turn starts
	disabled map[string]bool  // MCP servers the thread's configuration turned off
	appsOff  bool             // the thread's configuration turned the connectors' feature off
	features map[string]bool  // as the thread's configuration set them
	subs     map[string]*Turn // each sub-agent's thread's latest turn
	reads    map[string]*Sub  // what thread/read answers
}

type wire struct {
	ID     json.Value `json:"id"`
	Method string     `json:"method"`
	Params json.Value `json:"params"`
	Result json.Value `json:"result"`
	Error  json.Value `json:"error"`
}

func (s *server) read(in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, codex.MaxLine)
	for sc.Scan() {
		var m wire
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return fmt.Errorf("the fake codex read a line that isn't JSON: %w", err)
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			if err := s.request(m.ID, m.Method, m.Params); err != nil {
				return err
			}
		case m.Method != "":
			// initialized
		default:
			s.mu.Lock()
			ch := s.pending[string(m.ID)]
			delete(s.pending, string(m.ID))
			s.mu.Unlock()
			if ch != nil {
				if len(m.Error) > 0 {
					m.Result = nil
				}
				ch <- m.Result
			}
		}
	}
	return sc.Err()
}

func (s *server) answer(id json.Value, result any) error {
	return s.write(map[string]any{"id": id, "result": result})
}

func (s *server) request(id json.Value, method string, raw json.Value) error {
	f := s.f
	switch method {
	case codex.MethodInitialize:
		var p codex.InitializeParams
		_ = json.Unmarshal(raw, &p)
		f.mu.Lock()
		f.client = p.ClientInfo
		f.mu.Unlock()
		return s.answer(id, map[string]any{"userAgent": p.ClientInfo.Name + "/" + cmp.Or(f.Version, "0.0.0-fake") + " (fake; x86_64)", "codexHome": cmp.Or(f.Home, "/fake/.codex"), "platformFamily": "unix", "platformOs": "linux"})
	case codex.MethodModelList: // two pages, the first with a hidden model
		var p codex.ModelListParams
		_ = json.Unmarshal(raw, &p)
		efforts := func(names ...string) (list []map[string]any) {
			for _, n := range names {
				list = append(list, map[string]any{"reasoningEffort": n, "description": n})
			}
			return list
		}
		if p.Cursor == "" {
			return s.answer(id, map[string]any{"data": []map[string]any{
				{"id": "gpt-fake-sol", "displayName": "GPT-Fake-Sol", "hidden": false, "isDefault": true, "supportedReasoningEfforts": efforts("low", "medium", "high", "xhigh", "max", "ultra"), "defaultReasoningEffort": "low"},
				{"id": "gpt-fake-hidden", "displayName": "Hidden", "hidden": true, "isDefault": false, "supportedReasoningEfforts": efforts("low")},
			}, "nextCursor": "1"})
		}
		return s.answer(id, map[string]any{"data": []map[string]any{
			{"id": "gpt-fake-luna", "displayName": "GPT-Fake-Luna", "hidden": false, "isDefault": false, "supportedReasoningEfforts": efforts("low", "medium"), "defaultReasoningEffort": "medium"},
		}, "nextCursor": nil})
	case codex.MethodMCPServerStats:
		var p codex.MCPStatusParams
		_ = json.Unmarshal(raw, &p)
		var data []map[string]any
		for _, srv := range f.MCPServers {
			s.mu.Lock()
			gone := p.ThreadID != "" && s.appsOff && srv.Name == "codex_apps"
			s.mu.Unlock()
			if gone {
				continue
			}
			entry := map[string]any{"name": srv.Name, "tools": map[string]any{}, "runtimeStatus": nil, "authStatus": "unsupported", "resources": []any{}, "resourceTemplates": []any{}, "httpOrigin": nil, "pluginId": nil}
			if srv.HTTP {
				entry["httpOrigin"] = "https://mcp.example.com"
			}
			if srv.Plugin != "" {
				entry["pluginId"] = srv.Plugin
			}
			if p.ThreadID != "" {
				s.mu.Lock()
				off := s.disabled[srv.Name] && !srv.Stubborn
				s.mu.Unlock()
				if off {
					entry["runtimeStatus"] = "disabled"
				} else {
					tools := map[string]any{}
					for _, t := range srv.Tools {
						tools[t] = map[string]any{"name": t, "inputSchema": map[string]any{"type": "object"}}
					}
					entry["tools"], entry["runtimeStatus"] = tools, "connected"
				}
			}
			data = append(data, entry)
		}
		return s.answer(id, map[string]any{"data": data, "nextCursor": nil})
	case codex.MethodThreadStart, codex.MethodThreadResume:
		var p map[string]json.Value
		_ = json.Unmarshal(raw, &p)
		var cfg struct {
			MCPServers map[string]struct {
				Enabled *bool `json:"enabled"`
			} `json:"mcp_servers"`
			Features map[string]bool `json:"features"`
		}
		_ = json.Unmarshal(p["config"], &cfg)
		s.mu.Lock()
		apps, set := cfg.Features["apps"]
		s.appsOff = set && !apps
		s.features = cfg.Features
		for name, srv := range cfg.MCPServers {
			s.disabled[name] = srv.Enabled != nil && !*srv.Enabled
		}
		s.mu.Unlock()
		p["method"] = json.Value(strconv.Quote(method))
		f.mu.Lock()
		f.threads = append(f.threads, p)
		f.mu.Unlock()
		if method == codex.MethodThreadResume && f.RefuseResume != nil {
			return s.write(map[string]any{"id": id, "error": f.RefuseResume})
		}
		if method == codex.MethodThreadResume {
			f.mu.Lock()
			s.mu.Lock()
			s.again = f.latest
			s.mu.Unlock()
			f.mu.Unlock()
		}
		var asked codex.ThreadParams
		_ = json.Unmarshal(raw, &asked)
		sandbox := cmp.Or(f.Sandbox, map[string]string{"read-only": "readOnly", "workspace-write": "workspaceWrite", "danger-full-access": "dangerFullAccess"}[asked.Sandbox], "workspaceWrite")
		return s.answer(id, map[string]any{"thread": map[string]any{"id": f.ThreadID, "preview": ""}, "model": f.Model, "modelProvider": "openai", "cwd": cmp.Or(f.Cwd, "/fake/cwd"), "instructionSources": append([]string{}, f.InstructionSources...), "approvalPolicy": cmp.Or(asked.ApprovalPolicy, "on-request"), "approvalsReviewer": cmp.Or(asked.ApprovalsReviewer, "user"), "sandbox": map[string]any{"type": sandbox, "networkAccess": false}})
	case codex.MethodFeatureList:
		if f.Features == nil {
			break
		}
		var p codex.FeatureListParams
		_ = json.Unmarshal(raw, &p)
		var data []map[string]any
		for _, ft := range f.Features {
			on := ft.Enabled
			s.mu.Lock()
			if v, ok := s.features[ft.Name]; ok && p.ThreadID != "" && !ft.Stubborn {
				on = v
			}
			s.mu.Unlock()
			data = append(data, map[string]any{"name": ft.Name, "stage": ft.Stage, "enabled": on, "defaultEnabled": ft.Enabled})
		}
		return s.answer(id, map[string]any{"data": data, "nextCursor": nil})
	case codex.MethodRateLimitsRead:
		switch {
		case f.HoldRateLimits:
			return nil
		case f.RateLimits == nil:
			return s.write(map[string]any{"id": id, "error": map[string]any{"code": -32600, "message": "chatgpt authentication required to read rate limits"}})
		}
		return s.answer(id, f.RateLimits)
	case codex.MethodSkillsList:
		if f.Skills == nil {
			break
		}
		return s.answer(id, map[string]any{"data": []map[string]any{{"cwd": "/fake/cwd", "skills": f.Skills, "errors": []any{}}}})
	case codex.MethodTurnStart:
		var p codex.TurnStartParams
		_ = json.Unmarshal(raw, &p)
		f.mu.Lock()
		f.turns = append(f.turns, p)
		f.mu.Unlock()
		if f.RefuseTurn != nil {
			return s.write(map[string]any{"id": id, "error": f.RefuseTurn})
		}
		t := &Turn{s: s, thread: f.ThreadID, id: f.nextTurn(), interrupted: make(chan struct{})}
		s.mu.Lock()
		s.turn = t
		s.mu.Unlock()
		if err := s.answer(id, map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "inProgress", "error": nil}}); err != nil {
			return err
		}
		text := ""
		if len(p.Input) > 0 {
			text = p.Input[0].Text
		}
		s.turns.Go(func() { t.play(text) })
		return nil
	case codex.MethodTurnInterrupt:
		var p codex.TurnInterruptParams
		_ = json.Unmarshal(raw, &p)
		f.mu.Lock()
		f.stopped = append(f.stopped, p.ThreadID)
		f.mu.Unlock()
		s.mu.Lock()
		turn := cmp.Or(s.subs[p.ThreadID], s.turn)
		over := turn == nil || turn.over
		if turn != nil {
			turn.interrupt()
		}
		s.mu.Unlock()
		if over {
			return s.write(map[string]any{"id": id, "error": map[string]any{"code": -32600, "message": "no active turn to interrupt"}})
		}
		return s.answer(id, map[string]any{})
	case codex.MethodThreadRead:
		var p codex.ThreadReadParams
		_ = json.Unmarshal(raw, &p)
		s.mu.Lock()
		sub := s.reads[p.ThreadID]
		s.mu.Unlock()
		if sub == nil {
			break
		}
		s.turns.Go(func() {
			if sub.ReadWait != nil {
				select {
				case <-sub.ReadWait:
				case <-s.gone:
				}
			}
			_ = s.answer(id, map[string]any{"thread": map[string]any{"id": sub.Thread, "agentNickname": sub.Nickname, "agentRole": sub.Role}, "readState": nil})
		})
		return nil
	case codex.MethodTurnSteer:
		var p codex.TurnSteerParams
		_ = json.Unmarshal(raw, &p)
		f.mu.Lock()
		for _, in := range p.Input {
			f.steers = append(f.steers, in.Text)
		}
		f.mu.Unlock()
		return s.answer(id, map[string]any{"turnId": p.ExpectedTurnID})
	}
	return s.write(map[string]any{"id": id, "error": map[string]any{"code": -32601, "message": "unsupported " + method}})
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

// ask sends a request and waits for its answer, nil for an error answer, or resolves it itself when the turn is
// interrupted or giveUp closes first.
func (s *server) ask(t *Turn, giveUp <-chan struct{}, method string, params map[string]any) (json.Value, bool) {
	ch := make(chan json.Value, 1)
	s.mu.Lock()
	id := s.next
	s.next++
	key := strconv.Itoa(id)
	s.pending[key] = ch
	s.mu.Unlock()
	if s.write(map[string]any{"id": id, "method": method, "params": params}) != nil {
		return nil, false
	}
	select {
	case resp := <-ch:
		_ = s.write(map[string]any{"method": codex.NotifyRequestResolved, "params": map[string]any{"threadId": t.thread, "requestId": id}})
		return resp, true
	case <-t.interrupted:
	case <-giveUp:
	case <-s.gone:
		return nil, false
	}
	s.mu.Lock()
	delete(s.pending, key)
	s.mu.Unlock()
	_ = s.write(map[string]any{"method": codex.NotifyRequestResolved, "params": map[string]any{"threadId": t.thread, "requestId": id}})
	return nil, false
}

// Turn is a turn the fake plays.
type Turn struct {
	s           *server
	thread      string
	sub         *Sub // a sub-agent's, nil on the session's thread
	id          string
	interrupted chan struct{}
	once        sync.Once
	ended       bool
	over        bool // under the server's mu
	later       func()
}

// Later runs f once the turn is over, as sub-agents it left running go on.
func (t *Turn) Later(f func()) { t.later = f }

// Sub is a sub-agent a turn starts. An Old one is announced as Codex through 0.152.1 does.
type Sub struct {
	ID       string // of the item that starts it
	Thread   string
	Old      bool
	Path     string // such as /root/count, from 0.153.0 on
	Prompt   string // which only an old one says
	Model    string
	Effort   string
	Nickname string
	Role     string
	ReadWait chan struct{} // thread/read answers once it closes
}

// Spawn starts a sub-agent and its first turn.
func (t *Turn) Spawn(sub Sub) *Turn {
	t.Announce(sub)
	return t.Begin(sub)
}

// Announce writes the item that says the turn started a sub-agent.
func (t *Turn) Announce(sub Sub) {
	t.s.mu.Lock()
	t.s.reads[sub.Thread] = &sub
	t.s.mu.Unlock()
	if !sub.Old {
		item := map[string]any{"type": "subAgentActivity", "id": sub.ID, "kind": "started", "agentThreadId": sub.Thread, "agentPath": sub.Path, "model": sub.Model, "reasoningEffort": sub.Effort}
		t.item(codex.NotifyItemStarted, item)
		t.item(codex.NotifyItemCompleted, item)
		return
	}
	item := map[string]any{"type": "collabAgentToolCall", "id": sub.ID, "tool": "spawnAgent", "status": "inProgress", "senderThreadId": t.thread, "receiverThreadIds": []any{}, "prompt": sub.Prompt, "model": sub.Model, "reasoningEffort": sub.Effort, "agentsStates": map[string]any{}}
	t.item(codex.NotifyItemStarted, item)
	item["status"] = "failed"
	if sub.Thread != "" {
		item["status"], item["receiverThreadIds"], item["agentsStates"] = "completed", []any{sub.Thread}, map[string]any{sub.Thread: map[string]any{"status": "pendingInit", "message": nil}}
	}
	t.item(codex.NotifyItemCompleted, item)
}

// Begin starts a turn of a sub-agent's thread, whether or not anything announced it.
func (t *Turn) Begin(sub Sub) *Turn {
	c := &Turn{s: t.s, thread: sub.Thread, sub: &sub, id: t.s.f.nextTurn(), interrupted: make(chan struct{})}
	t.s.mu.Lock()
	t.s.subs[sub.Thread] = c
	t.s.mu.Unlock()
	c.Notify(codex.NotifyTurnStarted, map[string]any{"turn": map[string]any{"id": c.id, "items": []any{}, "status": "inProgress"}})
	return c
}

// Finish ends a sub-agent's turn with a status, and an error's message when it has one.
func (t *Turn) Finish(status, message string) {
	turn := map[string]any{"id": t.id, "items": []any{}, "status": status, "error": nil, "durationMs": 1500}
	if message != "" {
		turn["error"] = map[string]any{"message": message, "codexErrorInfo": "other"}
	}
	t.s.mu.Lock()
	t.over = true
	t.s.mu.Unlock()
	t.Notify(codex.NotifyTurnCompleted, map[string]any{"turn": turn})
}

// Ended writes, on the thread of the turn that started it, that a sub-agent ended, as Codex from 0.153.0 on does.
func (t *Turn) Ended(sub *Turn) {
	t.item(codex.NotifyItemCompleted, map[string]any{"type": "subAgentActivity", "id": "subagent-completed-" + sub.id, "kind": "completed", "agentThreadId": sub.thread, "agentPath": sub.sub.Path, "model": nil, "reasoningEffort": nil})
}

// Waited writes a wait's item, which through 0.152.1 says a sub-agent's answer.
func (t *Turn) Waited(id string, sub *Turn, answer string) {
	t.item(codex.NotifyItemCompleted, map[string]any{"type": "collabAgentToolCall", "id": id, "tool": "wait", "status": "completed", "senderThreadId": t.thread, "receiverThreadIds": []any{sub.thread}, "prompt": nil, "model": nil, "reasoningEffort": nil, "agentsStates": map[string]any{sub.thread: map[string]any{"status": "completed", "message": answer}}})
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

func (t *Turn) play(text string) {
	t.Again()
	t.Notify(codex.NotifyTurnStarted, map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": "inProgress"}})
	if f := t.s.f.Turn; f != nil {
		f(t, text)
	} else {
		t.Message("msg_1", "final_answer", text)
	}
	if t.later != nil {
		defer t.later()
	}
	t.s.mu.Lock()
	t.over = true
	t.s.mu.Unlock()
	if t.ended {
		return
	}
	status := codex.TurnCompleted
	if t.Interrupted() {
		status = codex.TurnInterrupted
	}
	t.Notify(codex.NotifyTurnCompleted, map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": status, "error": nil}})
}

// End ends the turn as failed, with an error of the given kind, such as "unauthorized".
func (t *Turn) End(kind, message string) {
	t.Notify(codex.NotifyTurnCompleted, map[string]any{"turn": map[string]any{"id": t.id, "items": []any{}, "status": codex.TurnFailed, "error": map[string]any{"message": message, "codexErrorInfo": kind}}})
	t.ended = true
}

// Notify writes a notification about the turn's thread and the turn.
func (t *Turn) Notify(method string, params map[string]any) {
	params["threadId"] = t.thread
	params["turnId"] = t.id
	_ = t.s.write(map[string]any{"method": method, "params": params})
}

// NotifyAccount writes a notification about the account, which names no thread.
func (t *Turn) NotifyAccount(method string, params map[string]any) {
	_ = t.s.write(map[string]any{"method": method, "params": params})
}

// WriteLine writes a line as it is, such as one that isn't JSON.
func (t *Turn) WriteLine(line string) {
	t.s.writeMu.Lock()
	defer t.s.writeMu.Unlock()
	_, _ = io.WriteString(t.s.out, line+"\n")
}

func (t *Turn) item(method string, item map[string]any) {
	t.Notify(method, map[string]any{"item": item})
}

// Message streams an agent message in chunks, then completes it. An interrupt between chunks cuts it short.
func (t *Turn) Message(id, phase string, chunks ...string) {
	t.item(codex.NotifyItemStarted, map[string]any{"type": "agentMessage", "id": id, "text": "", "phase": phase})
	var text strings.Builder
	for _, c := range chunks {
		if t.Interrupted() {
			break
		}
		t.Notify(codex.NotifyMessageDelta, map[string]any{"itemId": id, "delta": c})
		text.WriteString(c)
	}
	t.item(codex.NotifyItemCompleted, map[string]any{"type": "agentMessage", "id": id, "text": text.String(), "phase": phase})
}

// Plan writes a plan item, as a planning turn ends.
func (t *Turn) Plan(id, text string) {
	t.item(codex.NotifyItemStarted, map[string]any{"type": "plan", "id": id, "text": ""})
	t.Notify(codex.NotifyPlanDelta, map[string]any{"itemId": id, "delta": text})
	t.item(codex.NotifyItemCompleted, map[string]any{"type": "plan", "id": id, "text": text})
}

// Usage reports what a model request used.
func (t *Turn) Usage(input, cached, output int64) {
	last := map[string]any{"inputTokens": input, "cachedInputTokens": cached, "cacheWriteInputTokens": 0, "outputTokens": output, "reasoningOutputTokens": 0, "totalTokens": input + output}
	usage := map[string]any{"last": last, "total": last, "modelContextWindow": 400000}
	if t.sub == nil && input > 0 {
		t.s.f.mu.Lock()
		t.s.f.latest = map[string]any{"threadId": t.thread, "turnId": t.id, "tokenUsage": usage}
		t.s.f.mu.Unlock()
	}
	t.Notify(codex.NotifyTokenUsage, map[string]any{"tokenUsage": usage})
}

// Again reports, as a resumed thread does, its latest request of an earlier turn once more: before its turn starts,
// and again when called.
func (t *Turn) Again() {
	t.s.mu.Lock()
	again := t.s.again
	t.s.mu.Unlock()
	if t.sub == nil && again != nil {
		_ = t.s.write(map[string]any{"method": codex.NotifyTokenUsage, "params": again})
	}
}

// Compact compacts the thread as Codex does by itself, with no figures.
func (t *Turn) Compact(id string) {
	item := map[string]any{"type": "contextCompaction", "id": id}
	t.item(codex.NotifyItemStarted, item)
	t.item(codex.NotifyItemCompleted, item)
	t.Usage(0, 0, 0)
}

// Command runs a shell command as Codex does: it starts, asks the host about it when ask is set, streams its output
// when it may run, and completes. It answers the host's decision, empty when nobody was asked.
func (t *Turn) Command(id, command, out string, ask bool) string {
	return t.command(nil, id, command, out, ask)
}

// CommandUntil is Command that asks, resolving the request itself, as Codex may, once giveUp closes.
func (t *Turn) CommandUntil(giveUp <-chan struct{}, id, command, out string) string {
	return t.command(giveUp, id, command, out, true)
}

func (t *Turn) command(giveUp <-chan struct{}, id, command, out string, ask bool) string {
	item := map[string]any{"type": "commandExecution", "id": id, "command": command, "cwd": "/fake/cwd", "status": "inProgress", "commandActions": []any{map[string]any{"type": "unknown", "command": command}}, "aggregatedOutput": nil}
	t.item(codex.NotifyItemStarted, item)
	decision := ""
	if ask {
		resp, ok := t.s.ask(t, giveUp, codex.RequestCommandApproval, map[string]any{"threadId": t.thread, "turnId": t.id, "itemId": id, "command": command, "cwd": "/fake/cwd", "startedAtMs": 1})
		var r codex.ApprovalResult
		if ok && resp != nil {
			_ = json.Unmarshal(resp, &r)
		}
		decision = r.Decision
		if decision != codex.Accept {
			item["status"] = "declined"
			t.item(codex.NotifyItemCompleted, item)
			return decision
		}
	}
	t.Notify(codex.NotifyCommandOutput, map[string]any{"itemId": id, "delta": out})
	item["status"], item["aggregatedOutput"], item["exitCode"] = "completed", out, 0
	t.item(codex.NotifyItemCompleted, item)
	return decision
}

// FileChange changes a file as Codex does, asking the host about it when ask is set, and answers the host's decision.
func (t *Turn) FileChange(id, path string, ask bool) string {
	item := map[string]any{"type": "fileChange", "id": id, "status": "inProgress", "changes": []any{map[string]any{"path": path, "kind": map[string]any{"type": "update"}, "diff": "@@"}}}
	t.item(codex.NotifyItemStarted, item)
	decision := ""
	if ask {
		resp, ok := t.s.ask(t, nil, codex.RequestFileApproval, map[string]any{"threadId": t.thread, "turnId": t.id, "itemId": id, "startedAtMs": 1})
		var r codex.ApprovalResult
		if ok && resp != nil {
			_ = json.Unmarshal(resp, &r)
		}
		decision = r.Decision
	}
	item["status"] = "completed"
	if ask && decision != codex.Accept {
		item["status"] = "declined"
	}
	t.item(codex.NotifyItemCompleted, item)
	return decision
}

// ToolCall calls one of the host's dynamic tools, and answers what it said and whether it succeeded.
func (t *Turn) ToolCall(id, tool string, arguments any) (string, bool) {
	item := map[string]any{"type": "dynamicToolCall", "id": id, "namespace": nil, "tool": tool, "arguments": arguments, "status": "inProgress", "contentItems": nil, "success": nil}
	t.item(codex.NotifyItemStarted, item)
	resp, _ := t.s.ask(t, nil, codex.RequestToolCall, map[string]any{"threadId": t.thread, "turnId": t.id, "callId": id, "namespace": nil, "tool": tool, "arguments": arguments})
	var r codex.ToolCallResult
	_ = json.Unmarshal(resp, &r)
	text := ""
	if len(r.ContentItems) > 0 {
		text = r.ContentItems[0].Text
	}
	item["status"], item["contentItems"], item["success"] = "completed", r.ContentItems, r.Success
	if !r.Success {
		item["status"] = "failed"
	}
	t.item(codex.NotifyItemCompleted, item)
	return text, r.Success
}
