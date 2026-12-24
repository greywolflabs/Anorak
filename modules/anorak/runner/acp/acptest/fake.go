// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package acptest has a fake ACP agent that speaks the Agent Client Protocol over standard input and output, as the
// agents the spike tried do, for tests of the runner's ACP engine.
package acptest

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"

	"gitea.dev/modules/anorak/runner/acp"
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"
)

func (f *Fake) agentInfo() map[string]any {
	if f.NoVersion {
		return map[string]any{"name": "fake"}
	}
	return map[string]any{"name": "fake", "version": cmp.Or(f.Version, "1.0.0")}
}

// Fake is a fake ACP agent. Its zero value answers each prompt with end_turn and nothing else.
type Fake struct {
	Version   string // its agentInfo's, 1.0.0 without one
	NoVersion bool   // its agentInfo names none
	SessionID string // what session/new answers, sess-1 without one
	Images    bool
	// LoadSession and Resume make it take session/load, which replays the session's history first, and session/resume.
	LoadSession, Resume bool
	// Gone makes session/load and session/resume refuse with this message, as for a session the agent no longer has.
	Gone string
	// ResumeUsage makes session/resume send a usage_update with this context before it answers.
	ResumeUsage int64
	// Close and Delete make it offer session/close and session/delete.
	Close, Delete bool
	// Legacy makes it give the older modes and models instead of config options.
	Legacy  bool
	Models  []string // fake-model without any
	Model   string   // the session's model at first, the first of Models without one
	Modes   []string // its mode IDs, build and plan without any
	Efforts []string // a thought_level option's values; none without any
	// ModelEfforts, when set, are each model's thought_level values instead, while it is the session's model.
	ModelEfforts map[string][]string
	// LoginRequired makes session/new refuse for a missing sign-in.
	LoginRequired bool
	// AuthMethods are what initialize answers as its ways to sign in; none without any.
	AuthMethods []any
	// SignInWait makes it write this line instead of answering, and read what comes as a sign-in's code, as Gemini CLI
	// does without one.
	SignInWait string
	// Refused makes it end at once with this error, as a program the sandbox refused to start.
	Refused error
	// PermissionOptions are what its permission requests offer: allow_once, allow_always and reject_once without any.
	PermissionOptions []acp.PermissionOption
	// Turn plays a prompt; the fake answers the prompt with the stop reason Turn set, end_turn without one, or
	// cancelled after a session/cancel.
	Turn func(t *Turn, prompt string)
	// Dial connects to the MCP server the latest session was given, as the agent would start it.
	Dial func(server acp.MCPServer) (io.ReadWriteCloser, error)

	mu        sync.Mutex
	out       io.Writer
	writeMu   sync.Mutex
	client    acp.Implementation
	sessions  []map[string]json.Value
	settings  []map[string]json.Value
	prompts   [][]acp.ContentBlock
	cancels   int
	forgets   []string // the methods that closed or deleted a session
	nextID    int64    // its own requests' IDs, from 0 as OpenCode's
	waiting   map[string]chan json.Value
	cancelled chan struct{}
	options   map[string]string // config option values
	done      chan struct{}     // its input ended
	mcp       *jsonrpc.Conn     // its connection to the session's MCP server, once a turn used it
}

// Client is what initialize said of the client.
func (f *Fake) Client() acp.Implementation {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.client
}

// Sessions are the params of session/new, session/load and session/resume, in order, each with its method.
func (f *Fake) Sessions() []map[string]json.Value {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sessions)
}

// Settings are the params of session/set_config_option, session/set_mode and session/set_model, with their methods.
func (f *Fake) Settings() []map[string]json.Value {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.settings)
}

// Forgets are the session/close and session/delete requests it took, in order.
func (f *Fake) Forgets() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.forgets)
}

// Prompts are the prompts' content, in order.
func (f *Fake) Prompts() [][]acp.ContentBlock {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.prompts)
}

// Cancels counts the session/cancel notifications.
func (f *Fake) Cancels() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cancels
}

