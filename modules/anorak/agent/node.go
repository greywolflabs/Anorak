// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gitea.dev/modules/json"
)

// Agent nodes of a pipeline: the built-in runner starts a node
// turn on the run's commit, which reads with the node's tools, changes nothing, and answers with one node.completed
// holding the outputs the node declares.

// PhaseNode is a node turn's mode. Only the built-in runner starts one, never a person's command.
const PhaseNode Phase = "node"

// ExtensionNodeTurns is a host that runs node turns; the server dispatches them to no other.
const ExtensionNodeTurns = ExtensionCapabilityPrefix + "node-turns"

// ExtensionPromptNodes is a host that runs node turns with no workspace, for prompt nodes
//. An older host would clone and offer its read tools, so the
// server dispatches them to no other.
const ExtensionPromptNodes = ExtensionCapabilityPrefix + "prompt-nodes"

// PipelineNodeTools are the Anorak tools a node may list that read the run's pipelines, which the host's pipeline tools
// serve.
var PipelineNodeTools = []string{"list_pipelines", "read_pipeline", "list_pipeline_runs", "read_pipeline_run"}

// NodeTools are the Anorak tools a node may list in its tools, as pipeline.NodeTools lists them for the validator: the
// pipeline reads, then the tool set's, which the lease describes in NodeTools and the server runs. The workspace's read
// tools and submit_outputs come with every node turn.
var NodeTools = append(slices.Clone(PipelineNodeTools),
	"read_issue", "read_pull_request", "read_diff",
	"comment_on_pull_request", "comment_on_issue", "merge_pull_request", "add_label", "open_issue", "open_pull_request", "push",
	"post_pull_review", "reply_to_review_comment",
)

// NodeToolsBeforeToolSet are the tool set's names an agent host without ExtensionNodeToolSet offers a node: it offers
// only the names its own build knows.
var NodeToolsBeforeToolSet = []string{
	"read_issue", "read_pull_request", "read_diff",
	"comment_on_pull_request", "comment_on_issue", "merge_pull_request", "add_label", "open_issue", "open_pull_request", "push",
}

// ExtensionNodeToolSet is a host that offers a node every tool of the set the lease describes for it, whether or not
// its build knows the name; the server dispatches a node listing one outside NodeToolsBeforeToolSet to no other.
const ExtensionNodeToolSet = ExtensionCapabilityPrefix + "node-tool-set"

// NodeToolSpec is a tool of the Anorak tool set that a node turn's node lists, as the server describes it: the host
// offers it to the engine and sends each call to the server, which runs it as the node's person.
type NodeToolSpec struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	InputSchema json.Value `json:"input_schema"`
	Write       bool       `json:"write,omitzero"`
}

// ExtensionNodeMCPTools is a host that offers a node's MCP tools, server.tool, under their engine names; the server
// dispatches a node listing one to no other.
const ExtensionNodeMCPTools = ExtensionCapabilityPrefix + "node-mcp-tools"

// NodeMCPTool is an MCP tool a node lists, as its server described it when the node started
//: the turn offers and calls it as this, whatever the server
// says later.
type NodeMCPTool struct {
	Name        string          `json:"name"` // server.tool
	Description string          `json:"description,omitzero"`
	InputSchema json.Value      `json:"input_schema"`
	Write       bool            `json:"write,omitzero"`
	Program     *NodeMCPProgram `json:"program,omitzero"` // set when its server is a program the host starts
}

// NodeMCPProgram is a program MCP server as the run's CI commit has it, for a host with ExtensionNodeMCPPrograms to
// start in the node's turn: it fetches the environment's values when it starts it (NodeMCPEnv).
type NodeMCPProgram struct {
	Command  string   `json:"command"`
	Args     []string `json:"args,omitzero"`
	EnvNames []string `json:"env_names,omitzero"`
	Digest   string   `json:"digest"`
}

// MaxNodeMCPBytes caps a node turn with MCP tools as stored: JSON in a TEXT column, 64 KiB on MySQL.
const MaxNodeMCPBytes = 48 * 1024

var mcpToolRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*\.[A-Za-z0-9_-]+$`)

// IsNodeMCPTool reports whether a node's tool names an MCP tool, server.tool, rather than an Anorak tool.
func IsNodeMCPTool(name string) bool { return mcpToolRe.MatchString(name) }

// NodeMCPEngineName is the name the engine knows a node's MCP tool by: server__tool, as no tool name holds a dot.
func NodeMCPEngineName(name string) string { return strings.Replace(name, ".", "__", 1) }

// MaxNodeToolKey is the longest key a node tool call takes.
const MaxNodeToolKey = 64

// NodeToolCall is one call of a node's Anorak tool. Key names the call: every retry of it sends the same, so the server
// writes once.
type NodeToolCall struct {
	Key   string     `json:"key,omitzero"`
	Input json.Value `json:"input"`
	// Step is how the host calls a program server's tool, which it runs itself: start asks whether it may (Go), with
	// LiveWrite when the running program calls the tool a write; finish brings what the program answered, Result (an
	// MCP CallToolResult) or Error with Stderr, its secrets hidden, and the key only for a write.
	Step      NodeToolStep `json:"step,omitzero"`
	LiveWrite bool         `json:"live_write,omitzero"`
	Result    json.Value   `json:"result,omitzero"`
	Error     string       `json:"error,omitzero"`
	Stderr    string       `json:"stderr,omitzero"`
}

type NodeToolStep string

const (
	NodeToolStart  NodeToolStep = "start"
	NodeToolFinish NodeToolStep = "finish"
)

// NodeToolAnswer is a node tool call's answer: the tool's outputs, or why the node's person may not make the call, which
// the model reads as the tool's error.
type NodeToolAnswer struct {
	Outputs map[string]string `json:"outputs,omitzero"`
	Refused string            `json:"refused,omitzero"`
	Go      bool              `json:"go,omitzero"`    // start: call the program's tool now
	Write   bool              `json:"write,omitzero"` // start: as a write, reserved under the key, which finish brings
}

type NodeOutputType string

const (
	OutputText    NodeOutputType = "text"
	OutputNumber  NodeOutputType = "number"
	OutputBoolean NodeOutputType = "boolean"
	OutputList    NodeOutputType = "list" // of texts
)

func (t NodeOutputType) Valid() bool {
	return t == OutputText || t == OutputNumber || t == OutputBoolean || t == OutputList
}

func (t NodeOutputType) schema() string {
	switch t {
	case OutputNumber:
		return `{"type":"number"}`
	case OutputBoolean:
		return `{"type":"boolean"}`
	case OutputList:
		return `{"type":"array","items":{"type":"string"}}`
	}
	return `{"type":"string"}`
}

// NodeOutput is one output a node declares, as `name: type` in its outputs.
type NodeOutput struct {
	Name string         `json:"name"`
	Type NodeOutputType `json:"type"`
}

const (
	MaxNodeOutputs     = 20
	MaxNodeTurns       = 200
	MaxNodeOutputBytes = 64 * 1024 // all outputs together, as JSON
)

var commitRe = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

var outputNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,63}$`) // an expression's outputs.<name>

var pullRefRe = regexp.MustCompile(`^refs/pull/[1-9][0-9]{0,9}/head$`)

// ValidPullRef reports whether ref is a pull request's head, the only ref a node turn fetches beside branches and tags.
func ValidPullRef(ref string) bool { return pullRefRe.MatchString(ref) }

// NodeTurn is what a node turn may do and must answer: its Anorak tools, its outputs, and how many tool calls it makes
// at most; and where it runs: the pipeline run's commit, and for a pull request's run its head ref, which holds the
// commit when no branch or tag does. A prompt node's turn has no workspace: no copy of the code, and no tool but
// submit_outputs.
type NodeTurn struct {
	Tools       []string      `json:"tools,omitzero"`
	MCPTools    []NodeMCPTool `json:"mcp_tools,omitzero"` // the listed MCP tools, as their servers described them
	Outputs     []NodeOutput  `json:"outputs"`
	MaxTurns    int           `json:"max_turns"`
	Commit      string        `json:"commit"`
	PullRef     string        `json:"pull_ref,omitzero"`
	NoWorkspace bool          `json:"no_workspace,omitzero"`
}

// NodeOrigin is the pipeline run and job a node task runs for, or, with only Pull, the pull request whose reviews a
// task holds, or, with only Fix, the suggested change Fix with an agent hands to the task, or, with only Publish, the
// attempt Before each push checks with the task.
type NodeOrigin struct {
	RunID    int64          `json:"run_id,omitzero"`
	JobID    int64          `json:"job_id,omitzero"`
	Unlisted bool           `json:"unlisted,omitzero"` // kept out of the repo's task lists: a prompt node's task without chat: true
	Pull     *PullOrigin    `json:"pull,omitzero"`
	Fix      *FixOrigin     `json:"fix,omitzero"`
	Publish  *PublishOrigin `json:"publish,omitzero"`
}

// PublishOrigin is the branch and the attempt of Before each push a task checks and may add commits to.
type PublishOrigin struct {
	Ref     string `json:"ref"`
	Attempt string `json:"attempt"`
}

// FixOrigin is the review comment whose suggested change a fix task makes, and its pull request.
type FixOrigin struct {
	PullID    int64 `json:"pull_id"`
	CommentID int64 `json:"comment_id"`
}

// PullOrigin is the pull request a task holds the reviews of, by its ID and its number.
type PullOrigin struct {
	ID    int64 `json:"id"`
	Index int64 `json:"index"`
}

