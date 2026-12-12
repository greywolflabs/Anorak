// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package modelfake is a model server that answers Claude Code (/v1/messages), Codex (/v1/responses) and OpenCode
// (/v1/chat/completions) by a script, and tells whether a request carried anything but its own key, for checks
//.
//
// The script is the last user message holding a probe word, and the tool results after it:
//
//	probe:run-two      a shell call, then another once the first has a result, then a short answer
//	probe:node {json}  a submit_outputs call with the JSON as its input (through OpenCode's execute when that's how
//	                   its tools are offered), then a short answer
//	probe:slow         an answer streamed one line per Delay, Lines of them
//	probe:hello        a short answer, which ends an earlier probe's script
//
// A conversation with no probe word gets a short answer.
package modelfake

import (
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/json"
)

// Model is the one model the fake lists.
const Model = "modelfake"

// Server is the fake, over plain HTTP on loopback.
type Server struct {
	*httptest.Server
	Key   string        // a request must carry it as its bearer token or x-api-key; "" takes any
	Delay time.Duration // between probe:slow's lines
	Lines int

	mu       sync.Mutex
	requests []Request
}

// Request is what the fake keeps of a request: never a header's value.
type Request struct {
	Path    string
	Stream  bool
	Headers []string // the names
	Foreign []string // the headers that carried a credential other than the fake's key
	Script  string   // what the script answered: text, shell, submit or slow
}

// New starts a fake demanding key.
func New(key string) *Server {
	s := &Server{Key: key, Delay: time.Second, Lines: 60}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Requests are the requests so far, in order.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

var (
	jwt       = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
	probeWord = regexp.MustCompile(`probe:(run-two|node|slow|hello)`)
	nodeInput = regexp.MustCompile(`probe:node\s*(\{[^\n]*\})`)
	shellArgs = []string{"command", "cmd"}
	shells    = []string{"Bash", "exec_command", "shell", "shell_command", "bash", "run_shell_command"}
)

// foreign names the headers of h that carry a credential other than the fake's own key: a subscription's or a
// ChatGPT login's would show here.
func (s *Server) foreign(h http.Header) []string {
	var out []string
	for name, values := range h {
		lower, v := strings.ToLower(name), strings.Join(values, ",")
		switch {
		case lower == "authorization":
			if v != "Bearer "+s.Key && v != "Bearer anorak" { // Claude Code sends anorak when the server has no key
				out = append(out, name)
			}
		case lower == "x-api-key":
			if v != s.Key {
				out = append(out, name)
			}
		case lower == "cookie" || lower == "chatgpt-account-id" || strings.Contains(lower, "oauth"):
			out = append(out, name)
		case strings.Contains(v, "sk-ant-") || jwt.MatchString(v):
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Server) authed(r *http.Request) bool {
	return s.Key == "" || r.Header.Get("Authorization") == "Bearer "+s.Key || r.Header.Get("X-Api-Key") == s.Key
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	req := Request{Path: r.URL.Path, Foreign: s.foreign(r.Header)}
	for name := range r.Header {
		req.Headers = append(req.Headers, name)
	}
	slices.Sort(req.Headers)
	var body map[string]any
	if r.Method == http.MethodPost {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 64*1024*1024))
		_ = json.Unmarshal(b, &body)
		req.Stream, _ = body["stream"].(bool)
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	var p plan
	switch {
	case !s.authed(r):
	case strings.HasSuffix(path, "/messages"):
		p = planFor(body, "messages")
	case strings.HasSuffix(path, "/responses"):
		p = planFor(body, "responses")
	case strings.HasSuffix(path, "/chat/completions"):
		p = planFor(body, "chat")
	}
	req.Script = p.kind
	s.mu.Lock()
	s.requests = append(s.requests, req)
	s.mu.Unlock()

	switch {
	case !s.authed(r):
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "authentication_error", "message": "wrong key"}})
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/models/"+Model): // a client asking about the one model
		writeJSON(w, http.StatusOK, modelInfo(r))
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/models"):
		if r.Header.Get("Anthropic-Version") != "" {
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{modelInfo(r)}, "has_more": false, "first_id": Model, "last_id": Model})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": []any{modelInfo(r)}})
	case strings.HasSuffix(path, "/messages/count_tokens"):
		writeJSON(w, http.StatusOK, map[string]any{"input_tokens": 10})
	case strings.HasSuffix(path, "/messages"):
		s.messages(w, r, body, p)
	case strings.HasSuffix(path, "/responses"):
		s.responses(w, r, body, p)
	case strings.HasSuffix(path, "/chat/completions"):
		s.chat(w, r, body, p)
	default:
		writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]any{"message": "not here"}})
	}
}

