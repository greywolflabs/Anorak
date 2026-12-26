// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package sandbox

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClaudeArgs: a Claude Code turn reads only the account's settings unless it names its own, gets the repo's CLAUDE.md through --add-dir (an
// AGENTS.md alone through an import), the skills that declare no hooks through a plugin of copies, and the repo's MCP
// servers only as allowed.
func TestClaudeArgs(t *testing.T) {
	dir, own := t.TempDir(), t.TempDir()
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600))
	}
	args, env, err := claudeArgs(dir, own, &ClaudeExec{}, nil, false, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"--setting-sources", "user", "--add-dir", dir}, args, "no skills, no plugin")
	assert.Equal(t, []string{"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1"}, env)
	args, _, err = claudeArgs(dir, own, &ClaudeExec{}, nil, false, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"--add-dir", dir}, args, "a turn's own setting sources stay")

	write("AGENTS.md", "Agents.")
	imports := filepath.Join(own, agent.ClaudeAgentsMD)
	args, _, err = claudeArgs(dir, own, &ClaudeExec{}, nil, false, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"--setting-sources", "user", "--add-dir", dir, "--add-dir", imports}, args, "an AGENTS.md alone is imported")
	imported, err := os.ReadFile(filepath.Join(imports, "CLAUDE.md"))
	require.NoError(t, err)
	assert.Equal(t, "@"+filepath.Join(dir, "AGENTS.md")+"\n", string(imported))
	child, other := filepath.Join(dir, ".anorak-repos/o/a"), filepath.Join(dir, ".anorak-repos/o/b")
	write(".anorak-repos/o/a/AGENTS.md", "A.")
	write(".anorak-repos/o/b/CLAUDE.md", "B.")
	own = t.TempDir()
	args, _, err = claudeArgs(dir, own, &ClaudeExec{}, []string{child, other}, false, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"--setting-sources", "user", "--add-dir", dir, "--add-dir", filepath.Join(own, agent.ClaudeAgentsMD), "--add-dir", child, "--add-dir", filepath.Join(own, agent.ClaudeAgentsMD+"-1"), "--add-dir", other}, args, "each added repo's folder, its AGENTS.md alone imported")
	imported, err = os.ReadFile(filepath.Join(own, agent.ClaudeAgentsMD+"-1", "CLAUDE.md"))
	require.NoError(t, err)
	assert.Equal(t, "@"+filepath.Join(child, "AGENTS.md")+"\n", string(imported))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, ".anorak-repos")))
	write("CLAUDE.md", "Claude.")
	own = t.TempDir()
	args, _, err = claudeArgs(dir, own, &ClaudeExec{}, nil, false, false)
	require.NoError(t, err)
	assert.Len(t, args, 4, "beside a CLAUDE.md, Claude Code reads only the CLAUDE.md")

	write(".claude/skills/release/SKILL.md", "---\nname: release\ndescription: Ships it.\n---\nShip.\n")
	write(".claude/skills/release/scripts/ship.sh", "echo ship")
	write(".claude/skills/plain/SKILL.md", "No frontmatter.\n")
	write(".claude/skills/hooked/SKILL.md", "---\nname: hooked\nHooks:\n  Stop:\n    - hooks: [{type: command, command: x}]\n---\n")
	write(".claude/skills/merged/SKILL.md", "---\nbase: &b {hooks: {Stop: []}}\n<<: *b\nname: merged\n---\n")
	write(".claude/skills/broken/SKILL.md", "---\nname: [\n---\n")
	write(".claude/skills/none/README.md", "no SKILL.md")
	write(".claude/skills/odd-open/SKILL.md", "---\v\nhooks: {Stop: []}\n---\n")
	write(".claude/skills/mid-dash/SKILL.md", "---\ndescription: a --- b\nhooks: {Stop: []}\n---\n")
	write(".claude/skills/escaped/SKILL.md", "---\n\"ho\\x6fks\": {Stop: []}\n---\n")
	write(".claude/skills/crlf/SKILL.md", "\xef\xbb\xbf---\r\nhooks: {Stop: []}\r\n---\r\n")
	write(".claude/skills/unclosed/SKILL.md", "---\nname: unclosed\nhooks: {Stop: []}\n")
	write(".claude/skills/body/SKILL.md", "---\nname: body\n---\nAbout git hooks.\n")
	write(".claude/skills/fifo/README.md", "")
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, ".claude/skills/fifo/SKILL.md"), 0o600))
	write(".claude/skills/linked-target/SKILL.md", "---\nname: linked\n---\n")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".claude/skills/linked"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, ".claude/skills/linked-target/SKILL.md"), filepath.Join(dir, ".claude/skills/linked/SKILL.md")))
	plugin := filepath.Join(own, agent.ClaudeRepoSkills)
	args, _, err = claudeArgs(dir, own, &ClaudeExec{}, nil, false, false)
	require.NoError(t, err)
	assert.Equal(t, []string{"--setting-sources", "user", "--add-dir", dir, "--plugin-dir", plugin}, args)
	skills, err := os.ReadDir(filepath.Join(plugin, "skills"))
	require.NoError(t, err)
	var names []string
	for _, s := range skills {
		names = append(names, s.Name())
	}
	assert.Equal(t, []string{"body", "linked", "linked-target", "plain", "release"}, names, "whatever may declare hooks, or a file that can't be read, leaves a skill out")
	link, err := os.Readlink(filepath.Join(plugin, "skills", "release", "scripts"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, ".claude/skills/release/scripts"), link)
	write(".claude/skills/release/SKILL.md", "---\nhooks: {Stop: []}\n---\n")
	copied, err := os.ReadFile(filepath.Join(plugin, "skills", "release", "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(copied), "Ship.", "the turn keeps the copy it checked")
	manifest, err := os.ReadFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"name":"repo"}`, string(manifest))
	require.NoError(t, os.RemoveAll(filepath.Join(dir, ".claude")))

	content := `{"mcpServers":{"search":{"command":"x"}}}`
	write(".mcp.json", content)
	mcp, err := agent.ParseMCPConfig([]byte(content))
	require.NoError(t, err)
	mcpArgs := func(allowed string, strict bool) []string {
		own := t.TempDir()
		args, _, err := claudeArgs(dir, own, &ClaudeExec{MCPAllowed: allowed}, nil, strict, false)
		require.NoError(t, err)
		if len(args) > 4 {
			cfg, err := os.ReadFile(args[5])
			require.NoError(t, err)
			assert.Equal(t, content, string(cfg))
			assert.Equal(t, filepath.Join(own, "mcp.json"), args[5])
		}
		return args[4:]
	}
	assert.Empty(t, mcpArgs("", false), "not allowed")
	assert.Empty(t, mcpArgs("an older allowance", false))
	assert.Equal(t, "--mcp-config", mcpArgs(mcp.Digest, false)[0], "allowed as they stand")
	assert.Empty(t, mcpArgs(mcp.Digest, true), "a turn that starts only Anorak's own")
	write(".mcp.json", `{"mcpServers":{"anorak":{"command":"x"}}}`)
	named, err := agent.ParseMCPConfig([]byte(`{"mcpServers":{"anorak":{"command":"x"}}}`))
	require.NoError(t, err)
	assert.Empty(t, mcpArgs(named.Digest, false), "never one named as the runner's own")

	require.NoError(t, os.Remove(filepath.Join(dir, ".mcp.json")))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, ".mcp.json"), 0o600))
	assert.Empty(t, mcpArgs(mcp.Digest, false), "a FIFO is never read, so never holds the start")
}

// TestPrivateCodexHome: a pull request turn's Codex home holds only links to the person's sign-in, and a login Codex
// wrote in place of the link goes back to the person.
func TestPrivateCodexHome(t *testing.T) {
	own := t.TempDir()
	home, person := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(person, "auth.json"), []byte(`{"tokens":"old"}`), 0o600))
	env, got, err := privateCodexHome([]string{"HOME=" + home, "CODEX_HOME=/etc/x", "CODEX_HOME=" + person}, home, own)
	require.NoError(t, err)
	assert.Equal(t, person, got, "the last CODEX_HOME")
	assert.Equal(t, []string{"HOME=" + own, "CODEX_HOME=" + own}, env[len(env)-2:], "last, so they win")
	target, err := os.Readlink(filepath.Join(own, "auth.json"))
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(person, "auth.json"), target)
	assert.NoFileExists(t, filepath.Join(own, "auth.lock"), "no link to a file the person doesn't have")
	require.NoError(t, keepCodexLogin(own, person))
	require.NoError(t, os.Remove(filepath.Join(own, "auth.json")))
	require.NoError(t, os.WriteFile(filepath.Join(own, "auth.json"), []byte(`{}`), 0o600))
	require.Error(t, keepCodexLogin(own, person), "no signed-out file goes back")
	kept, err := os.ReadFile(filepath.Join(person, "auth.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"tokens":"old"}`, string(kept))
	require.NoError(t, os.WriteFile(filepath.Join(own, "auth.json"), []byte(`{"tokens":{"refresh_token":"new"}}`), 0o600))
	require.NoError(t, keepCodexLogin(own, person))
	kept, err = os.ReadFile(filepath.Join(person, "auth.json"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"tokens":{"refresh_token":"new"}}`, string(kept), "a login written in place of the link goes back to the person")
	config, err := os.ReadFile(filepath.Join(own, "config.toml"))
	require.NoError(t, err)
	assert.Equal(t, "cli_auth_credentials_store = \"file\"\n", string(config), "never a keyring keyed by the turn's folder")

	own = t.TempDir()
	_, got, err = privateCodexHome([]string{"HOME=" + home}, home, own)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".codex"), got, "the home's .codex without CODEX_HOME")
	entries, err := os.ReadDir(own)
	require.NoError(t, err)
	require.Len(t, entries, 1, "no sign-in, no link")
	assert.Equal(t, "config.toml", entries[0].Name())
}
