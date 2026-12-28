// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package claude speaks the stream-json protocol of the Claude Code CLI (`claude -p --input-format stream-json
// --output-format stream-json`), the one Anthropic's Agent SDKs use: one JSON object per line each way, user messages
// in, the session's messages out, and control requests both ways, correlated by request ID.
package claude

import "gitea.dev/modules/json"

// Message types and subtypes the CLI writes.
const (
	TypeSystem        = "system"
	TypeAssistant     = "assistant"
	TypeUser          = "user"
	TypeStreamEvent   = "stream_event"
	TypeResult        = "result"
	TypeRateLimit     = "rate_limit_event"
	SubtypeInit       = "init"
	SubtypeTaskStart  = "task_started"
	SubtypeTaskNotify = "task_notification"
	SubtypeCompacted  = "compact_boundary"
	ResultSuccess     = "success"
	ResultErrorDuring = "error_during_execution" // also what an interrupted turn ends with
)

// Message is one line the CLI writes that isn't a control message. Raw is the whole line, which the typed
// accessors decode.
type Message struct {
	Type      string
	Subtype   string
	SessionID string
	Raw       json.Value
}

// SystemInit is the system message that opens each turn.
type SystemInit struct {
	SessionID      string   `json:"session_id"`
	Model          string   `json:"model"`
	Tools          []string `json:"tools"`
	PermissionMode string   `json:"permissionMode"`
	Version        string   `json:"claude_code_version"`
	Cwd            string   `json:"cwd"`
	MCPServers     []struct {
		Name   string `json:"name"`
		Status string `json:"status"` // connected, needs-auth, failed, pending, ...
		Source string `json:"source"` // user, project, local, plugin, claudeai, ...
	} `json:"mcp_servers"`
	Plugins []struct {
		Name string `json:"name"`
		Path string `json:"path"` // "builtin" for the CLI's own
	} `json:"plugins"`
}

// ContextUsage is what the runner reads of the CLI's answer to get_context_usage: the instruction files in the
// session's context and the skills it has at hand.
type ContextUsage struct {
	MemoryFiles []struct {
		Path string `json:"path"`
		Type string `json:"type"` // User, Project, Local or Managed
	} `json:"memoryFiles"`
	Skills struct {
		SkillFrontmatter []struct {
			Name   string `json:"name"`
			Source string `json:"source"` // userSettings, projectSettings, plugin, policySettings, ...
			Path   string `json:"path"`
		} `json:"skillFrontmatter"`
	} `json:"skills"`
}

// ContentBlock is one block of an assistant or user message.
type ContentBlock struct {
	Type      string     `json:"type"` // text, thinking, tool_use or tool_result
	Text      string     `json:"text,omitempty"`
	Thinking  string     `json:"thinking,omitempty"`
	ID        string     `json:"id,omitempty"` // tool_use
	Name      string     `json:"name,omitempty"`
	Input     json.Value `json:"input,omitzero"`
	ToolUseID string     `json:"tool_use_id,omitempty"` // tool_result
	Content   json.Value `json:"content,omitzero"`      // tool_result: a string or blocks
	IsError   bool       `json:"is_error,omitzero"`
}