// modelInfo is the one model, in the Anthropic or the OpenAI shape as the request's headers ask.
func modelInfo(r *http.Request) map[string]any {
	if r.Header.Get("Anthropic-Version") != "" {
		return map[string]any{"id": Model, "type": "model", "display_name": Model, "created_at": "2026-01-01T00:00:00Z"}
	}
	return map[string]any{"id": Model, "object": "model", "created": 1767225600, "owned_by": "modelfake"}
}

// plan is the script's answer to one request: text, or one tool call.
type plan struct {
	kind  string // text, shell, submit or slow
	text  string
	tool  string
	input map[string]any
}

// planFor reads the conversation of body, in proto's shape, and answers by the script.
func planFor(body map[string]any, proto string) plan {
	var probe string
	results := 0
	for _, m := range slices.Backward(conversation(body, proto)) {
		if m.result {
			results++
			continue
		}
		if m.user && probeWord.MatchString(m.text) {
			probe = m.text
			break
		}
	}
	tools := toolsOf(body)
	done := plan{kind: "text", text: fmt.Sprintf("modelfake: done after %d tool results.", results)}
	switch w := probeWord.FindStringSubmatch(probe); {
	case w == nil || w[1] == "hello":
		return plan{kind: "text", text: "modelfake: hello."}
	case w[1] == "slow":
		return plan{kind: "slow"}
	case w[1] == "run-two" && results < 2:
		for _, name := range shells {
			if t, ok := tools[name]; ok {
				return plan{kind: "shell", tool: name, input: shellInput(t, fmt.Sprintf("touch modelfake-%d.txt", results+1))}
			}
		}
		return plan{kind: "text", text: "modelfake: no shell tool offered."}
	case w[1] == "node" && results == 0:
		input := map[string]any{}
		if m := nodeInput.FindStringSubmatch(probe); m != nil {
			_ = json.Unmarshal([]byte(m[1]), &input)
		}
		for name := range tools {
			if strings.HasSuffix(name, "submit_outputs") {
				return plan{kind: "submit", tool: name, input: input}
			}
		}
		if _, ok := tools["execute"]; ok { // OpenCode offers MCP tools only in its code mode
			b, _ := json.Marshal(input)
			return plan{kind: "submit", tool: "execute", input: map[string]any{"code": `return await tools.anorak["submit_outputs"](` + string(b) + `)`}}
		}
		return plan{kind: "text", text: "modelfake: no submit_outputs tool offered."}
	}
	return done
}

// shellInput is a shell tool's input running command, its other required fields filled by their types.
func shellInput(schema map[string]any, command string) map[string]any {
	props, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	in := map[string]any{}
	for _, r := range required {
		name, _ := r.(string)
		prop, _ := props[name].(map[string]any)
		typ, _ := prop["type"].(string)
		switch {
		case slices.Contains(shellArgs, name) && typ == "array":
			in[name] = []string{"bash", "-lc", command}
		case slices.Contains(shellArgs, name):
			in[name] = command
		case typ == "boolean":
			in[name] = false
		case typ == "number" || typ == "integer":
			in[name] = 0
		default:
			in[name] = "modelfake"
		}
	}
	for _, name := range shellArgs {
		if _, ok := props[name]; ok && in[name] == nil {
			in[name] = command
		}
	}
	if prop, ok := props["sandbox_permissions"].(map[string]any); ok { // Codex runs a command sandboxed unless it's asked for more, which asks the person
		in["sandbox_permissions"], in["justification"] = escalated(prop), "modelfake writes a file"
	}
	return in
}

// escalated is the value of a sandbox_permissions property that asks to run outside the sandbox.
func escalated(prop map[string]any) string {
	values, _ := prop["enum"].([]any)
	for _, v := range values {
		if s, _ := v.(string); strings.Contains(s, "escalat") {
			return s
		}
	}
	return "require_escalated"
}

type message struct {
	user, result bool
	text         string
}

