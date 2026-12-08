// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"time"

	"gitea.dev/modules/json"
)

// ExtensionMCPPrograms is a host that runs MCP jobs: it starts a pipeline repository's program MCP server as a
// person's OS user and calls one of its tools.
const ExtensionMCPPrograms = ExtensionCapabilityPrefix + "node-mcp-stdio"

// ExtensionNodeMCPPrograms is a host that also takes MCP jobs of op list, and starts a node's program MCP servers in its
// node turns, offering their tools as the snapshot describes them (NodeMCPProgram).
const ExtensionNodeMCPPrograms = ExtensionCapabilityPrefix + "node-mcp-program-tools"

// MCPJobOp is what an MCP job does with the program it starts.
type MCPJobOp string

const (
	MCPOpCall MCPJobOp = ""     // call Tool once
	MCPOpList MCPJobOp = "list" // list the tools, Tools or all of them
)

// MCPJob asks a host to start a program MCP server as Person and call Tool once. The host fetches the program's
// environment just before it starts it (MCPEnvRequest), so no secret is in the job; it lists the server's tools,
// tells the server about Tool (MCPReady), and calls it only when the server says go. Every call names ClaimGen, and
// the program ends by ExpiresAt whatever happens.
type MCPJob struct {
	ID       int64    `json:"id"`
	ClaimGen int64    `json:"claim_gen"`
	Repo     int64    `json:"repo"`   // the code repo whose agent host runs it
	Person   int64    `json:"person"` // the node's Run as person, whose OS user runs the program
	Server   string   `json:"server"` // its file's name, mcp/<server>.yaml
	Command  string   `json:"command"`
	Args     []string `json:"args,omitzero"`
	EnvNames []string `json:"env_names,omitzero"` // what MCPEnvResponse sets, without the values
	Tool     string   `json:"tool"`
	Op       MCPJobOp `json:"op,omitzero"`
	Tools    []string `json:"tools,omitzero"` // op list: the bare names wanted, all when empty
	// ExpiresAt is when the claim ends: the host stops the program by then.
	ExpiresAt time.Time `json:"expires_at"`
}

// MCP jobs' bounds, as for an MCP server Anorak calls over HTTP.
const (
	MCPStartTimeout = 30 * time.Second
	MCPListTimeout  = 20 * time.Second
	MCPCallTimeout  = 2 * time.Minute
	MCPAnswerCap    = 4 * 1024 * 1024 // an answer's line, and a result as sent
	MCPMaxTools     = 1000
	MCPStderrTail   = 4 * 1024
)

// MCPClaimRequest names the claim of an MCP job a host's call is for.
type MCPClaimRequest struct {
	ClaimGen int64 `json:"claim_gen"`
}

// MCPEnvResponse is the program's environment, its secrets filled in: the host keeps it in memory only, hands it to
// the program and hides Secrets, the values it filled in, in everything it sends back.
type MCPEnvResponse struct {
	Env     map[string]string `json:"env"`
	Secrets []string          `json:"secrets,omitzero"`
}

// MCPToolInfo is what the server checks a call against: the tool's input schema and whether it says it only reads.
type MCPToolInfo struct {
	InputSchema json.Value `json:"input_schema"`
	ReadOnly    bool       `json:"read_only,omitzero"`
}

// MCPReady tells the server the program started and lists the job's tool, or not (Tool nil); for op list, Tools are
// the program's tools as MCP lists them (Tool objects), the ones the job wants or all, which ends the job.
type MCPReady struct {
	ClaimGen int64        `json:"claim_gen"`
	Tool     *MCPToolInfo `json:"tool"`
	Tools    json.Value   `json:"tools,omitzero"`
}

// MCPGo is the server's answer to MCPReady: call the tool with Arguments, or don't.
type MCPGo struct {
	Go        bool       `json:"go"`
	Arguments json.Value `json:"arguments,omitzero"`
}

// MCPResult is a host's end of an MCP job: the call's result as the server sent it (an MCP CallToolResult), or why
// there is none. Busy gives back a job the host had no room for. Stderr is the end of the program's standard error,
// for a failure. All of it with the environment's values hidden.
type MCPResult struct {
	ClaimGen int64      `json:"claim_gen"`
	Result   json.Value `json:"result,omitzero"`
	Error    string     `json:"error,omitzero"`
	Stderr   string     `json:"stderr,omitzero"`
	Busy     bool       `json:"busy,omitzero"`
}
