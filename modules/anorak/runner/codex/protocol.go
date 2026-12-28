// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package codex speaks the JSON-RPC protocol of `codex app-server`, the Codex CLI's interface for rich clients: one
// JSON-RPC message per line each way, requests both ways, and the server's notifications. Only what the runner uses
// is decoded; the protocol's schema comes from `codex app-server generate-json-schema --experimental`.
package codex

import (
	"gitea.dev/modules/anorak/runner/jsonrpc"
	"gitea.dev/modules/json"
)

// Methods the runner sends.
const (
	MethodInitialize     = "initialize"
	MethodInitialized    = "initialized"
	MethodThreadStart    = "thread/start"
	MethodThreadResume   = "thread/resume"
	MethodThreadRead     = "thread/read"
	MethodTurnStart      = "turn/start"
	MethodTurnSteer      = "turn/steer"
	MethodTurnInterrupt  = "turn/interrupt"
	MethodMCPServerStats = "mcpServerStatus/list"
	MethodModelList      = "model/list"
	MethodSkillsList     = "skills/list"
	MethodFeatureList    = "experimentalFeature/list"
	MethodRateLimitsRead = "account/rateLimits/read"
)

// Notifications and requests the server sends.
const (
	NotifyItemStarted      = "item/started"
	NotifyItemCompleted    = "item/completed"
	NotifyMessageDelta     = "item/agentMessage/delta"
	NotifyPlanDelta        = "item/plan/delta"
	NotifyReasoningDelta   = "item/reasoning/textDelta"
	NotifySummaryDelta     = "item/reasoning/summaryTextDelta"
	NotifyCommandOutput    = "item/commandExecution/outputDelta"
	NotifyTokenUsage       = "thread/tokenUsage/updated"
	NotifyTurnStarted      = "turn/started"
	NotifyTurnCompleted    = "turn/completed"
	NotifySettings         = "thread/settings/updated"
	NotifyRequestResolved  = "serverRequest/resolved"
	NotifyError            = "error"
	NotifyRateLimits       = "account/rateLimits/updated" // no threadId: it is the account's
	RequestCommandApproval = "item/commandExecution/requestApproval"
	RequestFileApproval    = "item/fileChange/requestApproval"
	RequestPermissions     = "item/permissions/requestApproval"
	RequestUserInput       = "item/tool/requestUserInput"
	RequestElicitation     = "mcpServer/elicitation/request"
	RequestToolCall        = "item/tool/call"
)

// Turn statuses.
const (
	TurnCompleted   = "completed"
	TurnInterrupted = "interrupted"
	TurnFailed      = "failed"
)

// Notification is a notification the server sent.
type Notification = jsonrpc.Notification

// RPCError is a JSON-RPC error answer.
type RPCError = jsonrpc.Error

type InitializeParams struct {
	ClientInfo   ClientInfo   `json:"clientInfo"`
	Capabilities Capabilities `json:"capabilities"`
}

type ClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitzero"`
	Version string `json:"version"`
}

type Capabilities struct {
	ExperimentalAPI bool `json:"experimentalApi"` // dynamic tools and collaboration modes need it
}

// InitializeResult is what the runner reads of the answer to initialize: it also names the Codex home, a path that
// stays on the host.
type InitializeResult struct {
	UserAgent string `json:"userAgent"` // "<client>/<version> (...)"
	CodexHome string `json:"codexHome"`
}

// ThreadParams start or resume a thread. Empty fields leave the account's configuration to decide.
type ThreadParams struct {
	ThreadID              string         `json:"threadId,omitzero"` // resume only
	Model                 string         `json:"model,omitzero"`
	ApprovalPolicy        string         `json:"approvalPolicy,omitzero"`
	ApprovalsReviewer     string         `json:"approvalsReviewer,omitzero"`
	Sandbox               string         `json:"sandbox,omitzero"`
	DeveloperInstructions string         `json:"developerInstructions,omitzero"`
	DynamicTools          []DynamicTool  `json:"dynamicTools,omitzero"` // start only: a resumed thread keeps its own
	Config                map[string]any `json:"config,omitzero"`
	Ephemeral             bool           `json:"ephemeral,omitzero"` // start only: the thread isn't kept on disk
}

type DynamicTool struct {
	Type        string     `json:"type"` // function
	Name        string     `json:"name"`
	Description string     `json:"description"`
	InputSchema json.Value `json:"inputSchema"`
}