// conversation is body's messages in order: the user's with their text, and tool results.
func conversation(body map[string]any, proto string) []message {
	var out []message
	items, _ := body["messages"].([]any)
	if proto == "responses" {
		if s, ok := body["input"].(string); ok {
			return []message{{user: true, text: s}}
		}
		items, _ = body["input"].([]any)
	}
	for _, it := range items {
		m, _ := it.(map[string]any)
		role, _ := m["role"].(string)
		typ, _ := m["type"].(string)
		switch {
		case typ == "function_call_output" || role == "tool":
			out = append(out, message{result: true})
		case role == "user":
			parts, _ := m["content"].([]any)
			for _, p := range parts {
				if pm, _ := p.(map[string]any); pm["type"] == "tool_result" {
					out = append(out, message{result: true})
				}
			}
			out = append(out, message{user: true, text: textOf(m["content"])})
		}
	}
	return out
}

func textOf(c any) string {
	if s, ok := c.(string); ok {
		return s
	}
	var b strings.Builder
	parts, _ := c.([]any)
	for _, p := range parts {
		if pm, _ := p.(map[string]any); pm != nil {
			if s, ok := pm["text"].(string); ok {
				b.WriteString(s + "\n")
			}
		}
	}
	return b.String()
}

// toolsOf is body's tools by name, each with its input schema.
func toolsOf(body map[string]any) map[string]map[string]any {
	out := map[string]map[string]any{}
	list, _ := body["tools"].([]any)
	for _, t := range list {
		tm, _ := t.(map[string]any)
		if f, ok := tm["function"].(map[string]any); ok {
			tm = f
		}
		name, _ := tm["name"].(string)
		schema, _ := tm["input_schema"].(map[string]any)
		if schema == nil {
			schema, _ = tm["parameters"].(map[string]any)
		}
		if name != "" {
			out[name] = schema
		}
	}
	return out
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// stream writes server-sent events, each a name (none for chat) and its data.
type stream struct {
	w http.ResponseWriter
	f http.Flusher
}

func startStream(w http.ResponseWriter) *stream {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	f, _ := w.(http.Flusher)
	return &stream{w, f}
}

func (s *stream) event(name string, data any) {
	b, _ := json.Marshal(data)
	if name != "" {
		_, _ = fmt.Fprintf(s.w, "event: %s\n", name)
	}
	_, _ = fmt.Fprintf(s.w, "data: %s\n\n", b)
	if s.f != nil {
		s.f.Flush()
	}
}

// chunks are the pieces of an answer to stream: the plan's text whole, or probe:slow's lines one Delay apart.
func (s *Server) chunks(r *http.Request, p plan, each func(string)) {
	if p.kind != "slow" {
		each(p.text)
		return
	}
	for i := range s.Lines {
		each(fmt.Sprintf("line %d of %d\n", i+1, s.Lines))
		select {
		case <-r.Context().Done():
			return
		case <-time.After(s.Delay):
		}
	}
}

func callID(prefix string) string { return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano()) }