// Pipe starts the fake and answers its standard input and output, and how to wait for its exit.
func (f *Fake) Pipe() (io.WriteCloser, io.ReadCloser, func() error) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	f.mu.Lock()
	f.out, f.waiting, f.options = outW, map[string]chan json.Value{}, map[string]string{"model": cmp.Or(f.Model, f.models()[0]), "mode": f.modes()[0]}
	f.mcp = nil // a new process starts its servers again
	f.done = make(chan struct{})
	f.mu.Unlock()
	done := make(chan error, 1)
	if f.Refused != nil {
		_ = outW.Close()
		go func() { _, _ = io.Copy(io.Discard, inR) }()
		done <- f.Refused
		return inW, outR, func() error { return <-done }
	}
	go func() {
		err := f.serve(inR)
		close(f.done)
		_ = outW.Close()
		_ = inR.Close()
		done <- err
	}()
	return inW, outR, func() error { return <-done }
}

func (f *Fake) models() []string { return or(f.Models, []string{"fake-model"}) }
func (f *Fake) modes() []string  { return or(f.Modes, []string{"build", "plan"}) }

func or[T any](list, otherwise []T) []T {
	if len(list) == 0 {
		return otherwise
	}
	return list
}

type message struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      json.Value     `json:"id,omitzero"`
	Method  string         `json:"method,omitzero"`
	Params  json.Value     `json:"params,omitzero"`
	Result  json.Value     `json:"result,omitzero"`
	Error   *jsonrpc.Error `json:"error,omitzero"`
}

func (f *Fake) write(m *message) {
	m.JSONRPC = "2.0"
	b, _ := json.Marshal(m)
	f.writeMu.Lock()
	defer f.writeMu.Unlock()
	_, _ = f.out.Write(append(b, '\n'))
}

func (f *Fake) answer(id json.Value, result any) {
	b, _ := json.Marshal(result)
	f.write(&message{ID: id, Result: b})
}

func (f *Fake) refuse(id json.Value, code int, msg string) {
	f.write(&message{ID: id, Error: &jsonrpc.Error{Code: code, Message: msg}})
}

func (f *Fake) serve(in io.Reader) error {
	if f.SignInWait != "" {
		f.mu.Lock()
		out := f.out
		f.mu.Unlock()
		if _, err := io.WriteString(out, f.SignInWait+"\n"); err != nil {
			return err
		}
		_, err := io.Copy(io.Discard, in)
		return err
	}
	sc := bufio.NewScanner(in)
	sc.Buffer(nil, jsonrpc.MaxLine)
	for sc.Scan() {
		var m message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return fmt.Errorf("the client wrote a line that isn't JSON-RPC: %w", err)
		}
		switch {
		case m.Method == "" && len(m.ID) > 0: // the answer to a request of the fake's
			f.mu.Lock()
			ch := f.waiting[string(m.ID)]
			delete(f.waiting, string(m.ID))
			f.mu.Unlock()
			if ch != nil {
				ch <- m.Result
			}
		case m.Method == acp.MethodSessionCancel:
			f.mu.Lock()
			f.cancels++
			if f.cancelled != nil {
				close(f.cancelled)
				f.cancelled = nil
			}
			f.mu.Unlock()
		case m.Method != "":
			f.request(&m)
		}
	}
	return sc.Err()
}

