// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// contextHookID is the InstructionsLoaded hook's: the instruction files the CLI loads once the session runs, as it
// reads files in nested folders or under a rule's paths. Those of the session's start load before any hook is
// registered, and get_context_usage names them instead.
const contextHookID = "anorak_instructions_loaded"

// usageTimeout bounds the wait for get_context_usage, which a turn doesn't need to start.
const usageTimeout = 5 * time.Second

// maxNamedSkills bounds the skills context.loaded names; the rest are counted.
const maxNamedSkills = 50

// contextState is the loop's account of what the session reported loading.
type contextState struct {
	usage  *ContextUsage // as the session started, or nil when the CLI didn't say
	cwd    string
	sent   bool              // the session's start went out
	order  int               // of the instruction files reported
	skills map[string]string // a skill's scope by name, for its calls
}

// startItems are what the session has as its first turn starts: the instruction files in its context, its skills, MCP
// servers and plugins. The CLI's own plugins and skills are the engine's.
func (c *contextState) startItems(init *SystemInit) []agent.ContextItem {
	c.cwd, c.sent, c.skills = init.Cwd, true, map[string]string{}
	var items []agent.ContextItem
	if c.usage != nil {
		for _, f := range c.usage.MemoryFiles {
			if !c.hostFile(f.Path) {
				items = append(items, c.instructions(f.Path, f.Type, "session_start"))
			}
		}
		counts, order := map[string]int{}, []string(nil)
		named := 0
		for _, sk := range c.usage.Skills.SkillFrontmatter {
			item := agent.ContextItem{Kind: "skill", Scope: skillScope(sk.Source)}
			if rel, ok := c.repoSkill(sk.Path, sk.Source); ok { // the host's copy of the repo's
				item.Scope, item.Path = agent.ContextScopeRepo, rel
			} else if rel, ok := within(sk.Path, c.cwd); ok && item.Scope == agent.ContextScopeRepo {
				item.Path = rel
			} else if agent.ValidContextName(sk.Name) {
				item.Name = sk.Name
			}
			c.skills[sk.Name] = item.Scope
			if item.Path == "" && item.Name == "" || named >= maxNamedSkills {
				if counts[item.Scope] == 0 {
					order = append(order, item.Scope)
				}
				counts[item.Scope]++
				continue
			}
			named++
			items = append(items, item)
		}
		for _, scope := range order {
			items = append(items, agent.ContextItem{Kind: "skill", Scope: scope, Count: counts[scope]})
		}
	}
	for _, srv := range init.MCPServers {
		if srv.Name == toolServerName {
			continue // Anorak's own
		}
		items = append(items, agent.ContextItem{Kind: "mcp", Name: srv.Name, Scope: mcpScope(srv.Source), Status: srv.Status, Confirmed: srv.Status == "connected"})
	}
	for _, p := range init.Plugins {
		if m := c.hostPath(p.Path); m != nil && m[1] == agent.ClaudeRepoSkills {
			continue // the host's, of the repo's skills
		}
		scope := agent.ContextScopePlugin
		if p.Path == "builtin" {
			scope = agent.ContextScopeSystem
		}
		items = append(items, agent.ContextItem{Kind: "plugin", Name: p.Name, Scope: scope})
	}
	return valid(items)
}

// hostDir matches what the host's launcher makes in a workspace's own folder for its turns.
var hostDir = regexp.MustCompile(`/claude/[0-9a-f]{32}/(` + regexp.QuoteMeta(agent.ClaudeAgentsMD) + `/CLAUDE\.md|` + regexp.QuoteMeta(agent.ClaudeRepoSkills) + `(?:/skills/(.+))?)$`)

func (c *contextState) hostPath(path string) []string {
	if _, inRepo := within(path, c.cwd); inRepo || !filepath.IsAbs(path) {
		return nil
	}
	return hostDir.FindStringSubmatch(filepath.ToSlash(path))
}

