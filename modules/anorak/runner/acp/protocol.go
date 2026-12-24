// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package acp is the runner's engine for agents that speak the Agent Client Protocol (https://agentclientprotocol.com)
// over their standard input and output. Only what the runner uses is decoded, and loosely: agents differ in shape
// (config options or the older modes and models, URL mode ids, extra fields), so unknown fields are ignored.
package acp

import (
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"
)

// ProtocolVersion is the ACP version the engine speaks.
const ProtocolVersion = 1

// Methods the client sends.
const (
	MethodInitialize      = "initialize"
	MethodSessionNew      = "session/new"
	MethodSessionLoad     = "session/load"
	MethodSessionResume   = "session/resume"
	MethodSessionPrompt   = "session/prompt"
	MethodSessionCancel   = "session/cancel"
	MethodSessionClose    = "session/close"
	MethodSessionDelete   = "session/delete"
	MethodSetConfigOption = "session/set_config_option"
	MethodSetMode         = "session/set_mode"
	MethodSetModel        = "session/set_model"
)

// Notifications and requests the agent sends.
const (
	NotifySessionUpdate      = "session/update"
	RequestPermission        = "session/request_permission"
	UpdateMessageChunk       = "agent_message_chunk"
	UpdateThoughtChunk       = "agent_thought_chunk"
	UpdateToolCall           = "tool_call"
	UpdateToolCallUpdate     = "tool_call_update"
	UpdateUsage              = "usage_update"
	UpdateCurrentMode        = "current_mode_update"
	UpdateConfigOptions      = "config_option_update"
	UpdateSessionInfo        = "session_info_update"
	StopEndTurn              = "end_turn"
	StopMaxTokens            = "max_tokens"
	StopMaxTurnRequests      = "max_turn_requests"
	StopRefusal              = "refusal"
	StopCancelled            = "cancelled"
	ToolCompleted            = "completed"
	ToolFailed               = "failed"
	OptionAllowOnce          = "allow_once"
	OptionAllowAlways        = "allow_always"
	OptionRejectOnce         = "reject_once"
	OptionRejectAlways       = "reject_always"
	OutcomeSelected          = "selected"
	OutcomeCancelled         = "cancelled"
	CategoryModel            = "model"
	CategoryMode             = "mode"
	CategoryThoughtLevel     = "thought_level"
	errAuthRequired      int = -32000
)

// RPCError is a JSON-RPC error answer.
type RPCError = jsonrpc.Error

type Implementation struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitzero"`
	Version string `json:"version"`
}

type InitializeParams struct {
	ProtocolVersion    int                `json:"protocolVersion"`
	ClientCapabilities ClientCapabilities `json:"clientCapabilities"`
	ClientInfo         Implementation     `json:"clientInfo"`
}

// ClientCapabilities offer no file system and no terminal: the agent works in its folder itself.
type ClientCapabilities struct {
	FS       FSCapabilities `json:"fs"`
	Terminal bool           `json:"terminal"`
}

type FSCapabilities struct {
	ReadTextFile  bool `json:"readTextFile"`
	WriteTextFile bool `json:"writeTextFile"`
}

type InitializeResult struct {
	ProtocolVersion   int `json:"protocolVersion"`
	AgentCapabilities struct {
		LoadSession        bool `json:"loadSession"`
		PromptCapabilities struct {
			Image bool `json:"image"`
		} `json:"promptCapabilities"`
		SessionCapabilities struct { // each an object when the agent offers it
			Resume json.Value `json:"resume"`
			Close  json.Value `json:"close"`
			Delete json.Value `json:"delete"`
		} `json:"sessionCapabilities"`
	} `json:"agentCapabilities"`
	AgentInfo   *Implementation `json:"agentInfo"`
	AuthMethods []AuthMethod    `json:"authMethods"`
}

// AuthMethod is a way the agent signs a person in: one a terminal runs is its own program with Args, as the newer
// "terminal" type says it, or the older "terminal-auth" field of its _meta.
type AuthMethod struct {
	ID   string   `json:"id"`
	Type string   `json:"type"`
	Args []string `json:"args"`
	Meta struct {
		TerminalAuth *struct {
			Args []string `json:"args"`
		} `json:"terminal-auth"`
	} `json:"_meta"`
}

// TerminalArgs are the arguments of the agent's own program that sign a person in on a terminal, ok false when it names
// none.
func (m *AuthMethod) TerminalArgs() ([]string, bool) {
	switch {
	case m.Type == "terminal":
		return m.Args, true
	case m.Meta.TerminalAuth != nil:
		return m.Meta.TerminalAuth.Args, true
	}
	return nil, false
}

// CanResume reports whether the agent says it takes session/resume.
func (r *InitializeResult) CanResume() bool {
	return offered(r.AgentCapabilities.SessionCapabilities.Resume)
}

func offered(capability json.Value) bool { return len(capability) > 0 && capability[0] == '{' }

type SessionParams struct {
	SessionID  string `json:"sessionId,omitzero"` // load and resume
	Cwd        string `json:"cwd"`
	MCPServers []any  `json:"mcpServers"`
}

// MCPServer is a stdio MCP server the agent starts for the session.
type MCPServer struct {
	Name    string        `json:"name"`
	Command string        `json:"command"`
	Args    []string      `json:"args"`
	Env     []EnvVariable `json:"env"`
}

type EnvVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// SessionResult is what session/new, session/load and session/resume answer: the session's settings, as config
// options or as the older modes and models.
type SessionResult struct {
	SessionID     string         `json:"sessionId"`
	ConfigOptions []ConfigOption `json:"configOptions"`
	Modes         *struct {
		CurrentModeID  string `json:"currentModeId"`
		AvailableModes []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"availableModes"`
	} `json:"modes"`
	Models *struct {
		CurrentModelID  string `json:"currentModelId"`
		AvailableModels []struct {
			ModelID string `json:"modelId"`
			Name    string `json:"name"`
		} `json:"availableModels"`
	} `json:"models"`
}

// ConfigOption is a session setting the agent offers, such as its model, mode or thought level.
type ConfigOption struct {
	ID           string           `json:"id"`
	Name         string           `json:"name"`
	Category     string           `json:"category"`
	Type         string           `json:"type"`
	CurrentValue json.Value       `json:"currentValue"`
	Options      []ConfigOptValue `json:"options"`
}

// ConfigOptValue is a value a select option takes, or a group of them.
type ConfigOptValue struct {
	Value   string           `json:"value"`
	Name    string           `json:"name"`
	Group   string           `json:"group"`
	Options []ConfigOptValue `json:"options"`
}

// Values are the values the option takes, groups flattened.
func (o *ConfigOption) Values() []string {
	var out []string
	for _, c := range o.Choices() {
		out = append(out, c.Value)
	}
	return out
}

// Choices are the values the option takes with their names, groups flattened.
func (o *ConfigOption) Choices() []ConfigOptValue {
	var out []ConfigOptValue
	var walk func([]ConfigOptValue)
	walk = func(vs []ConfigOptValue) {
		for _, v := range vs {
			if v.Value != "" {
				out = append(out, ConfigOptValue{Value: v.Value, Name: v.Name})
			}
			walk(v.Options)
		}
	}
	walk(o.Options)
	return out
}

// optionIn is the config option of the category, or of the ID for an agent that gives no categories.
func optionIn(options []ConfigOption, category, id string) *ConfigOption {
	for i, o := range options {
		if o.Category == category || o.Category == "" && o.ID == id {
			return &options[i]
		}
	}
	return nil
}

// Current is the option's current value as a string, empty when it isn't one.
func (o *ConfigOption) Current() string {
	var s string
	if json.Unmarshal(o.CurrentValue, &s) != nil {
		return ""
	}
	return s
}

type SetConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

type SetModeParams struct {
	SessionID string `json:"sessionId"`
	ModeID    string `json:"modeId"`
}

type SetModelParams struct {
	SessionID string `json:"sessionId"`
	ModelID   string `json:"modelId"`
}

// ContentBlock is a piece of a prompt or of the agent's output.
type ContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitzero"`
	MimeType string `json:"mimeType,omitzero"`
	Data     string `json:"data,omitzero"`
	URI      string `json:"uri,omitzero"`
}

type PromptParams struct {
	SessionID string         `json:"sessionId"`
	Prompt    []ContentBlock `json:"prompt"`
}

type PromptResult struct {
	StopReason string `json:"stopReason"`
	Usage      *Usage `json:"usage"`
}

// Usage is a prompt's token counts, where the agent gives them.
type Usage struct {
	InputTokens       int64 `json:"inputTokens"`
	OutputTokens      int64 `json:"outputTokens"`
	CachedReadTokens  int64 `json:"cachedReadTokens"`
	CachedWriteTokens int64 `json:"cachedWriteTokens"`
}

// SessionRef names a session: session/cancel, session/close and session/delete take it.
type SessionRef struct {
	SessionID string `json:"sessionId"`
}

type SessionNotification struct {
	SessionID string        `json:"sessionId"`
	Update    SessionUpdate `json:"update"`
}

// SessionUpdate is one session/update; which fields it has depends on its kind.
type SessionUpdate struct {
	SessionUpdate string         `json:"sessionUpdate"`
	Content       json.Value     `json:"content"` // a block for chunks, a list for tool calls
	ToolCallID    string         `json:"toolCallId"`
	Title         string         `json:"title"`
	Kind          string         `json:"kind"`
	Status        string         `json:"status"`
	RawInput      json.Value     `json:"rawInput"`
	RawOutput     json.Value     `json:"rawOutput"`
	Meta          json.Value     `json:"_meta"`
	Used          int64          `json:"used"` // usage_update: tokens in the context
	Size          int64          `json:"size"` // and the context window
	CurrentModeID string         `json:"currentModeId"`
	ConfigOptions []ConfigOption `json:"configOptions"`
}

// ToolCallContent is a piece of a tool call's content.
type ToolCallContent struct {
	Type    string        `json:"type"` // content, diff or terminal
	Content *ContentBlock `json:"content"`
	Path    string        `json:"path"`
	NewText string        `json:"newText"`
}

type PermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  SessionUpdate      `json:"toolCall"`
	Options   []PermissionOption `json:"options"`
}

type PermissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type PermissionResult struct {
	Outcome PermissionOutcome `json:"outcome"`
}

type PermissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitzero"`
}
