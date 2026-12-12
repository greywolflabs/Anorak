// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"cmp"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// effect is what OpenCode makes of rules for an action and resource: the last that matches decides.
func effect(rules []openCodeRule, action, resource, otherwise string) string {
	for _, r := range rules {
		if a, _ := path.Match(r.Action, action); a {
			if m, _ := path.Match(r.Resource, resource); m {
				otherwise = r.Effect
			}
		}
	}
	return otherwise
}

func openCodeConfigOf(t *testing.T, dir string, node bool) (openCodeConfig, []string) {
	env := openCodeEnv(dir, node)
	content, ok := strings.CutPrefix(env[0], "OPENCODE_CONFIG_CONTENT=")
	require.True(t, ok)
	var c openCodeConfig
	require.NoError(t, json.Unmarshal([]byte(content), &c))
	return c, env[1:]
}

// TestOpenCodeConfig checks what OpenCode may do in each kind of turn: the rules, which the person's own agents could
// override, and the policies, which nothing overrides, agree on it.
func TestOpenCodeConfig(t *testing.T) {
	tools := []string{
		"read", "glob", "grep", "skill", "edit", "write", "shell", "webfetch", "websearch", "execute", "subagent", "question",
		"opencode_worktree_create", "generate_image", "anorak_submit_review", "mine_tool",
	}
	allowed := func(c openCodeConfig, rules []openCodeRule, tool string) string {
		if effect(c.Policies, "tool.use", tool+":*", "allow") == "deny" {
			return "deny"
		}
		e := effect(rules, tool, "*", "allow")
		if e != "deny" && effect(c.Policies, "experimental.tool.auto", tool+":*", "allow") == "deny" {
			return "ask"
		}
		return e
	}
	build, env := openCodeConfigOf(t, "", false)
	assert.Equal(t, []string{"OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_AUTOUPDATE=1"}, env)
	node, _ := openCodeConfigOf(t, "", true)
	for _, c := range []openCodeConfig{build, node} {
		assert.Equal(t, "build", c.DefaultAgent)
		assert.False(t, c.Snapshots)
		assert.False(t, c.Automations)
		assert.Equal(t, "disable", c.Update)
		assert.Equal(t, "disabled", c.Share)
		assert.Equal(t, c.Permissions, c.Agents.Build.Permissions, "the person's own build agent can't loosen it")
		assert.Equal(t, "deny", effect(c.Policies, "provider.use", "claude-agent", "allow"))
		assert.Equal(t, "deny", effect(c.Policies, "plugin.use", "any", "allow"))
		assert.Equal(t, "deny", effect(c.Policies, "experimental.permission.save", "shell:*", "allow"))
		assert.Equal(t, "deny", effect(c.Policies, "mcp.use", "mine", "allow"))
		assert.Equal(t, "allow", effect(c.Policies, "mcp.use", "anorak", "deny"))
	}
	for _, tool := range tools {
		want := map[string]string{
			"read": "allow", "glob": "allow", "grep": "allow", "skill": "allow", "anorak_submit_review": "allow",
			"edit": "ask", "write": "ask", "shell": "ask", "webfetch": "ask", "websearch": "ask",
		}[tool]
		assert.Equal(t, cmp.Or(want, "deny"), allowed(build, build.Permissions, tool), "build: %s", tool)
		assert.Equal(t, cmp.Or(map[string]string{"edit": "deny", "write": "deny", "shell": "deny", "webfetch": "deny", "websearch": "deny"}[tool], cmp.Or(want, "deny")),
			allowed(build, build.Agents.Plan.Permissions, tool), "plan offers nothing that would ask: %s", tool)
		nodeWant := "deny"
		if tool == "anorak_submit_review" {
			nodeWant = "allow"
		}
		for _, rules := range [][]openCodeRule{node.Permissions, node.Agents.Build.Permissions, node.Agents.Plan.Permissions} {
			assert.Equal(t, nodeWant, allowed(node, rules, tool), "node: %s", tool)
		}
		assert.Equal(t, nodeWant, effect(node.Policies, "tool.use", tool+":*", "allow"), "node, whatever the person's rules: %s", tool)
	}
	assert.Equal(t, "ask", effect(build.Permissions, "read", "secrets.env", "allow"))
	for _, tool := range []string{"edit", "write", "shell", "webfetch", "websearch"} {
		assert.Equal(t, "deny", effect(build.Policies, "experimental.tool.auto", tool+":*", "allow"), "asks whatever the person's rules say: %s", tool)
	}
}

// TestOpenCodeInstructions points OpenCode at the repository's instructions, which it reads only with the repository's
// config, which is off.
func TestOpenCodeInstructions(t *testing.T) {
	dir := t.TempDir()
	c, _ := openCodeConfigOf(t, dir, false)
	assert.Empty(t, c.Instructions)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "CLAUDE.md"), []byte("x"), 0o644))
	c, _ = openCodeConfigOf(t, dir, true)
	assert.Equal(t, []string{filepath.Join(dir, "CLAUDE.md")}, c.Instructions)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("x"), 0o644))
	c, _ = openCodeConfigOf(t, dir, false)
	assert.Equal(t, []string{filepath.Join(dir, "AGENTS.md")}, c.Instructions)
	c, _ = openCodeConfigOf(t, "", false)
	assert.Empty(t, c.Instructions)
}
