// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// The runner's tools reach the agent through the tools bridge, an MCP server the agent starts in the sandbox. The
// bridge is what says a call is one of Anorak's: it shows each call as it reaches it, and the agent's own report of
// the call, which the agent names as it likes, is held until a bridge call matches it and then dropped, or shown as
// the agent reported it when it ends unmatched.

// mcpProtocols are the MCP versions the server answers in: the client's when it asks for one of them, else the last.
var mcpProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

// maxBridged bounds the bridge calls kept for an agent report that may still come.
const maxBridged = 64

// bridged is a bridge call no agent report matched yet.
type bridged struct {
	tool  string
	input json.Value
}

// mcpServer is the bridge's stub as session/new passes it.
func mcpServer(b *runner.Bridge) MCPServer {
	srv := b.Server()
	env := make([]EnvVariable, 0, len(srv.Env))
	for _, k := range slices.Sorted(maps.Keys(srv.Env)) {
		env = append(env, EnvVariable{Name: k, Value: srv.Env[k]})
	}
	return MCPServer{Name: srv.Name, Command: srv.Command, Args: append([]string{}, srv.Args...), Env: env}
}

// serveTools answers each connection the agent makes to the bridge, until the bridge closes.
func (s *session) serveTools() {
	for {
		c, err := s.bridge.Accept(context.Background())
		if err != nil {
			return
		}
		conn := jsonrpc.NewConn(c, c, s.mcp, jsonrpc.Options{Name: s.spec.Display + "'s MCP client", Resolved: mcpCancelled})
		go func() {
			for range conn.Notifications() { // notifications/initialized and cancellations: nothing to do
			}
			_ = c.Close()
		}()
	}
}

// mcpCancelled is the call a notifications/cancelled gives up, whose context then ends.
func mcpCancelled(method string, params json.Value) (json.Value, bool) {
	var p struct {
		RequestID json.Value `json:"requestId"`
	}
	if method != "notifications/cancelled" || json.Unmarshal(params, &p) != nil || len(p.RequestID) == 0 {
		return nil, false
	}
	return p.RequestID, true
}

type mcpTool struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	InputSchema json.Value `json:"inputSchema"`
}

type mcpText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type mcpResult struct {
	Content []mcpText `json:"content"`
	IsError bool      `json:"isError,omitzero"`
}