// Usage is what a message or a result used.
type Usage struct {
	InputTokens              int64         `json:"input_tokens"`
	OutputTokens             int64         `json:"output_tokens"`
	CacheCreationInputTokens int64         `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64         `json:"cache_read_input_tokens"`
	CacheCreation            CacheCreation `json:"cache_creation"`
}

// CacheCreation splits a request's cache writes by how long they live without a read.
type CacheCreation struct {
	Ephemeral5m int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1h int64 `json:"ephemeral_1h_input_tokens"`
}

// AssistantMessage is a whole message of the model's. With partial messages on, its text has streamed before it.
type AssistantMessage struct {
	Message struct {
		ID      string         `json:"id"`
		Model   string         `json:"model"`
		Content []ContentBlock `json:"content"`
		Usage   Usage          `json:"usage"`
	} `json:"message"`
	ParentToolUseID string `json:"parent_tool_use_id"` // set inside a subagent
	SessionID       string `json:"session_id"`
}

// UserMessage is a user message the CLI echoes: the tools' results, or the note an interrupt leaves.
type UserMessage struct {
	Message struct {
		Content json.Value `json:"content"` // a string or blocks
	} `json:"message"`
	ParentToolUseID string     `json:"parent_tool_use_id"`
	SessionID       string     `json:"session_id"`
	ToolUseResult   json.Value `json:"tool_use_result,omitzero"` // the CLI's own account of the result: an object or a string
}

// AgentToolResult is the tool_use_result of a sub-agent call's result: in the foreground its end and answer, in the
// background (IsAsync) its launch.
type AgentToolResult struct {
	Status            string     `json:"status"` // completed, or async_launched
	AgentID           string     `json:"agentId"`
	ResolvedModel     string     `json:"resolvedModel"`
	TotalTokens       int64      `json:"totalTokens"`
	TotalDurationMS   int64      `json:"totalDurationMs"`
	TotalToolUseCount int64      `json:"totalToolUseCount"`
	IsAsync           bool       `json:"isAsync"`
	Content           json.Value `json:"content,omitzero"` // the answer: a string or blocks
}

// TaskStarted is the system message a sub-agent's (or a background command's) start sends.
type TaskStarted struct {
	TaskID         string `json:"task_id"` // a sub-agent's agent ID
	ToolUseID      string `json:"tool_use_id"`
	TaskType       string `json:"task_type"` // local_agent for a sub-agent, local_bash for a background command
	IsBackgrounded bool   `json:"is_backgrounded"`
	SpawnDepth     int    `json:"spawn_depth"`
}

// TaskUsage is what a task used, as its notification reports it.
type TaskUsage struct {
	TotalTokens int64 `json:"total_tokens"`
	ToolUses    int64 `json:"tool_uses"`
	DurationMS  int64 `json:"duration_ms"`
}

// TaskNotification is the system message a task's end sends.
type TaskNotification struct {
	TaskID    string    `json:"task_id"`
	ToolUseID string    `json:"tool_use_id"`
	Status    string    `json:"status"` // completed, stopped, ...
	Summary   string    `json:"summary"`
	Usage     TaskUsage `json:"usage"`
}

// Compacted is the system message the CLI writes when it compacted the session: what it summarized ends there, and a
// user message holding the summary follows.
type Compacted struct {
	ParentToolUseID string `json:"parent_tool_use_id"` // a sub-agent's, were it to write one
	Metadata        struct {
		Trigger string `json:"trigger"` // auto or manual
		Pre     int64  `json:"pre_tokens"`
		Post    int64  `json:"post_tokens"`
	} `json:"compact_metadata"`
}

// Blocks are the message's content blocks; text content comes back as one text block.
func (m *UserMessage) Blocks() ([]ContentBlock, error) {
	var text string
	if json.Unmarshal(m.Message.Content, &text) == nil {
		return []ContentBlock{{Type: "text", Text: text}}, nil
	}
	var blocks []ContentBlock
	return blocks, json.Unmarshal(m.Message.Content, &blocks)
}

// StreamEvent is one event of the model's response stream, as the API sends it.
type StreamEvent struct {
	Event struct {
		Type         string        `json:"type"` // message_start, content_block_start, content_block_delta, ...
		Index        int           `json:"index"`
		ContentBlock *ContentBlock `json:"content_block"`
		Delta        *struct {
			Type        string `json:"type"` // text_delta, thinking_delta or input_json_delta
			Text        string `json:"text"`
			Thinking    string `json:"thinking"`
			PartialJSON string `json:"partial_json"`
		} `json:"delta"`
	} `json:"event"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	SessionID       string `json:"session_id"`
}

// ModelUsage is what one model used in a turn.
type ModelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	CostUSD                  float64 `json:"costUSD"`
	ContextWindow            int64   `json:"contextWindow"`
}

// PermissionDenial is a tool call the turn's permissions refused.
type PermissionDenial struct {
	ToolName  string     `json:"tool_name"`
	ToolUseID string     `json:"tool_use_id"`
	ToolInput json.Value `json:"tool_input"`
}

// Result ends a turn. An interrupted turn ends with IsError and the subtype error_during_execution.
type Result struct {
	Subtype           string                `json:"subtype"`
	IsError           bool                  `json:"is_error"`
	Result            string                `json:"result"`
	StopReason        string                `json:"stop_reason"`
	TerminalReason    string                `json:"terminal_reason"`
	Errors            []string              `json:"errors"`
	APIErrorStatus    int                   `json:"api_error_status"`
	SessionID         string                `json:"session_id"`
	NumTurns          int                   `json:"num_turns"`
	DurationMS        int64                 `json:"duration_ms"`
	TotalCostUSD      float64               `json:"total_cost_usd"`
	Usage             Usage                 `json:"usage"`
	ModelUsage        map[string]ModelUsage `json:"modelUsage"`
	PermissionDenials []PermissionDenial    `json:"permission_denials"`
	// StartupFailureReason is why the CLI ended before its session started, such as resume_target_not_found
	StartupFailureReason string `json:"startup_failure_reason"`
}

