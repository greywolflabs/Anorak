// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"context"
	"path/filepath"
	"slices"
	"strings"

	"gitea.dev/modules/anorak/agent"
)

// maxNamedSkills bounds the skills context.loaded names; the rest are counted.
const maxNamedSkills = 50

// contextItems are the instruction files the thread loaded, and the skills and MCP servers it has at hand, as the
// turn starts. A list Codex doesn't answer is left out: what the turn loaded is a report, never a reason to fail it.
func (s *session) contextItems(ctx context.Context, home string, thread *ThreadResult) []agent.ContextItem {
	var items []agent.ContextItem
	for i, p := range thread.InstructionSources {
		item := agent.ContextItem{Kind: "instructions", Reason: "session_start", Order: i + 1, Confirmed: true}
		item.Path, item.Scope = place(p, thread.Cwd, home)
		items = append(items, item)
	}
	var skills SkillsListResult
	if s.conn.Call(ctx, MethodSkillsList, &SkillsListParams{Cwds: []string{thread.Cwd}}, &skills) == nil {
		named, counts := 0, map[string]int{}
		var order []string
		for _, entry := range skills.Data {
			for _, sk := range entry.Skills {
				if !sk.Enabled {
					continue
				}
				item := agent.ContextItem{Kind: "skill", Scope: skillScope(&sk)}
				if path, scope := place(sk.Path, thread.Cwd, home); scope == agent.ContextScopeRepo && item.Scope == agent.ContextScopeRepo {
					item.Path = path
				} else if agent.ValidContextName(sk.Name) {
					item.Name = sk.Name
				}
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
		}
		for _, scope := range order {
			items = append(items, agent.ContextItem{Kind: "skill", Scope: scope, Count: counts[scope]})
		}
	}
	cursor := ""
	for range 100 {
		var page MCPStatusResult
		if s.conn.Call(ctx, MethodMCPServerStats, &MCPStatusParams{ThreadID: thread.Thread.ID, Cursor: cursor}, &page) != nil {
			break
		}
		for _, srv := range page.Data {
			if !agent.ValidContextName(srv.Name) {
				continue
			}
			item := agent.ContextItem{Kind: "mcp", Name: srv.Name, Scope: agent.ContextScopeUser, Transport: "stdio"}
			if srv.PluginID != nil {
				item.Scope = agent.ContextScopePlugin
			}
			if srv.HTTPOrigin != nil {
				item.Transport = "http"
			}
			if srv.RuntimeStatus != nil {
				item.Status = *srv.RuntimeStatus
				item.Confirmed = item.Status == "connected"
			}
			items = append(items, item)
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		cursor = *page.NextCursor
	}
	return slices.DeleteFunc(items, func(item agent.ContextItem) bool { return !item.Valid() }) // as the server would refuse the batch
}

func skillScope(sk *Skill) string {
	switch {
	case sk.PluginID != nil:
		return agent.ContextScopePlugin
	case sk.Scope == "repo":
		return agent.ContextScopeRepo
	case sk.Scope == "system":
		return agent.ContextScopeSystem
	case sk.Scope == "admin":
		return agent.ContextScopeManaged
	}
	return agent.ContextScopeUser
}

// place is a file's path as the journal may name it, and its scope: in the repo, relative to it; in the Codex home,
// under ~/.codex; anywhere else, such as the admin's, its name alone, which never names a person.
func place(p, cwd, home string) (string, string) {
	p = filepath.Clean(p)
	if rel, ok := within(p, cwd); ok {
		return rel, agent.ContextScopeRepo
	}
	if rel, ok := within(p, home); ok {
		if filepath.Base(home) == ".codex" {
			return "~/.codex/" + rel, agent.ContextScopeUser
		}
		return "$CODEX_HOME/" + rel, agent.ContextScopeUser
	}
	return filepath.Base(p), agent.ContextScopeManaged
}

func within(p, root string) (string, bool) {
	if root == "" || !filepath.IsAbs(p) {
		return "", false
	}
	rel, err := filepath.Rel(filepath.Clean(root), p)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.ToSlash(rel), true
}

// flushContext hands the runner the context items begin found, in events of at most MaxContextItems, before the
// turn's first output.
func (s *session) flushContext() {
	s.mu.Lock()
	items := s.pendingContext
	s.pendingContext = nil
	s.mu.Unlock()
	for chunk := range slices.Chunk(items, agent.MaxContextItems) {
		s.emit(agent.KindContextLoaded, agent.ContextLoaded{Items: chunk})
	}
}
