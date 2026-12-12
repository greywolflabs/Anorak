// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package modelfake

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func post(t *testing.T, s *Server, path string, body any, header map[string]string) (int, string) {
	b, _ := json.Marshal(body)
	r, _ := http.NewRequest(http.MethodPost, s.URL+path, bytes.NewReader(b))
	r.Header.Set("Authorization", "Bearer key")
	for k, v := range header {
		r.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(out)
}

func TestScript(t *testing.T) {
	s := New("key")
	defer s.Close()
	bash := map[string]any{"name": "Bash", "input_schema": map[string]any{"type": "object", "required": []any{"command"}, "properties": map[string]any{"command": map[string]any{"type": "string"}}}}
	execCmd := map[string]any{"type": "function", "name": "exec_command", "parameters": map[string]any{"required": []any{"cmd"}, "properties": map[string]any{
		"cmd": map[string]any{"type": "string"}, "sandbox_permissions": map[string]any{"type": "string", "enum": []any{"use_default", "require_escalated"}}, "justification": map[string]any{"type": "string"},
	}}}
	shell := map[string]any{"type": "function", "function": map[string]any{"name": "shell", "parameters": map[string]any{"required": []any{"command", "workdir"}, "properties": map[string]any{"command": map[string]any{"type": "array"}, "workdir": map[string]any{"type": "string"}}}}}
	execute := map[string]any{"type": "function", "function": map[string]any{"name": "execute", "parameters": map[string]any{}}}
	submit := map[string]any{"name": "mcp__anorak__submit_outputs", "input_schema": map[string]any{}}
	user := func(text string) map[string]any {
		return map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "Anorak says\n" + text}}}
	}
	result := map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "x", "content": "ok"}}}

	// Claude: two shell calls, then an answer; a later message starts over
	_, out := post(t, s, "/v1/messages", map[string]any{"stream": true, "tools": []any{bash}, "messages": []any{user("probe:run-two")}}, nil)
	assert.Contains(t, out, `"name":"Bash"`)
	assert.Contains(t, out, `touch modelfake-1.txt`)
	_, out = post(t, s, "/v1/messages", map[string]any{"stream": true, "tools": []any{bash}, "messages": []any{user("probe:run-two"), map[string]any{"role": "assistant"}, result}}, nil)
	assert.Contains(t, out, `touch modelfake-2.txt`)
	_, out = post(t, s, "/v1/messages", map[string]any{"stream": true, "tools": []any{bash}, "messages": []any{user("probe:run-two"), result, result}}, nil)
	assert.Contains(t, out, "done after 2 tool results")
	_, out = post(t, s, "/v1/messages", map[string]any{"stream": true, "tools": []any{bash}, "messages": []any{user("probe:run-two"), result, result, user("say hi")}}, nil)
	assert.Contains(t, out, "done after 2 tool results") // a message without a probe word goes on with the last one
	_, out = post(t, s, "/v1/messages", map[string]any{"stream": true, "tools": []any{bash}, "messages": []any{user("probe:slow"), user("probe:hello")}}, nil)
	assert.Contains(t, out, "modelfake: hello.")
	_, out = post(t, s, "/v1/messages", map[string]any{"tools": []any{bash, submit}, "messages": []any{user(`probe:node {"answer":"ok"}`)}}, nil)
	assert.Contains(t, out, `"stop_reason":"tool_use"`)
	assert.Contains(t, out, `"input":{"answer":"ok"}`)

	// Codex: the Responses shape, with function_call_output as results
	input := []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "input_text", "text": "probe:run-two"}}}}
	_, out = post(t, s, "/v1/responses", map[string]any{"stream": true, "tools": []any{execCmd}, "input": input}, nil)
	assert.Contains(t, out, `"name":"exec_command"`)
	assert.Contains(t, out, `\"cmd\":\"touch modelfake-1.txt\"`)
	assert.Contains(t, out, `\"sandbox_permissions\":\"require_escalated\"`)
	_, out = post(t, s, "/v1/responses", map[string]any{"stream": true, "tools": []any{execCmd}, "input": append(input, map[string]any{"type": "function_call"}, map[string]any{"type": "function_call_output"})}, nil)
	assert.Contains(t, out, `modelfake-2.txt`)
	assert.Contains(t, out, "response.completed")

	// OpenCode: chat tool_calls, an argv command and other required fields, and nodes through execute
	chat := []any{map[string]any{"role": "user", "content": "probe:run-two"}}
	_, out = post(t, s, "/v1/chat/completions", map[string]any{"stream": true, "tools": []any{shell}, "messages": chat}, nil)
	assert.Contains(t, out, `"finish_reason":"tool_calls"`)
	assert.Contains(t, out, `[\"bash\",\"-lc\",\"touch modelfake-1.txt\"]`)
	assert.Contains(t, out, `\"workdir\":\"modelfake\"`)
	assert.True(t, strings.HasSuffix(out, "data: [DONE]\n\n"))
	_, out = post(t, s, "/v1/chat/completions", map[string]any{"stream": true, "messages": chat}, nil)
	assert.Contains(t, out, "no shell tool offered") // OpenCode's title request
	_, out = post(t, s, "/v1/chat/completions", map[string]any{"tools": []any{shell, execute}, "messages": []any{map[string]any{"role": "user", "content": `probe:node {"answer":"ok"}`}}}, nil)
	var completion struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &completion))
	call := completion.Choices[0].Message.ToolCalls[0].Function
	assert.Equal(t, "execute", call.Name)
	assert.JSONEq(t, `{"code":"return await tools.anorak[\"submit_outputs\"]({\"answer\":\"ok\"})"}`, call.Arguments)

	// probe:slow streams its lines apart
	s.Lines, s.Delay = 3, 10*time.Millisecond
	start := time.Now()
	_, out = post(t, s, "/v1/chat/completions", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "probe:slow"}}}, nil)
	assert.Contains(t, out, "line 3 of 3")
	assert.GreaterOrEqual(t, time.Since(start), 30*time.Millisecond)
}

