// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gitea.dev/modules/anorak/agent"

	"go.yaml.in/yaml/v4"
)

// A folder's own Claude Code settings run commands as the account.

const (
	maxRepoSkills     = 200
	maxSkillFileBytes = 1024 * 1024
	turnDirMaxAge     = 7 * 24 * time.Hour // past any turn
)

// ClaudeExec is what a Claude Code turn's exec needs beyond the program's arguments.
type ClaudeExec struct {
	MCPAllowed string `json:"mcp_allowed,omitempty"` // the digest of the .mcp.json servers the task's driver allowed
}

// turnDir is the workspace's own folder for an engine's turns, kind, the same for each, as a resumed Claude Code
// session's skills name it.
func (l layout) turnDir(kind, workspace string) string {
	sum := sha256.Sum256([]byte(workspace))
	return filepath.Join(l.root, kind, hex.EncodeToString(sum[:16]))
}

// sweepTurnDirs removes the kind's folders of workspaces no turn ran in for a while.
func (l layout) sweepTurnDirs(kind string) {
	entries, err := os.ReadDir(filepath.Join(l.root, kind))
	if err != nil {
		return
	}
	for _, e := range entries {
		if info, err := e.Info(); err == nil && execIDRe.MatchString(e.Name()) && time.Since(info.ModTime()) > turnDirMaxAge {
			if err := os.RemoveAll(filepath.Join(l.root, kind, e.Name())); err != nil {
				fmt.Fprintf(os.Stderr, "remove a stale turn's %s folder: %v\n", kind, err)
			}
		}
	}
}

// newTurnDir is the workspace's own folder for an engine's turns, kind, made empty and private for the turn, as a
// workspace runs one turn at a time.
func (l layout) newTurnDir(kind, workspace string) (string, error) {
	own := l.turnDir(kind, workspace)
	if err := l.private(filepath.Dir(own)); err != nil {
		return "", err
	}
	l.sweepTurnDirs(kind)
	if err := os.RemoveAll(own); err != nil {
		return "", err
	}
	return own, os.Mkdir(own, 0o700)
}

// claudeArgs are Claude Code's arguments and environment for a turn in the folder dir, with what they name put in
// own, an empty private folder: only the account's settings, and the repo's instructions, skills without hooks and
// allowed MCP servers given back, the servers not in a turn that starts only Anorak's own; a turn that names its own
// setting sources keeps them. A pull request turn's gets none of it (ExecHeader.NoRepoContext).
func claudeArgs(dir, own string, c *ClaudeExec, children []string, strictMCP, ownSources bool) (args, env []string, err error) {
	args = []string{"--add-dir", dir}
	if !ownSources {
		args = append([]string{"--setting-sources", "user"}, args...)
	}
	env = []string{"CLAUDE_CODE_ADDITIONAL_DIRECTORIES_CLAUDE_MD=1"}
	// each added repo's folder too, so its own CLAUDE.md, or AGENTS.md, loads
	for i, d := range append([]string{dir}, children...) {
		if i > 0 {
			args = append(args, "--add-dir", d)
		}
		if !agentsMDOnly(d) || strings.ContainsAny(d, " \t\n") { // an import ends at a space
			continue
		}
		imports := filepath.Join(own, agent.ClaudeAgentsMD)
		if i > 0 {
			imports += "-" + strconv.Itoa(i)
		}
		if err := os.Mkdir(imports, 0o700); err != nil {
			return nil, nil, err
		}
		if err := os.WriteFile(filepath.Join(imports, "CLAUDE.md"), []byte("@"+filepath.Join(d, "AGENTS.md")+"\n"), 0o600); err != nil {
			return nil, nil, err
		}
		args = append(args, "--add-dir", imports)
	}
	plugin := filepath.Join(own, agent.ClaudeRepoSkills)
	if n, err := repoSkillsPlugin(filepath.Join(dir, ".claude", "skills"), plugin); err != nil {
		return nil, nil, err
	} else if n > 0 {
		args = append(args, "--plugin-dir", plugin)
	}
	if !strictMCP && c.MCPAllowed != "" {
		if content := allowedMCPConfig(dir, c.MCPAllowed); content != nil {
			cfg := filepath.Join(own, "mcp.json") // a copy, as checked, and too large for an argument
			if err := os.WriteFile(cfg, content, 0o600); err != nil {
				return nil, nil, err
			}
			args = append(args, "--mcp-config", cfg)
		}
	}
	return args, env, nil
}