func (f *Fake) request(m *message) {
	params := map[string]json.Value{}
	_ = json.Unmarshal(m.Params, &params)
	switch m.Method {
	case acp.MethodInitialize:
		var p acp.InitializeParams
		_ = json.Unmarshal(m.Params, &p)
		f.mu.Lock()
		f.client = p.ClientInfo
		f.mu.Unlock()
		f.answer(m.ID, map[string]any{
			"protocolVersion":   acp.ProtocolVersion,
			"agentCapabilities": f.capabilities(),
			"agentInfo":         f.agentInfo(),
			"authMethods":       append([]any{}, f.AuthMethods...),
		})
	case acp.MethodSessionNew:
		f.record(&f.sessions, m.Method, params)
		if f.LoginRequired {
			f.refuse(m.ID, -32000, "Authentication required")
			return
		}
		res := f.state()
		res["sessionId"] = cmp.Or(f.SessionID, "sess-1")
		f.answer(m.ID, res)
	case acp.MethodSessionLoad, acp.MethodSessionResume:
		f.record(&f.sessions, m.Method, params)
		if m.Method == acp.MethodSessionLoad && !f.LoadSession || m.Method == acp.MethodSessionResume && !f.Resume {
			f.refuse(m.ID, -32601, "Method not found: "+m.Method)
			return
		}
		if f.Gone != "" {
			f.refuse(m.ID, -32602, f.Gone)
			return
		}
		if m.Method == acp.MethodSessionLoad {
			var id string
			_ = json.Unmarshal(params["sessionId"], &id)
			t := &Turn{f: f, session: id}
			t.Update(map[string]any{"sessionUpdate": "user_message_chunk", "content": map[string]string{"type": "text", "text": "Fix it"}})
			t.Message("Earlier answer.")
			t.ToolCall("old-1", "execute", "make old", map[string]any{"command": "make old"})
		} else if f.ResumeUsage > 0 {
			var id string
			_ = json.Unmarshal(params["sessionId"], &id)
			(&Turn{f: f, session: id}).Usage(f.ResumeUsage, 200_000)
		}
		f.answer(m.ID, f.state())
	case acp.MethodSetConfigOption, acp.MethodSetMode, acp.MethodSetModel:
		f.record(&f.settings, m.Method, params)
		var id, value string
		switch m.Method {
		case acp.MethodSetConfigOption:
			_ = json.Unmarshal(params["configId"], &id)
			_ = json.Unmarshal(params["value"], &value)
		case acp.MethodSetMode:
			id = "mode"
			_ = json.Unmarshal(params["modeId"], &value)
		default:
			id = "model"
			_ = json.Unmarshal(params["modelId"], &value)
		}
		f.mu.Lock()
		f.options[id] = value
		f.mu.Unlock()
		if m.Method == acp.MethodSetConfigOption {
			f.answer(m.ID, map[string]any{"configOptions": f.state()["configOptions"]})
		} else {
			f.answer(m.ID, map[string]any{})
		}
	case acp.MethodSessionClose, acp.MethodSessionDelete:
		if m.Method == acp.MethodSessionClose && !f.Close || m.Method == acp.MethodSessionDelete && !f.Delete {
			f.refuse(m.ID, -32601, "Method not found: "+m.Method)
			return
		}
		f.mu.Lock()
		f.forgets = append(f.forgets, m.Method)
		f.mu.Unlock()
		f.answer(m.ID, map[string]any{})
	case acp.MethodSessionPrompt:
		var p acp.PromptParams
		_ = json.Unmarshal(m.Params, &p)
		f.mu.Lock()
		f.prompts = append(f.prompts, p.Prompt)
		cancelled := make(chan struct{})
		f.cancelled = cancelled
		f.mu.Unlock()
		go func() {
			t := &Turn{f: f, session: p.SessionID, cancelled: cancelled}
			if f.Turn != nil {
				var text strings.Builder
				for _, b := range p.Prompt {
					text.WriteString(b.Text)
				}
				f.Turn(t, text.String())
			}
			if t.failure != nil {
				f.write(&message{ID: m.ID, Error: t.failure})
				return
			}
			stop := t.stop
			select {
			case <-cancelled:
				stop = cmp.Or(stop, acp.StopCancelled)
			default:
			}
			res := map[string]any{"stopReason": cmp.Or(stop, acp.StopEndTurn)}
			if t.usage != nil {
				res["usage"] = t.usage
			}
			f.answer(m.ID, res)
		}()
	default:
		f.refuse(m.ID, -32601, "Method not found: "+m.Method)
	}
}

func (f *Fake) record(list *[]map[string]json.Value, method string, params map[string]json.Value) {
	params["method"], _ = json.Marshal(method)
	f.mu.Lock()
	*list = append(*list, params)
	f.mu.Unlock()
}

func (f *Fake) capabilities() map[string]any {
	caps := map[string]any{"loadSession": f.LoadSession, "promptCapabilities": map[string]any{"image": f.Images}}
	sessions := map[string]any{}
	for name, on := range map[string]bool{"resume": f.Resume, "close": f.Close, "delete": f.Delete} {
		if on {
			sessions[name] = map[string]any{}
		}
	}
	if len(sessions) > 0 {
		caps["sessionCapabilities"] = sessions
	}
	return caps
}

