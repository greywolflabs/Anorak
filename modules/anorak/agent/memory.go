// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// The memory calls of docs/anorak/agents.md ("Memory"), which a turn of the instance owner makes through its lease.

// MemorySnapshot is the owner's notes as the turn starts, for its first message: USER.md, MEMORY.md and its repo's.
type MemorySnapshot struct {
	Head  string       `json:"head"`
	Notes []MemoryNote `json:"notes"`
}

// MemoryNote is one note with its usage, such as "MEMORY 67% — 3,350/5,000".
type MemoryNote struct {
	Note    string   `json:"note"`           // user, memory or repo
	Repo    string   `json:"repo,omitempty"` // owner/name of a repo's note
	Entries []string `json:"entries"`
	Gauge   string   `json:"gauge"`
}

// MemoryRequest is the memory tool's call: add, replace or remove an entry of one of the owner's notes, the repo note
// being the turn's repo's, or read a note, also another repo's the owner can read. Key makes a retry answer as the
// first call did.
type MemoryRequest struct {
	Gen     int64  `json:"gen"`
	Key     string `json:"key"`
	Action  string `json:"action"`
	Note    string `json:"note"`
	Content string `json:"content,omitempty"`
	OldText string `json:"old_text,omitempty"`
	Repo    string `json:"repo,omitempty"` // owner/name, to read another repo's note
}

// MemoryAnswer is a note after the call, with its usage, and the commit of the change it made, which the owner's chat
// links to.
type MemoryAnswer struct {
	Changed bool     `json:"changed"`
	Entries []string `json:"entries"`
	Gauge   string   `json:"gauge"`
	Commit  string   `json:"commit,omitzero"`
}

// MemoryTool is the memory tool's name. Claude Code reports it as MCPMemoryTool, Codex as MemoryTool.
const (
	MemoryTool    = "memory"
	MCPMemoryTool = "mcp__anorak__memory"
)

// ExtensionMemoryReview is a host that runs the background memory review the server grants with a turn.completed ack.
const ExtensionMemoryReview = ExtensionCapabilityPrefix + "memory-review"

// MemoryReviewMinTools is how many tool calls other than the memory tool make a turn worth a background review.
const MemoryReviewMinTools = 5

// MemoryReview is a background review the server granted with a turn's turn.completed ack: after the turn, the host
// runs a short session on the engine and login the turn used, with only the memory tool, through the attempt's review
// calls, until ExpiresAt or until it ends it.
type MemoryReview struct {
	Model     string `json:"model"`
	Effort    string `json:"effort,omitzero"`
	ExpiresAt int64  `json:"expires_at"` // unix milliseconds, by the server's clock
}

// MemoryReviewed is a change a background review made to the owner's memory, which the task's chat shows.
type MemoryReviewed struct {
	Note   string `json:"note"`            // user, memory or repo
	Action string `json:"action"`          // add, replace or remove
	Entry  string `json:"entry,omitzero"`  // what was added or put in place, cut to 500 bytes
	Match  string `json:"match,omitzero"`  // the piece of the entry replaced or removed, cut to 500 bytes
	Commit string `json:"commit,omitzero"` // the change in the owner's memory store, which their Memory page opens
}