// hostFile reports whether the host made the instruction file, the CLAUDE.md that imports the repo's AGENTS.md.
func (c *contextState) hostFile(path string) bool {
	m := c.hostPath(path)
	return m != nil && strings.HasPrefix(m[1], agent.ClaudeAgentsMD+"/")
}

// repoSkill is the path in the repo of a skill the host copied into its plugin of them.
func (c *contextState) repoSkill(path, source string) (string, bool) {
	if m := c.hostPath(path); source == "plugin" && m != nil && m[2] != "" {
		return ".claude/skills/" + m[2], true
	}
	return "", false
}

// instructions is an instruction file the CLI loaded, named as the journal may name it: in the repo by its path there,
// in the CLI's configuration folder under ~/.claude, anywhere else by its name alone.
func (c *contextState) instructions(path, memoryType, reason string) agent.ContextItem {
	c.order++
	item := agent.ContextItem{Kind: "instructions", Reason: loadReasons[reason], Order: c.order, Confirmed: true}
	rel, inRepo := within(path, c.cwd)
	switch memoryType {
	case "Project":
		item.Scope = agent.ContextScopeRepo
		if !inRepo { // a folder above the repo's
			item.Scope, rel = agent.ContextScopeLocal, filepath.Base(path)
		}
	case "Local":
		item.Scope = agent.ContextScopeLocal
		if !inRepo {
			rel = filepath.Base(path)
		}
	case "Managed":
		item.Scope, rel = agent.ContextScopeManaged, filepath.Base(path)
	default:
		item.Scope, rel = agent.ContextScopeUser, filepath.Base(path)
		if _, after, ok := strings.Cut(filepath.ToSlash(path), "/.claude/"); ok {
			rel = "~/.claude/" + after
		}
	}
	item.Path = rel
	return item
}

// skillCall is a skill the agent called, which the CLI loads then.
func (c *contextState) skillCall(input json.Value) []agent.ContextItem {
	var in struct {
		Skill string `json:"skill"`
	}
	if json.Unmarshal(input, &in) != nil || !agent.ValidContextName(in.Skill) {
		return nil
	}
	scope, ok := c.skills[in.Skill]
	switch {
	case ok:
	case strings.Contains(in.Skill, ":"): // a plugin's, as "<plugin>:<skill>"
		scope = agent.ContextScopePlugin
	default:
		scope = agent.ContextScopeUser
	}
	return valid([]agent.ContextItem{{Kind: "skill", Name: in.Skill, Scope: scope, Reason: "skill_call", Confirmed: true}})
}

var loadReasons = map[string]string{"session_start": "session_start", "nested_traversal": "nested", "path_glob_match": "glob", "include": "include", "compact": "compact"}

func skillScope(source string) string {
	switch source {
	case "projectSettings":
		return agent.ContextScopeRepo
	case "localSettings":
		return agent.ContextScopeLocal
	case "plugin":
		return agent.ContextScopePlugin
	case "policySettings":
		return agent.ContextScopeManaged
	case "bundled", "builtin":
		return agent.ContextScopeSystem
	}
	return agent.ContextScopeUser
}

func mcpScope(source string) string {
	switch source {
	case "project", "dynamic": // the host passes the repo's allowed ones, beside Anorak's own
		return agent.ContextScopeRepo
	case "local":
		return agent.ContextScopeLocal
	case "plugin":
		return agent.ContextScopePlugin
	case "managed", "enterprise":
		return agent.ContextScopeManaged
	}
	return agent.ContextScopeUser // user, claudeai and the rest the account brings
}

func within(p, root string) (string, bool) {
	if root == "" || !filepath.IsAbs(p) {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// valid are the items the server takes: one it wouldn't would refuse the whole batch.
func valid(items []agent.ContextItem) []agent.ContextItem {
	return slices.DeleteFunc(items, func(item agent.ContextItem) bool { return !item.Valid() })
}

// emitContext hands the runner items in events of at most MaxContextItems.
func (s *session) emitContext(items []agent.ContextItem) {
	for chunk := range slices.Chunk(items, agent.MaxContextItems) {
		s.emit(agent.KindContextLoaded, agent.ContextLoaded{Items: chunk})
	}
}
