// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

type Login string

const (
	LoginSubscription Login = "subscription"
	LoginAPIKey       Login = "api_key"
	LoginModelServer  Login = "model_server" // the server's own: no host reports it
)

type PayerType string

const (
	PayerUser PayerType = "user"
	PayerOrg  PayerType = "org"
)

// Payer is the account the server attributes a turn to, not verified provider billing.
type Payer struct {
	Type PayerType `json:"type"`
	ID   int64     `json:"id"`
}

// Policy is the settings in force when a turn started. Hash is "sha256:" and the hex digest of Snapshot.
type Policy struct {
	Hash     string         `json:"hash"`
	Snapshot map[string]any `json:"snapshot"`
}

// TurnIdentity records who and what ran a turn. The server fills every field from authenticated state when the turn
// starts, and it never changes afterwards. The runner and connection of each attempt are in attempt.started.
type TurnIdentity struct {
	RequesterID       int64   `json:"requester_id"`
	DriverID          int64   `json:"driver_id"`
	CredentialOwnerID int64   `json:"credential_owner_id"`
	Payer             Payer   `json:"payer"`
	OwnerID           int64   `json:"owner_id"`
	OrgID             int64   `json:"org_id,omitzero"`
	TeamIDs           []int64 `json:"team_ids,omitzero"`
	Engine            string  `json:"engine"`
	Login             Login   `json:"login"`
	ModelRequested    string  `json:"model_requested"`
	EffortRequested   string  `json:"effort_requested,omitzero"`
	Policy            Policy  `json:"policy"`
	// Agent is the agent the turn runs as, copied when it was queued; none in a node turn or an older journal.
	Agent *Copy `json:"agent,omitzero"`
	// ModelServer and ModelServerSource name the model server of the credential owner's the turn runs on, for Login
	// LoginModelServer, resolved on the task's agent host when it is granted.
	ModelServer       string `json:"model_server,omitzero"`
	ModelServerSource string `json:"model_server_source,omitzero"`
	// Fallback says the turn runs on the driver's next agent because the one it would have run as couldn't.
	Fallback *TurnFallback `json:"fallback,omitzero"`
}

// Why a turn moved to the driver's next agent.
const (
	FallbackServerMissing     = "model_server_missing"     // its model server isn't set up on the task's host
	FallbackServerUnreachable = "model_server_unreachable" // its model server didn't answer
)

// TurnFallback is how a turn came to run on the driver's next agent: From couldn't run because its model server
// Server (of ServerSource) is missing or doesn't answer. FromTurn is the turn that failed on it, empty when the turn
// was moved before it started. Tried are the agent IDs the chain went through, each tried once.
type TurnFallback struct {
	FromTurn     string  `json:"from_turn,omitzero"`
	From         Copy    `json:"from"`
	Server       string  `json:"server"`
	ServerSource string  `json:"server_source"`
	Reason       string  `json:"reason"`
	Tried        []int64 `json:"tried,omitzero"`
}

// RunnerClaims are what the runner reports about a turn. They are recorded as claims, not verified.
type RunnerClaims struct {
	ModelReported  string         `json:"model_reported,omitzero"`
	EffortReported string         `json:"effort_reported,omitzero"`
	EngineVersion  string         `json:"engine_version,omitzero"`
	Usage          *Usage         `json:"usage,omitzero"`
	ContextWindow  *ContextWindow `json:"context_window,omitzero"`
}

// ContextWindow is how much of its model's context window the turn's session used last, by the engine's count. The
// window is zero while the engine hasn't said it.
type ContextWindow struct {
	UsedTokens   int64 `json:"used_tokens"`
	WindowTokens int64 `json:"window_tokens,omitzero"`
}

const maxContextTokens = 100_000_000

func (c *ContextWindow) Valid() bool {
	return c.UsedTokens >= 0 && c.UsedTokens <= maxContextTokens && c.WindowTokens >= 0 && c.WindowTokens <= maxContextTokens
}

type Usage struct {
	InputTokens     int64    `json:"input_tokens"`
	OutputTokens    int64    `json:"output_tokens"`
	CacheReadTokens int64    `json:"cache_read_tokens,omitzero"`
	CostUSD         *float64 `json:"cost_usd,omitzero"`
}