// mcp answers the agent's MCP requests to the bridge.
func (s *session) mcp(ctx context.Context, method string, params json.Value) (any, error) {
	switch method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(params, &p)
		version := mcpProtocols[len(mcpProtocols)-1]
		if slices.Contains(mcpProtocols, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": version, "capabilities": map[string]any{"tools": map[string]any{}},
			"serverInfo": map[string]string{"name": runner.BridgeServerName, "version": "1"},
		}, nil
	case "ping":
		return struct{}{}, nil
	case "tools/list":
		list := make([]mcpTool, 0, len(s.tools))
		for _, t := range s.tools {
			list = append(list, mcpTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
		return map[string]any{"tools": list}, nil
	case "tools/call":
		return s.callTool(ctx, params), nil
	}
	return nil, fmt.Errorf("method not found: %s", method)
}

// callTool runs a call of one of the runner's tools: a tool that asks runs only in a build turn, once the driver
// allows that call.
func (s *session) callTool(ctx context.Context, params json.Value) *mcpResult {
	failed := func(text string) *mcpResult {
		return &mcpResult{Content: []mcpText{{Type: "text", Text: text}}, IsError: true}
	}
	var p struct {
		Name      string     `json:"name"`
		Arguments json.Value `json:"arguments"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return failed("the call's parameters: " + err.Error())
	}
	i := slices.IndexFunc(s.tools, func(t runner.Tool) bool { return t.Name == p.Name })
	if i < 0 {
		return failed("no such tool: " + p.Name)
	}
	t := s.tools[i]
	args := p.Arguments
	if len(args) == 0 || string(args) == "null" {
		args = json.Value(`{}`)
	}
	id := "anorak-" + uuid.Must(uuid.NewV7()).String()
	if !s.bridgeCall(ctx, id, &t, args) {
		return failed("The turn is over.")
	}
	if t.Asks {
		msg := "Anorak refuses this tool outside a build turn."
		if s.mode == agent.PhaseBuild {
			allowed, err := t.Ask(ctx, id, args, func(a runner.Asked) (string, bool, error) { return s.askTool(ctx, id, t.Name, a) })
			switch {
			case err == nil && allowed:
				msg = ""
			case errors.Is(err, errInterrupted):
				msg = "Cancelled with the prompt."
			case ctx.Err() != nil:
				msg = "The agent gave the call up."
			case err != nil:
				msg = err.Error()
			default:
				msg = "The person denied this."
			}
		}
		if msg != "" {
			s.bridgeResult(id, agent.ToolDenied, msg)
			return failed(msg)
		}
		defer t.Ended(id) // the ask and the call are one request: an allow it didn't use ends with it
	}
	text, err := t.Call(runner.WithCallID(ctx, id), args)
	if err != nil {
		s.bridgeResult(id, agent.ToolError, err.Error())
		return failed(err.Error())
	}
	s.bridgeResult(id, agent.ToolOK, text)
	return &mcpResult{Content: []mcpText{{Type: "text", Text: text}}}
}

// bridgeCall shows a bridge call, and drops the agent's report it matches; false when the turn is over.
func (s *session) bridgeCall(ctx context.Context, id string, t *runner.Tool, input json.Value) bool {
	shown := false
	s.inOrder(ctx, func() {
		if s.exit != nil {
			return
		}
		shown = true
		s.closeText()
		s.lastMessage = ""
		if held := s.matchHeld(t.Name, input); held != "" {
			delete(s.held, held)
			s.dropped[held] = true
		} else {
			s.bridged = append(s.bridged, bridged{tool: t.Name, input: input})
			if len(s.bridged) > maxBridged {
				s.bridged = s.bridged[1:]
			}
		}
		s.called[id] = true
		s.emit(agent.KindToolCall, agent.ToolCall{CallID: id, Tool: t.Name, Title: t.Name, Input: object(t.JournalInput(input))})
	})
	return shown
}

// bridgeResult shows a bridge call's end, unless the turn ended first.
func (s *session) bridgeResult(id string, status agent.ToolStatus, output string) {
	s.inOrder(context.Background(), func() { // also for a call the agent gave up
		if s.exit != nil || s.resulted[id] {
			return
		}
		s.resulted[id] = true
		s.emit(agent.KindToolResult, agent.ToolResult{CallID: id, Status: status, Output: output})
	})
}

// askTool asks the driver about a call of a tool that asks, once the agent takes another approval, and waits for
// their answer, which answers the approval's request_id. An interrupt cancels it.
func (s *session) askTool(ctx context.Context, callID, tool string, a runner.Asked) (string, bool, error) {
	select {
	case s.slot <- struct{}{}:
	case <-ctx.Done():
		return "", false, context.Cause(ctx)
	}
	defer func() { <-s.slot }()
	var id string
	var wait chan agent.ApprovalDecision
	var abort chan struct{}
	over := false
	options := []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}
	s.inOrder(ctx, func() {
		s.closeText()
		s.mu.Lock() // to the card, as request does
		defer s.mu.Unlock()
		if ctx.Err() != nil || s.exit != nil || s.interrupted {
			over = true
			return
		}
		if !s.markPublished() {
			return
		}
		id = uuid.Must(uuid.NewV7()).String()
		wait, abort = make(chan agent.ApprovalDecision, 1), make(chan struct{})
		s.asked, s.askedCtx, s.askedTool, s.askedInput, s.offered, s.answer, s.abort = id, ctx, tool, nil, options, wait, abort
		s.emit(agent.KindApprovalRequested, agent.ApprovalRequested{
			RequestID: id, CallID: callID, Tool: tool, Summary: conversation.Cut(a.Summary, 1024), Options: options,
			Permission: a.Permission, PermissionPin: a.PermissionPin, Pin: a.Pin, Seal: a.Seal, Edit: a.Edit,
		})
	})
	switch {
	case over:
		return "", false, errInterrupted
	case wait == nil:
		return "", false, errors.New("the session is stopping")
	}
	select {
	case d := <-wait:
		return id, d.Allows(), nil
	case <-abort:
		return id, false, errInterrupted
	case <-ctx.Done(): // the agent gave the call up: its card goes, and an answer to it allows nothing
		s.giveUp(id)
		return id, false, context.Cause(ctx)
	}
}

// anorakTool is the runner's tool an agent's title names, as the agent names an MCP server's tools, "" when none.
func (s *session) anorakTool(title string) string {
	title = strings.TrimSpace(title)
	srv := runner.BridgeServerName
	for _, prefix := range []string{"mcp__" + srv + "__", srv + "__", srv + "_", srv + "-", srv + "/", srv + "."} {
		if name, ok := strings.CutPrefix(title, prefix); ok && slices.ContainsFunc(s.tools, func(t runner.Tool) bool { return t.Name == name }) {
			return name
		}
	}
	return ""
}

// reported is the runner's tool an agent's report of a call names, by its title or as bridgeAsk, and the input it
// reports for it; "" when none.
func (s *session) reported(u *SessionUpdate) (string, json.Value) {
	if name := s.anorakTool(u.Title); name != "" {
		return name, u.RawInput
	}
	return s.bridgeAsk(u)
}

// matchHeld is the first held agent report of a call of tool with input, or with no input yet; "" when none.
func (s *session) matchHeld(tool string, input json.Value) string {
	for _, id := range s.heldOrder {
		if h := s.held[id]; h != nil {
			if name, in := s.reported(h); name == tool && sameInput(in, input) {
				return id
			}
		}
	}
	return ""
}

// matchBridged takes the first bridge call the held report matches, and reports whether there was one.
func (s *session) matchBridged(h *SessionUpdate) bool {
	tool, input := s.reported(h)
	for i, b := range s.bridged {
		if b.tool == tool && sameInput(input, b.input) {
			s.bridged = slices.Delete(s.bridged, i, i+1)
			return true
		}
	}
	return false
}

// sameInput reports whether an agent report's input is the bridge call's, or not given yet.
func sameInput(report, input json.Value) bool {
	if object(report) == nil {
		return true
	}
	var a, b any
	if json.Unmarshal(report, &a) != nil || json.Unmarshal(input, &b) != nil {
		return false
	}
	x, errX := json.MarshalDeterministic(a)
	y, errY := json.MarshalDeterministic(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

// hold keeps an agent's report of what may be a bridge call, and reports whether it is held or dropped: shown only
// once it ends unmatched, or with the prompt's end.
func (s *session) hold(id string, u *SessionUpdate) (*SessionUpdate, bool) {
	if s.dropped[id] {
		return nil, true
	}
	h := s.held[id]
	if h == nil {
		if tool, _ := s.reported(u); s.called[id] || s.own[id] || tool == "" {
			return u, false
		}
		h = &SessionUpdate{SessionUpdate: u.SessionUpdate, ToolCallID: u.ToolCallID}
		s.held[id] = h
		s.heldOrder = append(s.heldOrder, id)
	}
	if u.Title != "" {
		h.Title = u.Title
	}
	if u.Kind != "" {
		h.Kind = u.Kind
	}
	if object(u.RawInput) != nil {
		h.RawInput = u.RawInput
	}
	if len(u.Content) > 0 {
		h.Content = u.Content
	}
	if len(u.RawOutput) > 0 {
		h.RawOutput = u.RawOutput
	}
	if len(u.Meta) > 0 {
		h.Meta = u.Meta
	}
	h.Status = u.Status
	if s.matchBridged(h) {
		delete(s.held, id)
		s.dropped[id] = true
		return nil, true
	}
	if h.Status != ToolCompleted && h.Status != ToolFailed {
		return nil, true
	}
	delete(s.held, id)
	return h, false
}

// unhold shows an agent's report it holds, for a call the agent asks about: the agent's own gate applies to it, so
// it is shown as the agent's.
func (s *session) unhold(id string) {
	s.own[id] = true
	if h := s.held[id]; h != nil {
		delete(s.held, id)
		s.showCall(id, h)
	}
}

// flushHeld shows the reports still held when the prompt ends.
func (s *session) flushHeld() {
	for _, id := range s.heldOrder {
		if h := s.held[id]; h != nil {
			delete(s.held, id)
			s.own[id] = true
			s.showCall(id, h)
		}
	}
	s.heldOrder = nil
}
