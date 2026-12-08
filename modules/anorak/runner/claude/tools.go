// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// toolServerName is the MCP server, run in the runner, that offers the runner's tools to the CLI. The CLI sends it
// JSON-RPC over the control protocol, as it does the Agent SDKs' in-process servers.
const toolServerName = "anorak"

// toolServerConfig is the --mcp-config that names the server.
const toolServerConfig = `{"mcpServers":{"` + toolServerName + `":{"type":"sdk","name":"` + toolServerName + `"}}}`

// toolName is what the CLI calls a tool of the server.
func toolName(name string) string { return "mcp__" + toolServerName + "__" + name }

type toolServer struct {
	tools []runner.Tool
	calls *callIDs
}

// callIDs are the tool_use_ids the PreToolUse gate saw for the runner's tools, by tool and input, for a CLI whose MCP
// call doesn't carry its own.
type callIDs struct {
	mu  sync.Mutex
	ids map[string][]string
}

// maxCallIDs bounds the IDs kept per tool and input, as a call the gate let through may never reach the server.
const maxCallIDs = 8

func callKey(name string, input json.Value) string {
	var v any
	if json.Unmarshal(input, &v) != nil {
		return name
	}
	b, err := json.MarshalDeterministic(v)
	if err != nil {
		return name
	}
	return name + "\x00" + string(b)
}

func (c *callIDs) push(name string, input json.Value, id string) {
	if c == nil || id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ids == nil {
		c.ids = map[string][]string{}
	}
	k := callKey(name, input)
	c.ids[k] = append(c.ids[k], id)
	if n := len(c.ids[k]); n > maxCallIDs {
		c.ids[k] = c.ids[k][n-maxCallIDs:]
	}
}

func (c *callIDs) pop(name string, input json.Value) string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	k := callKey(name, input)
	ids := c.ids[k]
	if len(ids) == 0 {
		return ""
	}
	if len(ids) == 1 {
		delete(c.ids, k)
	} else {
		c.ids[k] = ids[1:]
	}
	return ids[0]
}

type rpcRequest struct {
	ID     json.Value `json:"id,omitzero"`
	Method string     `json:"method"`
	Params json.Value `json:"params,omitzero"`
}

type rpcResponse struct {
	JSONRPC string     `json:"jsonrpc"`
	ID      json.Value `json:"id,omitzero"`
	Result  any        `json:"result,omitzero"`
	Error   *rpcError  `json:"error,omitzero"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcInitialized struct {
	ProtocolVersion string              `json:"protocolVersion"`
	Capabilities    map[string]struct{} `json:"capabilities"`
	ServerInfo      rpcServerInfo       `json:"serverInfo"`
}

type rpcServerInfo struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

type rpcTool struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	InputSchema json.Value `json:"inputSchema"`
}

type toolResult struct {
	Content []textContent `json:"content"`
	IsError bool          `json:"isError,omitzero"`
}

type textContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (srv *toolServer) handle(ctx context.Context, req *MCPMessage) (json.Value, error) {
	if req.ServerName != toolServerName {
		return nil, fmt.Errorf("no MCP server %q runs here", req.ServerName)
	}
	var m rpcRequest
	if err := json.Unmarshal(req.Message, &m); err != nil {
		return nil, err
	}
	resp := rpcResponse{JSONRPC: "2.0", ID: m.ID}
	switch {
	case m.Method == "initialize":
		resp.Result = &rpcInitialized{ProtocolVersion: "2024-11-05", Capabilities: map[string]struct{}{"tools": {}}, ServerInfo: rpcServerInfo{Name: toolServerName, Version: "1"}}
	case m.Method == "tools/list":
		list := make([]rpcTool, 0, len(srv.tools))
		for _, t := range srv.tools {
			list = append(list, rpcTool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema})
		}
		resp.Result = map[string]any{"tools": list}
	case m.Method == "tools/call":
		resp.Result = srv.call(ctx, m.Params)
	case len(m.ID) == 0:
		resp.Result = struct{}{} // a notification, which the control protocol still answers
	default:
		resp.Error = &rpcError{Code: -32601, Message: "method not found: " + m.Method}
	}
	return json.Marshal(&resp)
}

func (srv *toolServer) call(ctx context.Context, params json.Value) *toolResult {
	failed := func(text string) *toolResult {
		return &toolResult{Content: []textContent{{Type: "text", Text: text}}, IsError: true}
	}
	var p struct {
		Name      string     `json:"name"`
		Arguments json.Value `json:"arguments"`
		Meta      struct {
			ToolUseID string `json:"claudecode/toolUseId"`
		} `json:"_meta"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return failed("the call's parameters: " + err.Error())
	}
	i := slices.IndexFunc(srv.tools, func(t runner.Tool) bool { return t.Name == p.Name })
	if i < 0 {
		return failed("no such tool: " + p.Name)
	}
	if len(p.Arguments) == 0 {
		p.Arguments = json.Value(`{}`)
	}
	id := srv.calls.pop(toolName(p.Name), p.Arguments) // taken either way, so it can't answer a later call
	text, err := srv.tools[i].Call(runner.WithCallID(ctx, cmp.Or(p.Meta.ToolUseID, id)), p.Arguments)
	if err != nil {
		return failed(err.Error())
	}
	return &toolResult{Content: []textContent{{Type: "text", Text: text}}}
}