// state is the session's settings as session/new answers them.
func (f *Fake) state() map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	values := func(ids []string) []map[string]string {
		out := make([]map[string]string, 0, len(ids))
		for _, id := range ids {
			out = append(out, map[string]string{"value": id, "name": id})
		}
		return out
	}
	if f.Legacy {
		var modes, models []map[string]string
		for _, id := range f.modes() {
			modes = append(modes, map[string]string{"id": id, "name": id})
		}
		for _, id := range f.models() {
			models = append(models, map[string]string{"modelId": id, "name": id})
		}
		return map[string]any{
			"modes":  map[string]any{"currentModeId": f.options["mode"], "availableModes": modes},
			"models": map[string]any{"currentModelId": f.options["model"], "availableModels": models},
		}
	}
	options := []map[string]any{
		{"id": "model", "name": "Model", "category": acp.CategoryModel, "type": "select", "currentValue": f.options["model"], "options": values(f.models())},
		{"id": "mode", "name": "Mode", "category": acp.CategoryMode, "type": "select", "currentValue": f.options["mode"], "options": values(f.modes())},
	}
	efforts := f.Efforts
	if f.ModelEfforts != nil {
		efforts = f.ModelEfforts[f.options["model"]]
	}
	if len(efforts) > 0 {
		options = append(options, map[string]any{
			"id": "effort", "name": "Effort", "category": acp.CategoryThoughtLevel, "type": "select",
			"currentValue": cmp.Or(f.options["effort"], efforts[0]), "options": values(efforts),
		})
	}
	return map[string]any{"configOptions": options}
}

// Turn is a prompt the fake plays.
type Turn struct {
	f         *Fake
	session   string
	cancelled chan struct{}
	stop      string
	failure   *jsonrpc.Error
	usage     *acp.Usage
}

// Update sends a session/update.
func (t *Turn) Update(update map[string]any) {
	b, _ := json.Marshal(map[string]any{"sessionId": t.session, "update": update})
	t.f.write(&message{Method: acp.NotifySessionUpdate, Params: b})
}

// Message streams an agent message in chunks.
func (t *Turn) Message(chunks ...string) {
	for _, c := range chunks {
		t.Update(map[string]any{"sessionUpdate": acp.UpdateMessageChunk, "content": map[string]string{"type": "text", "text": c}})
	}
}

// Thought streams the agent's thinking.
func (t *Turn) Thought(text string) {
	t.Update(map[string]any{"sessionUpdate": acp.UpdateThoughtChunk, "content": map[string]string{"type": "text", "text": text}})
}

// ToolCall starts a tool call of a kind, such as execute or edit.
func (t *Turn) ToolCall(id, kind, title string, input any) {
	t.Update(map[string]any{"sessionUpdate": acp.UpdateToolCall, "toolCallId": id, "title": title, "kind": kind, "status": "pending", "rawInput": input})
}

// ToolResult ends a tool call as completed or failed, with its output as text content.
func (t *Turn) ToolResult(id, status, output string) {
	t.Update(map[string]any{
		"sessionUpdate": acp.UpdateToolCallUpdate, "toolCallId": id, "status": status,
		"content": []any{map[string]any{"type": "content", "content": map[string]string{"type": "text", "text": output}}},
	})
}

// Usage reports the session's context.
func (t *Turn) Usage(used, size int64) {
	t.Update(map[string]any{"sessionUpdate": acp.UpdateUsage, "used": used, "size": size})
}

// PromptUsage sets the token counts the prompt's answer gives.
func (t *Turn) PromptUsage(u acp.Usage) { t.usage = &u }

// SessionInfo sends a session_info_update with this _meta, as OpenCode says it compacted the session.
func (t *Turn) SessionInfo(meta map[string]any) {
	t.Update(map[string]any{"sessionUpdate": acp.UpdateSessionInfo, "_meta": meta})
}

// Ask asks the client's permission for a tool call it started, and answers the kind of the option it chose, or
// cancelled.
func (t *Turn) Ask(id, kind, title string, input any) string {
	f := t.f
	f.mu.Lock()
	reqID := strconv.FormatInt(f.nextID, 10)
	f.nextID++
	ch := make(chan json.Value, 1)
	f.waiting[reqID] = ch
	f.mu.Unlock()
	options := or(f.PermissionOptions, []acp.PermissionOption{
		{OptionID: "once", Name: "Allow once", Kind: acp.OptionAllowOnce},
		{OptionID: "always", Name: "Always allow", Kind: acp.OptionAllowAlways},
		{OptionID: "reject", Name: "Reject", Kind: acp.OptionRejectOnce},
	})
	b, _ := json.Marshal(map[string]any{
		"sessionId": t.session,
		"toolCall":  map[string]any{"toolCallId": id, "title": title, "kind": kind, "status": "pending", "rawInput": input},
		"options":   options,
	})
	f.write(&message{ID: json.Value(reqID), Method: acp.RequestPermission, Params: b})
	var raw json.Value
	select {
	case raw = <-ch:
	case <-f.done:
	}
	var res acp.PermissionResult
	if json.Unmarshal(raw, &res) != nil || res.Outcome.Outcome != acp.OutcomeSelected {
		return acp.OutcomeCancelled
	}
	for _, o := range options {
		if o.OptionID == res.Outcome.OptionID {
			return o.Kind
		}
	}
	return "unknown option " + res.Outcome.OptionID
}