// decode decodes the message as the given type, after checking it is one.
func decode[T any](m *Message, typ, subtype string) (*T, error) {
	if m.Type != typ || (subtype != "" && m.Subtype != subtype) {
		return nil, &UnexpectedMessageError{Want: typ + "/" + subtype, Got: m.Type + "/" + m.Subtype}
	}
	v := new(T)
	if err := json.Unmarshal(m.Raw, v); err != nil {
		return nil, err
	}
	return v, nil
}

func (m *Message) SystemInit() (*SystemInit, error) {
	return decode[SystemInit](m, TypeSystem, SubtypeInit)
}

func (m *Message) Assistant() (*AssistantMessage, error) {
	return decode[AssistantMessage](m, TypeAssistant, "")
}

func (m *Message) User() (*UserMessage, error) { return decode[UserMessage](m, TypeUser, "") }

func (m *Message) StreamEvent() (*StreamEvent, error) {
	return decode[StreamEvent](m, TypeStreamEvent, "")
}

func (m *Message) Result() (*Result, error) { return decode[Result](m, TypeResult, "") }

func (m *Message) RateLimit() (*RateLimitEvent, error) {
	return decode[RateLimitEvent](m, TypeRateLimit, "")
}

// RateLimitEvent is the plan's limits as Claude Code read them from the answers it got: once a turn's first answer
// came, and again when a window's rounded percentage, reset time or status moves. A sign-in with an API key gets none.
type RateLimitEvent struct {
	Info struct {
		// Status, ResetsAt, RateLimitType and Utilization are of the window limiting now.
		Status        string   `json:"status"` // allowed, allowed_warning or rejected
		ResetsAt      int64    `json:"resetsAt"`
		RateLimitType string   `json:"rateLimitType"`
		Utilization   *float64 `json:"utilization"`
		// UnifiedWindows are all the account's windows by name, such as five_hour and seven_day. Claude Code marks them
		// internal, so a report without them falls back on the window limiting now.
		UnifiedWindows map[string]RateLimitWindow `json:"unifiedWindows"`
	} `json:"rate_limit_info"`
}

type RateLimitWindow struct {
	Utilization *float64 `json:"utilization"` // a fraction, past 1 when usage ran past the cap
	ResetsAt    int64    `json:"resetsAt"`
	Status      string   `json:"status"`
}

func (m *Message) TaskStarted() (*TaskStarted, error) {
	return decode[TaskStarted](m, TypeSystem, SubtypeTaskStart)
}

func (m *Message) TaskNotification() (*TaskNotification, error) {
	return decode[TaskNotification](m, TypeSystem, SubtypeTaskNotify)
}

func (m *Message) Compacted() (*Compacted, error) {
	return decode[Compacted](m, TypeSystem, SubtypeCompacted)
}

// UnexpectedMessageError is a message decoded as a type it isn't.
type UnexpectedMessageError struct{ Want, Got string }

func (e *UnexpectedMessageError) Error() string {
	return "a " + e.Got + " message read as " + e.Want
}

// HookMatcher registers hook callbacks for the tools a matcher names, "*" for all.
type HookMatcher struct {
	Matcher         string   `json:"matcher,omitzero"` // none matches every event
	HookCallbackIDs []string `json:"hookCallbackIds"`
	Timeout         int      `json:"timeout,omitzero"` // seconds
}

// InitializeResponse is what the CLI answers to initialize. It carries only what the runner may keep: the CLI's
// answer also names the signed-in account, which is never read.
type InitializeResponse struct {
	Version        string   `json:"claude_code_version"`
	PermissionMode string   `json:"current_permission_mode"`
	Capabilities   []string `json:"capabilities"`
}

// InitModel is a model in the CLI's answer to initialize; "default" is the CLI's default, resolving to ResolvedModel.
type InitModel struct {
	Value                 string   `json:"value"`
	ResolvedModel         string   `json:"resolvedModel"`
	DisplayName           string   `json:"displayName"`
	SupportsEffort        bool     `json:"supportsEffort"`
	SupportedEffortLevels []string `json:"supportedEffortLevels"`
}

// CanUseTool is the CLI asking whether a tool may run, when its permission rules or a hook said to ask.
type CanUseTool struct {
	ToolName       string     `json:"tool_name"`
	DisplayName    string     `json:"display_name"`
	Input          json.Value `json:"input"`
	ToolUseID      string     `json:"tool_use_id"`
	Description    string     `json:"description"`
	DecisionReason string     `json:"decision_reason"`
	BlockedPath    string     `json:"blocked_path"`
	AgentID        string     `json:"agent_id"` // the sub-agent whose call this is
	// Suggestions are the permission updates the CLI offers to keep, as it sends them.
	Suggestions json.Value `json:"permission_suggestions,omitzero"`
}

// Permission behaviors.
const (
	Allow = "allow"
	Deny  = "deny"
	Ask   = "ask"
)