type ThreadResult struct {
	Thread struct {
		ID string `json:"id"`
	} `json:"thread"`
	Model             string     `json:"model"`
	ReasoningEffort   string     `json:"reasoningEffort"`
	Cwd               string     `json:"cwd"`
	ApprovalPolicy    json.Value `json:"approvalPolicy"` // a name, or an object for granular approvals
	ApprovalsReviewer string     `json:"approvalsReviewer"`
	Sandbox           struct {
		Type          string `json:"type"` // readOnly, workspaceWrite, dangerFullAccess or externalSandbox
		NetworkAccess any    `json:"networkAccess"`
	} `json:"sandbox"`
	// InstructionSources are the instruction files the thread loaded, such as AGENTS.md, as absolute paths.
	InstructionSources []string `json:"instructionSources"`
}

type ThreadReadParams struct {
	ThreadID string `json:"threadId"`
}

// ThreadReadResult is what the runner reads of a sub-agent's thread.
type ThreadReadResult struct {
	Thread struct {
		AgentNickname string `json:"agentNickname"`
		AgentRole     string `json:"agentRole"`
	} `json:"thread"`
}

type TurnStartParams struct {
	ThreadID          string             `json:"threadId"`
	Input             []UserInput        `json:"input"`
	Effort            string             `json:"effort,omitzero"`
	CollaborationMode *CollaborationMode `json:"collaborationMode,omitzero"`
}

type TurnSteerParams struct {
	ThreadID       string      `json:"threadId"`
	ExpectedTurnID string      `json:"expectedTurnId"`
	Input          []UserInput `json:"input"`
}

type TurnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

type UserInput struct {
	Type string `json:"type"`           // text, or image
	Text string `json:"text,omitempty"` // a text's
	URL  string `json:"url,omitempty"`  // an image's, here a data URL
}

// CollaborationMode is the turn's mode: plan, or default.
type CollaborationMode struct {
	Mode     string       `json:"mode"`
	Settings ModeSettings `json:"settings"`
}

type ModeSettings struct {
	Model string `json:"model"`
	// the mode's settings take precedence over the turn's effort, so the effort goes here too
	ReasoningEffort string `json:"reasoning_effort,omitzero"`
}

type TurnResult struct {
	Turn Turn `json:"turn"`
}

type Turn struct {
	ID         string     `json:"id"`
	Status     string     `json:"status"`
	Error      *TurnError `json:"error"`
	DurationMS int64      `json:"durationMs"`
}

// TurnError is why a turn failed. CodexErrorInfo is a name, such as "unauthorized", or an object naming one.
type TurnError struct {
	Message        string     `json:"message"`
	CodexErrorInfo json.Value `json:"codexErrorInfo"`
}

// Kind is the error's name.
func (e *TurnError) Kind() string {
	var name string
	if json.Unmarshal(e.CodexErrorInfo, &name) == nil {
		return name
	}
	var obj map[string]json.Value
	if json.Unmarshal(e.CodexErrorInfo, &obj) == nil {
		for k := range obj {
			return k
		}
	}
	return ""
}

type TurnNotification struct {
	ThreadID string `json:"threadId"`
	Turn     Turn   `json:"turn"`
}

type ItemNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	Item     Item   `json:"item"`
}

// Item is a thread item, with the fields of the types the runner shows.
type Item struct {
	Type   string `json:"type"` // agentMessage, plan, reasoning, commandExecution, fileChange, mcpToolCall, ...
	ID     string `json:"id"`
	Status string `json:"status"`
	// agentMessage and plan
	Text  string `json:"text"`
	Phase string `json:"phase"` // agentMessage: commentary or final_answer
	// reasoning
	Summary []string `json:"summary"`
	Content []string `json:"content"`
	// commandExecution
	Command          string          `json:"command"`
	CommandActions   []CommandAction `json:"commandActions"`
	AggregatedOutput *string         `json:"aggregatedOutput"`
	// fileChange
	Changes []FileChange `json:"changes"`
	// mcpToolCall and dynamicToolCall
	Server       string        `json:"server"`
	Tool         string        `json:"tool"`
	Arguments    json.Value    `json:"arguments"`
	Result       *MCPResult    `json:"result"`
	Error        *RPCError     `json:"error"`
	ContentItems []ContentItem `json:"contentItems"`
	Success      *bool         `json:"success"`
	// webSearch
	Query string `json:"query"`
	// collabAgentToolCall, whose tool is spawnAgent or wait here, and subAgentActivity
	ReceiverThreadIDs []string              `json:"receiverThreadIds"`
	Prompt            string                `json:"prompt"`
	Model             string                `json:"model"`
	ReasoningEffort   string                `json:"reasoningEffort"`
	AgentsStates      map[string]AgentState `json:"agentsStates"`
	Kind              string                `json:"kind"` // subAgentActivity: started, interacted, interrupted or completed
	AgentThreadID     string                `json:"agentThreadId"`
	AgentPath         string                `json:"agentPath"`
}