// agentsMDOnly reports whether the folder has an AGENTS.md and no CLAUDE.md, when Claude Code reads the AGENTS.md.
func agentsMDOnly(dir string) bool {
	_, agents := os.Stat(filepath.Join(dir, "AGENTS.md"))
	_, claude := os.Lstat(filepath.Join(dir, "CLAUDE.md"))
	return agents == nil && errors.Is(claude, fs.ErrNotExist)
}

// repoSkillsPlugin makes a plugin of the repo's skills, how many it holds: each SKILL.md copied as it was checked, and
// its other files linked; a skill that may declare hooks, which would run as the account, or can't be read is left out.
func repoSkillsPlugin(skills, plugin string) (int, error) {
	entries, err := os.ReadDir(skills)
	if err != nil {
		return 0, nil //nolint:nilerr // the repo has no skills Claude Code could read either
	}
	n := 0
	for _, e := range entries {
		if n == maxRepoSkills {
			break
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		src := filepath.Join(skills, name)
		content, ok := readSkill(filepath.Join(src, "SKILL.md"))
		files, err := os.ReadDir(src)
		if !ok || err != nil {
			continue
		}
		dst := filepath.Join(plugin, "skills", name)
		if err := os.MkdirAll(dst, 0o700); err != nil {
			return n, err
		}
		if err := os.WriteFile(filepath.Join(dst, "SKILL.md"), content, 0o600); err != nil {
			return n, err
		}
		for _, f := range files {
			if f.Name() != "SKILL.md" { // Claude Code loads no SKILL.md or hooks nested in a skill's folder
				if err := os.Symlink(filepath.Join(src, f.Name()), filepath.Join(dst, f.Name())); err != nil {
					return n, err
				}
			}
		}
		n++
	}
	if n == 0 {
		return 0, nil
	}
	if err := os.MkdirAll(filepath.Join(plugin, ".claude-plugin"), 0o700); err != nil {
		return n, err
	}
	return n, os.WriteFile(filepath.Join(plugin, ".claude-plugin", "plugin.json"), []byte(`{"name":"repo"}`), 0o600)
}

// readSkill is a SKILL.md's content, unless its frontmatter may declare hooks, as any part a parser could take for it
// says or names them, or it can't be read whole.
func readSkill(path string) ([]byte, bool) {
	content, err := readWhole(path, maxSkillFileBytes)
	if err != nil {
		return nil, false
	}
	rest, ok := bytes.CutPrefix(bytes.TrimPrefix(content, []byte("\xef\xbb\xbf")), []byte("---"))
	if !ok {
		return content, true
	}
	if _, after, ok := bytes.Cut(rest, []byte("\n")); ok { // whatever else the opening line holds
		rest = after
	}
	short, _, _ := bytes.Cut(rest, []byte("---"))
	for _, front := range [][]byte{short, toDashLine(rest)} {
		var fields map[string]any
		if bytes.Contains(bytes.ToLower(front), []byte("hooks")) || yaml.Unmarshal(front, &fields) != nil {
			return nil, false
		}
		for k := range fields {
			if strings.EqualFold(k, "hooks") { // spelled with escapes
				return nil, false
			}
		}
	}
	return content, true
}

// toDashLine is what comes before the first line that is only ---, else all of it.
func toDashLine(b []byte) []byte {
	for i := 0; i < len(b); {
		line, _, _ := bytes.Cut(b[i:], []byte("\n"))
		if string(bytes.TrimSpace(line)) == "---" {
			return b[:i]
		}
		i += len(line) + 1
	}
	return b
}

// allowedMCPConfig is the folder's .mcp.json when its servers are the allowed ones; nil otherwise, or when it can't be
// read whole.
func allowedMCPConfig(dir, allowed string) []byte {
	content, err := readWhole(filepath.Join(dir, agent.MCPConfigFile), agent.MaxMCPConfigBytes)
	if err != nil {
		return nil
	}
	mcp, err := agent.ParseMCPConfig(content)
	if err != nil || len(mcp.Servers) == 0 || mcp.Digest != allowed || slices.Contains(mcp.Servers, "anorak") { // the runner's own, whose tools run unasked
		return nil
	}
	return content
}

// readWhole reads a regular file, through a link, of at most limit bytes.
func readWhole(path string, limit int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() { // a FIFO would hold the start forever
		return nil, fmt.Errorf("%s isn't a file", path)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // it may change between the two
	if err != nil {
		return nil, err
	}
	defer f.Close()
	content, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > limit {
		return nil, errors.New("too large")
	}
	return content, nil
}
