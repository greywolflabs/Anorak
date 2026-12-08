// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"testing"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
)

// TestAnorakRepoContext: AI → Tasks lists the files on the default branch that the engines read, linked, with an
// .mcp.json's server names and never what they run, also to an anonymous reader of a public repo.
func TestAnorakRepoContext(t *testing.T) {
	onGiteaRun(t, testAnorakRepoContext)
}

func testAnorakRepoContext(t *testing.T, _ *url.URL) {
	enableAnorakAgents(t, 1)
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	testCreateFileInBranch(t, user2, repo1, createFileInBranchOptions{OldBranch: "master"}, map[string]string{
		"AGENTS.md":                       "# agents",
		"web/CLAUDE.md":                   "# web",
		".claude/skills/release/SKILL.md": "---\nname: release\n---",
		".claude/skills/README.md":        "not a skill",
		".mcp.json":                       `{"mcpServers":{"github":{"command":"secret-runner","args":["--token","hunter2"]}}}`,
		"docs/other.md":                   "# other",
	})
	for _, session := range []*TestSession{loginUser(t, "user2"), emptyTestSession(t)} {
		card := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all"), http.StatusOK).Body).Find(".repo-agents-context")
		text := card.Text()
		for _, path := range []string{"AGENTS.md", "web/CLAUDE.md", ".claude/skills/release", ".mcp.json"} {
			assert.Equal(t, 1, card.Find(`a[href="/user2/repo1/src/branch/master/`+path+`"]`).Length(), path)
		}
		assert.Contains(t, text, "MCP servers: github")
		assert.NotContains(t, text, "secret-runner")
		assert.NotContains(t, text, "hunter2")
		assert.NotContains(t, text, "README.md")
		assert.NotContains(t, text, "other.md")
	}
}
