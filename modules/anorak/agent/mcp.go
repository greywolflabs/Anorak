// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"slices"

	"gitea.dev/modules/json"
)

// A repo's own MCP servers, its root .mcp.json's, start in a Claude Code turn only once the task's driver allowed them
// as they stand: the allowance is the digest of their
// definitions, so a changed definition is held again.

// MCPConfigFile is the repo's MCP servers' file, at the root of its folder, as Claude Code reads it.
const MCPConfigFile = ".mcp.json"

// ClaudeRepoSkills is the folder of the plugin a Claude Code turn gets the repo's skills from, as the host makes it
//.
const ClaudeRepoSkills = "anorak-repo-skills"

// ClaudeAgentsMD is the folder of the CLAUDE.md the host makes to import a repo's AGENTS.md, which Claude Code reads
// only with the folder's settings.
const ClaudeAgentsMD = "anorak-agents-md"

// MaxMCPConfigBytes bounds the file read: a larger one isn't started.
const MaxMCPConfigBytes = 1024 * 1024

// RepoMCP is what an .mcp.json names.
type RepoMCP struct {
	Servers []string // as the file names them, sorted
	Digest  string   // of their definitions, the same for the same servers however the file is laid out
	Invalid bool     // too large, or not JSON: no Claude Code turn starts its servers
}

// ParseMCPConfig reads an .mcp.json's servers.
func ParseMCPConfig(content []byte) (*RepoMCP, error) {
	if len(content) > MaxMCPConfigBytes {
		return nil, errors.New("the .mcp.json is too large")
	}
	var cfg struct {
		MCPServers map[string]any `json:"mcpServers"`
	}
	if err := json.Unmarshal(content, &cfg); err != nil {
		return nil, err
	}
	canonical, err := json.MarshalDeterministic(cfg.MCPServers) // keys sorted at every level
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(canonical)
	return &RepoMCP{Servers: slices.Sorted(maps.Keys(cfg.MCPServers)), Digest: hex.EncodeToString(sum[:])}, nil
}
