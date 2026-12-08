// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRepoContextFile(t *testing.T) {
	for p, want := range map[string]RepoContextFile{
		"AGENTS.md":                   {Path: "AGENTS.md", Kind: "instructions", Engine: "both"},
		"a/b/AGENTS.override.md":      {Path: "a/b/AGENTS.override.md", Kind: "instructions", Engine: "both"},
		"web/CLAUDE.md":               {Path: "web/CLAUDE.md", Kind: "instructions", Engine: "claude"},
		".claude/rules/web/ui.md":     {Path: ".claude/rules/web/ui.md", Kind: "instructions", Engine: "claude"},
		".claude/skills/rel/SKILL.md": {Path: ".claude/skills/rel", Kind: "skill", Engine: "claude"},
		".agents/skills/rel/SKILL.md": {Path: ".agents/skills/rel", Kind: "skill", Engine: "codex"},
		".codex/config.toml":          {Path: ".codex/config.toml", Kind: "settings", Engine: "codex"},
		".mcp.json":                   {Path: ".mcp.json", Kind: "mcp", Engine: "claude"},
	} {
		got, ok := repoContextFile(p)
		assert.True(t, ok, p)
		assert.Equal(t, want, got, p)
	}
	for _, p := range []string{"README.md", "x/.mcp.json", ".claude/skills/rel/deep/SKILL.md", ".claude/rules/x.txt", "src/SKILL.md", "claude.md", ".claude/skills/x/SKILL.md.bak"} {
		_, ok := repoContextFile(p)
		assert.False(t, ok, p)
	}
}