// AgentState is what a wait says of a sub-agent; Message is its answer once it completed.
type AgentState struct {
	Status  string `json:"status"`
	Message string `json:"message"`
}

type CommandAction struct {
	Command string `json:"command"`
}

type FileChange struct {
	Path string `json:"path"`
	Kind struct {
		Type string `json:"type"` // add, delete or update
	} `json:"kind"`
}

type MCPResult struct {
	Content []ContentItem `json:"content"`
}

// ContentItem is a piece of a tool's output: text, or something else the runner names only by its type.
type ContentItem struct {
	Type string `json:"type"`
	Text string `json:"text,omitzero"`
}

type DeltaNotification struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Delta    string `json:"delta"`
}

type TokenUsageNotification struct {
	ThreadID   string `json:"threadId"`
	TurnID     string `json:"turnId"`
	TokenUsage struct {
		Last               TokenUsage `json:"last"` // the model request that just ended
		ModelContextWindow *int64     `json:"modelContextWindow"`
	} `json:"tokenUsage"`
}

type TokenUsage struct {
	InputTokens           int64 `json:"inputTokens"` // cached ones included
	CachedInputTokens     int64 `json:"cachedInputTokens"`
	CacheWriteInputTokens int64 `json:"cacheWriteInputTokens"`
	OutputTokens          int64 `json:"outputTokens"`
	TotalTokens           int64 `json:"totalTokens"`
}

type SettingsNotification struct {
	ThreadID       string `json:"threadId"`
	ThreadSettings struct {
		Model  string `json:"model"`
		Effort string `json:"effort"`
	} `json:"threadSettings"`
}

type ResolvedNotification struct {
	RequestID json.Value `json:"requestId"`
}

// ApprovalParams ask whether a command may run or a file change may be made.
type ApprovalParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	Command  string `json:"command"`
	Reason   string `json:"reason"`
}

// Approval decisions.
const (
	Accept  = "accept"
	Decline = "decline"
)

type ApprovalResult struct {
	Decision string `json:"decision"`
}

// ToolCallParams call one of the runner's dynamic tools.
type ToolCallParams struct {
	ThreadID  string     `json:"threadId"`
	TurnID    string     `json:"turnId"`
	CallID    string     `json:"callId"`
	Namespace *string    `json:"namespace"`
	Tool      string     `json:"tool"`
	Arguments json.Value `json:"arguments"`
}

type ToolCallResult struct {
	ContentItems []ToolOutput `json:"contentItems"`
	Success      bool         `json:"success"`
}

type ToolOutput struct {
	Type string `json:"type"` // inputText
	Text string `json:"text"`
}

type MCPStatusParams struct {
	ThreadID string `json:"threadId,omitzero"`
	Cursor   string `json:"cursor,omitzero"`
}

type FeatureListParams struct {
	ThreadID string `json:"threadId,omitzero"`
	Cursor   string `json:"cursor,omitzero"`
}

type FeatureListResult struct {
	Data []struct {
		Name    string `json:"name"`
		Stage   string `json:"stage"`
		Enabled bool   `json:"enabled"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

type MCPStatusResult struct {
	Data []struct {
		Name          string                `json:"name"`
		PluginID      *string               `json:"pluginId"`
		Tools         map[string]json.Value `json:"tools"`
		RuntimeStatus *string               `json:"runtimeStatus"`
		HTTPOrigin    *string               `json:"httpOrigin"` // set only for an HTTP server
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

type SkillsListParams struct {
	Cwds []string `json:"cwds"`
}

type SkillsListResult struct {
	Data []struct {
		Skills []Skill `json:"skills"`
	} `json:"data"`
}

// Skill is a skill Codex has at hand for a folder.
type Skill struct {
	Name     string  `json:"name"`
	Path     string  `json:"path"`
	Scope    string  `json:"scope"` // user, repo, system or admin
	Enabled  bool    `json:"enabled"`
	PluginID *string `json:"pluginId"`
}

type ModelListParams struct {
	Cursor string `json:"cursor,omitzero"`
}

type ModelListResult struct {
	Data []struct {
		ID                        string `json:"id"`
		DisplayName               string `json:"displayName"`
		Hidden                    bool   `json:"hidden"`
		IsDefault                 bool   `json:"isDefault"`
		SupportedReasoningEfforts []struct {
			ReasoningEffort string `json:"reasoningEffort"`
		} `json:"supportedReasoningEfforts"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}