// Check reports whether a pull request's or a fix's origin names it and nothing else; a node's is taken as it is.
func (o *NodeOrigin) Check() error {
	switch {
	case o.Pull == nil && o.Fix == nil && o.Publish == nil,
		o.Pull != nil && o.Pull.ID > 0 && o.Pull.Index > 0 && *o == (NodeOrigin{Pull: o.Pull}),
		o.Fix != nil && o.Fix.PullID > 0 && o.Fix.CommentID > 0 && *o == (NodeOrigin{Fix: o.Fix}),
		o.Publish != nil && strings.HasPrefix(o.Publish.Ref, "refs/heads/") && o.Publish.Attempt != "" && len(o.Publish.Attempt) <= 32 && *o == (NodeOrigin{Publish: o.Publish}):
		return nil
	}
	return errors.New("an origin is a pipeline run and job, a pull request, a fix or a publish attempt, only one")
}

// Check reports whether the node turn has the contract's form.
func (n *NodeTurn) Check() error {
	if !commitRe.MatchString(n.Commit) || n.PullRef != "" && !ValidPullRef(n.PullRef) {
		return errors.New("a node turn runs on a commit, and fetches only a pull request's head besides")
	}
	if n.MaxTurns < 1 || n.MaxTurns > MaxNodeTurns {
		return fmt.Errorf("a node turn takes 1 to %d turns", MaxNodeTurns)
	}
	if len(n.Outputs) == 0 || len(n.Outputs) > MaxNodeOutputs {
		return fmt.Errorf("a node turn returns 1 to %d outputs", MaxNodeOutputs)
	}
	seen := map[string]bool{}
	for _, o := range n.Outputs {
		if !outputNameRe.MatchString(o.Name) || seen[o.Name] || !o.Type.Valid() {
			return fmt.Errorf("output %q needs a unique name and a type of text, number, boolean or list", o.Name)
		}
		seen[o.Name] = true
	}
	if n.NoWorkspace && len(n.Tools) > 0 {
		return errors.New("a node turn with no workspace has no tools")
	}
	for _, t := range n.Tools {
		if !slices.Contains(NodeTools, t) && !IsNodeMCPTool(t) {
			return fmt.Errorf("a node can't use the tool %q", t)
		}
	}
	for i, t := range n.MCPTools {
		if !IsNodeMCPTool(t.Name) || !slices.Contains(n.Tools, t.Name) || slices.ContainsFunc(n.MCPTools[:i], func(o NodeMCPTool) bool { return o.Name == t.Name }) || !json.Valid(t.InputSchema) ||
			t.Program != nil && (t.Program.Command == "" || t.Program.Digest == "") {
			return fmt.Errorf("the MCP tool %q isn't one the node lists, once, with an input schema", t.Name)
		}
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	if len(n.MCPTools) > 0 && len(b) > MaxNodeMCPBytes { // as stored, escapes and all
		return fmt.Errorf("the MCP tools' descriptions and input schemas come to over %d KiB together: list fewer", MaxNodeMCPBytes/1024)
	}
	return nil
}

// OutputSchema is the JSON Schema of submit_outputs' input: every declared output, of its type, and nothing else.
func (n *NodeTurn) OutputSchema() json.Value {
	props, required := "", ""
	for i, o := range n.Outputs {
		name, _ := json.Marshal(o.Name)
		if i > 0 {
			props, required = props+",", required+","
		}
		props += string(name) + ":" + o.Type.schema()
		required += string(name)
	}
	return json.Value(`{"type":"object","properties":{` + props + `},"required":[` + required + `],"additionalProperties":false}`)
}

// CheckOutputs reports whether out holds every declared output, of its type, and nothing else.
func (n *NodeTurn) CheckOutputs(out map[string]json.Value) error {
	if len(out) != len(n.Outputs) {
		return errors.New("give every declared output, and only those")
	}
	size := 0
	for _, o := range n.Outputs {
		raw, ok := out[o.Name]
		if !ok {
			return fmt.Errorf("the output %q is missing", o.Name)
		}
		size += len(o.Name) + len(raw)
		var v any
		if json.Unmarshal(raw, &v) != nil || !outputOfType(v, o.Type) {
			return fmt.Errorf("the output %q must be a %s", o.Name, o.Type)
		}
	}
	if size > MaxNodeOutputBytes {
		return errors.New("the outputs are over 64 KiB")
	}
	return nil
}

func outputOfType(v any, t NodeOutputType) bool {
	switch t {
	case OutputText:
		_, ok := v.(string)
		return ok
	case OutputNumber:
		_, ok := v.(float64)
		return ok
	case OutputBoolean:
		_, ok := v.(bool)
		return ok
	case OutputList:
		list, ok := v.([]any)
		return ok && !slices.ContainsFunc(list, func(e any) bool { _, s := e.(string); return !s })
	}
	return false
}

// NodeCompleted is a node turn's answer: its outputs by name.
type NodeCompleted struct {
	Outputs map[string]json.Value `json:"outputs"`
}