// PermissionResult answers CanUseTool. An allow without UpdatedInput runs the tool with the input it asked about.
type PermissionResult struct {
	Behavior     string     `json:"behavior"`
	UpdatedInput json.Value `json:"updatedInput,omitzero"`
	Message      string     `json:"message,omitempty"`  // why, for a deny
	Interrupt    bool       `json:"interrupt,omitzero"` // a deny that also stops the turn
}

// HookCallback is the CLI running a hook callback registered at initialize.
type HookCallback struct {
	CallbackID string    `json:"callback_id"`
	ToolUseID  string    `json:"tool_use_id"`
	Input      HookInput `json:"input"`
}

// HookInput is what a hook gets. Only what the runner uses is decoded: it also carries paths on the host.
type HookInput struct {
	HookEventName  string     `json:"hook_event_name"`
	SessionID      string     `json:"session_id"`
	PermissionMode string     `json:"permission_mode"`
	TranscriptPath string     `json:"transcript_path"`
	Cwd            string     `json:"cwd"`
	ToolName       string     `json:"tool_name"`
	ToolInput      json.Value `json:"tool_input"`
	ToolUseID      string     `json:"tool_use_id"`
	AgentID        string     `json:"agent_id"` // the sub-agent whose call this is
	// InstructionsLoaded's
	FilePath   string `json:"file_path"`
	MemoryType string `json:"memory_type"` // User, Project, Local or Managed
	LoadReason string `json:"load_reason"` // session_start, nested_traversal, path_glob_match, include or compact
}

// HookOutput answers a hook callback.
type HookOutput struct {
	HookSpecificOutput *PreToolUseOutput `json:"hookSpecificOutput,omitzero"`
}

// PreToolUseOutput is a PreToolUse hook's decision: allow, deny or ask, which hands the call to CanUseTool.
type PreToolUseOutput struct {
	HookEventName            string `json:"hookEventName"`
	PermissionDecision       string `json:"permissionDecision"`
	PermissionDecisionReason string `json:"permissionDecisionReason,omitempty"`
}

// PreToolUse is a PreToolUse hook's answer.
func PreToolUse(decision, reason string) *HookOutput {
	return &HookOutput{HookSpecificOutput: &PreToolUseOutput{HookEventName: "PreToolUse", PermissionDecision: decision, PermissionDecisionReason: reason}}
}

// MCPMessage is the CLI sending a JSON-RPC message to an MCP server the host runs in its own process, one the
// --mcp-config names with the type "sdk". The answer is the server's JSON-RPC answer.
type MCPMessage struct {
	ServerName string     `json:"server_name"`
	Message    json.Value `json:"message"`
}

// wire formats

type mcpResponse struct {
	MCPResponse json.Value `json:"mcp_response"`
}

type envelope struct {
	Type      string     `json:"type"`
	Subtype   string     `json:"subtype"`
	SessionID string     `json:"session_id"`
	RequestID string     `json:"request_id"`
	Request   json.Value `json:"request"`
	Response  json.Value `json:"response"`
}

type controlRequest struct {
	Type      string `json:"type"`
	RequestID string `json:"request_id"`
	Request   any    `json:"request"`
}

type controlResponse struct {
	Type     string       `json:"type"`
	Response responseBody `json:"response"`
}

type responseBody struct {
	Subtype   string     `json:"subtype"` // success or error
	RequestID string     `json:"request_id"`
	Response  json.Value `json:"response,omitzero"`
	Error     string     `json:"error,omitempty"`
}

type subtypeOnly struct {
	Subtype string `json:"subtype"`
}

type initializeRequest struct {
	Subtype string                   `json:"subtype"`
	Hooks   map[string][]HookMatcher `json:"hooks,omitzero"`
}

type permissionModeRequest struct {
	Subtype string `json:"subtype"`
	Mode    string `json:"mode"`
}

type modelRequest struct {
	Subtype string `json:"subtype"`
	Model   string `json:"model"`
}

type userMessage struct {
	Type            string      `json:"type"`
	Message         userContent `json:"message"`
	ParentToolUseID *string     `json:"parent_tool_use_id"`
	SessionID       string      `json:"session_id"`
}

type userContent struct {
	Role    string `json:"role"`
	Content any    `json:"content"` // the text, or content blocks with images
}

// Image is an image the person attached, which a user message carries as a content block.
type Image struct {
	MediaType string
	Data      []byte
}

type contentBlock struct {
	Type   string       `json:"type"`
	Text   string       `json:"text,omitempty"`
	Source *imageSource `json:"source,omitempty"`
}

type imageSource struct {
	Type      string `json:"type"` // base64
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}