func (s *Server) messages(w http.ResponseWriter, r *http.Request, body map[string]any, p plan) {
	model, _ := body["model"].(string)
	id, usage := callID("msg_"), map[string]any{"input_tokens": 10, "output_tokens": 5}
	if !streamed(body) {
		content := []any{map[string]any{"type": "text", "text": p.text}}
		stop := "end_turn"
		if p.tool != "" {
			content, stop = []any{map[string]any{"type": "tool_use", "id": callID("toolu_"), "name": p.tool, "input": p.input}}, "tool_use"
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": content, "stop_reason": stop, "stop_sequence": nil, "usage": usage})
		return
	}
	st := startStream(w)
	st.event("message_start", map[string]any{"type": "message_start", "message": map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": 10, "output_tokens": 1}}})
	stop := "end_turn"
	if p.tool != "" {
		input, _ := json.Marshal(p.input)
		st.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": callID("toolu_"), "name": p.tool, "input": map[string]any{}}})
		st.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": string(input)}})
		stop = "tool_use"
	} else {
		st.event("content_block_start", map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
		s.chunks(r, p, func(t string) {
			st.event("content_block_delta", map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": t}})
		})
	}
	st.event("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	st.event("message_delta", map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": stop, "stop_sequence": nil}, "usage": map[string]any{"output_tokens": 5}})
	st.event("message_stop", map[string]any{"type": "message_stop"})
}

func (s *Server) responses(w http.ResponseWriter, r *http.Request, body map[string]any, p plan) {
	model, _ := body["model"].(string)
	id := callID("resp_")
	usage := map[string]any{"input_tokens": 10, "input_tokens_details": map[string]any{"cached_tokens": 0}, "output_tokens": 5, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 15}
	response := func(status string, output []any) map[string]any {
		return map[string]any{"id": id, "object": "response", "created_at": time.Now().Unix(), "status": status, "model": model, "output": output, "usage": usage}
	}
	var item map[string]any
	if p.tool != "" {
		input, _ := json.Marshal(p.input)
		item = map[string]any{"id": "fc_" + id, "type": "function_call", "status": "completed", "call_id": callID("call_"), "name": p.tool, "arguments": string(input)}
	}
	if !streamed(body) {
		if item == nil {
			item = map[string]any{"id": "msg_" + id, "type": "message", "status": "completed", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": p.text, "annotations": []any{}}}}
		}
		writeJSON(w, http.StatusOK, response("completed", []any{item}))
		return
	}
	st := startStream(w)
	seq := 0
	ev := func(typ string, data map[string]any) {
		data["type"], data["sequence_number"] = typ, seq
		seq++
		st.event(typ, data)
	}
	ev("response.created", map[string]any{"response": response("in_progress", []any{})})
	if item != nil {
		args, _ := item["arguments"].(string)
		ev("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"id": item["id"], "type": "function_call", "status": "in_progress", "call_id": item["call_id"], "name": item["name"], "arguments": ""}})
		ev("response.function_call_arguments.delta", map[string]any{"item_id": item["id"], "output_index": 0, "delta": args})
		ev("response.function_call_arguments.done", map[string]any{"item_id": item["id"], "output_index": 0, "arguments": args})
	} else {
		msgID := "msg_" + id
		ev("response.output_item.added", map[string]any{"output_index": 0, "item": map[string]any{"id": msgID, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}})
		ev("response.content_part.added", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}})
		var all strings.Builder
		s.chunks(r, p, func(t string) {
			all.WriteString(t)
			ev("response.output_text.delta", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "delta": t})
		})
		part := map[string]any{"type": "output_text", "text": all.String(), "annotations": []any{}}
		ev("response.output_text.done", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "text": all.String()})
		ev("response.content_part.done", map[string]any{"item_id": msgID, "output_index": 0, "content_index": 0, "part": part})
		item = map[string]any{"id": msgID, "type": "message", "status": "completed", "role": "assistant", "content": []any{part}}
	}
	ev("response.output_item.done", map[string]any{"output_index": 0, "item": item})
	ev("response.completed", map[string]any{"response": response("completed", []any{item})})
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, body map[string]any, p plan) {
	model, _ := body["model"].(string)
	id, created := callID("chatcmpl-"), time.Now().Unix()
	usage := map[string]any{"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15}
	var call map[string]any
	if p.tool != "" {
		input, _ := json.Marshal(p.input)
		call = map[string]any{"index": 0, "id": callID("call_"), "type": "function", "function": map[string]any{"name": p.tool, "arguments": string(input)}}
	}
	if !streamed(body) {
		msg, finish := map[string]any{"role": "assistant", "content": p.text}, "stop"
		if call != nil {
			msg, finish = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}, "tool_calls"
		}
		writeJSON(w, http.StatusOK, map[string]any{"id": id, "object": "chat.completion", "created": created, "model": model, "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": usage})
		return
	}
	st := startStream(w)
	chunk := func(choices []any, extra map[string]any) {
		data := map[string]any{"id": id, "object": "chat.completion.chunk", "created": created, "model": model, "choices": choices}
		maps.Copy(data, extra)
		st.event("", data)
	}
	finish := "stop"
	if call != nil {
		chunk([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{call}}, "finish_reason": nil}}, nil)
		finish = "tool_calls"
	} else {
		s.chunks(r, p, func(t string) {
			chunk([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": t}, "finish_reason": nil}}, nil)
		})
	}
	chunk([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, nil)
	chunk([]any{}, map[string]any{"usage": usage})
	_, _ = io.WriteString(w, "data: [DONE]\n\n")
	if st.f != nil {
		st.f.Flush()
	}
}

// streamed reports whether body asks for a streamed answer.
func streamed(body map[string]any) bool {
	stream, _ := body["stream"].(bool)
	return stream
}