// WaitCancel waits for the client to cancel the prompt.
func (t *Turn) WaitCancel() {
	select {
	case <-t.cancelled:
	case <-t.f.done:
	}
}

// Stop sets the prompt's stop reason.
func (t *Turn) Stop(reason string) { t.stop = reason }

// Fail makes the prompt's answer an error, with data as the agent gives it.
func (t *Turn) Fail(code int, msg string, data any) {
	b, _ := json.Marshal(data)
	t.failure = &jsonrpc.Error{Code: code, Message: msg, Data: b}
}

// mcpConn is the fake's MCP connection to the latest session's server, made and initialized at its first use.
func (f *Fake) mcpConn() (*jsonrpc.Conn, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.mcp != nil {
		return f.mcp, nil
	}
	if f.Dial == nil || len(f.sessions) == 0 {
		return nil, errors.New("no MCP server to call")
	}
	var servers []acp.MCPServer
	if json.Unmarshal(f.sessions[len(f.sessions)-1]["mcpServers"], &servers) != nil || len(servers) == 0 {
		return nil, errors.New("the session has no MCP server")
	}
	rwc, err := f.Dial(servers[0])
	if err != nil {
		return nil, err
	}
	c := jsonrpc.NewConn(rwc, rwc, nil, jsonrpc.Options{Name: "the MCP server"})
	go func() {
		for range c.Notifications() {
		}
	}()
	ctx := context.Background()
	if err := c.Call(ctx, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]string{"name": "fake", "version": "1"}}, nil); err != nil {
		return nil, err
	}
	if err := c.Notify(ctx, "notifications/initialized", nil); err != nil {
		return nil, err
	}
	f.mcp = c
	return c, nil
}

// ListTools lists the session's MCP server's tools by name.
func (t *Turn) ListTools() ([]string, error) {
	c, err := t.f.mcpConn()
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := c.Call(context.Background(), "tools/list", map[string]any{}, &res); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(res.Tools))
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names, nil
}

// CallTool calls a tool of the session's MCP server, and answers its text and whether it failed.
func (t *Turn) CallTool(name string, args any) (string, bool) {
	c, err := t.f.mcpConn()
	if err != nil {
		return err.Error(), true
	}
	var res struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := c.Call(context.Background(), "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
		return err.Error(), true
	}
	var text []string
	for _, b := range res.Content {
		text = append(text, b.Text)
	}
	return strings.Join(text, "\n"), res.IsError
}

// CancelToolCall calls a tool on a connection of its own, waits for wait, then gives the call up with
// notifications/cancelled. The connection stays open, so only the cancellation can end the call.
func (t *Turn) CancelToolCall(name string, args any, wait func()) error {
	f := t.f
	f.mu.Lock()
	var servers []acp.MCPServer
	_ = json.Unmarshal(f.sessions[len(f.sessions)-1]["mcpServers"], &servers)
	f.mu.Unlock()
	if f.Dial == nil || len(servers) == 0 {
		return errors.New("no MCP server to call")
	}
	rwc, err := f.Dial(servers[0])
	if err != nil {
		return err
	}
	sc := bufio.NewScanner(rwc)
	sc.Buffer(nil, jsonrpc.MaxLine)
	send := func(v any) error {
		b, _ := json.Marshal(v)
		_, err := rwc.Write(append(b, '\n'))
		return err
	}
	if err := send(map[string]any{"jsonrpc": "2.0", "id": "init", "method": "initialize", "params": map[string]any{"protocolVersion": "2025-06-18"}}); err != nil {
		return err
	}
	if !sc.Scan() {
		return errors.New("no answer to initialize")
	}
	go func() { // the rest is never read
		for sc.Scan() {
		}
	}()
	if err := send(map[string]any{"jsonrpc": "2.0", "id": "call", "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}}); err != nil {
		return err
	}
	wait()
	return send(map[string]any{"jsonrpc": "2.0", "method": "notifications/cancelled", "params": map[string]any{"requestId": "call", "reason": "given up"}})
}