func TestKeysAndModels(t *testing.T) {
	s := New("key")
	defer s.Close()
	status, _ := post(t, s, "/v1/messages", map[string]any{}, map[string]string{"Authorization": "Bearer other"})
	assert.Equal(t, http.StatusUnauthorized, status)
	status, out := post(t, s, "/v1/chat/completions", map[string]any{"messages": []any{}}, nil)
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, out, `"object":"chat.completion"`)
	post(t, s, "/v1/messages", map[string]any{}, map[string]string{"Cookie": "a=b", "X-Note": "sk-ant-oat01-secret", "Chatgpt-Account-Id": "x"})

	r, _ := http.NewRequest(http.MethodGet, s.URL+"/v1/models", nil)
	r.Header.Set("X-Api-Key", "key")
	r.Header.Set("Anthropic-Version", "2023-06-01")
	res, err := http.DefaultClient.Do(r)
	require.NoError(t, err)
	b, _ := io.ReadAll(res.Body)
	res.Body.Close()
	assert.Contains(t, string(b), `"has_more":false`)
	r, _ = http.NewRequest(http.MethodGet, s.URL+"/v1/models/"+Model, nil)
	r.Header.Set("Authorization", "Bearer key")
	res, err = http.DefaultClient.Do(r)
	require.NoError(t, err)
	b, _ = io.ReadAll(res.Body)
	res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	assert.JSONEq(t, `{"id":"modelfake","object":"model","created":1767225600,"owned_by":"modelfake"}`, string(b))

	reqs := s.Requests()
	require.Len(t, reqs, 5)
	assert.Equal(t, []string{"Authorization"}, reqs[0].Foreign)
	assert.Empty(t, reqs[1].Foreign)
	assert.Equal(t, []string{"Chatgpt-Account-Id", "Cookie", "X-Note"}, reqs[2].Foreign)
	assert.Empty(t, reqs[3].Foreign)
	assert.NotContains(t, strings.Join(reqs[2].Headers, ","), "secret")
}
