// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSidebarAcrossRepos lists the doer's tasks of every repo they may run agents in, and their pins of every
// repo they may read, each row acting on its own repo; the AI tab narrows the list to its repo until Show all.
func TestAnorakSidebarAcrossRepos(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	for _, repo := range []int64{1, 2, 4} { // repo4 is user5's: user2 only reads it
		enableAnorakAgents(t, repo)
	}
	for _, task := range []*anorak_model.AgentTask{
		{RepoID: 1, Index: 7, Title: "Fix the build", Status: agent.StatusIdle},
		{RepoID: 2, Index: 1, Title: "Private plan", Status: agent.StatusPlanReady},
		{RepoID: 2, Index: 2, Title: "Older private task", Status: agent.StatusDone},
		{RepoID: 4, Index: 1, Title: "Not mine to run", Status: agent.StatusIdle},
		{RepoID: 4, Index: 2, Title: "Pinned elsewhere", Status: agent.StatusDone, OwnerID: 5, DriverID: 5},
	} {
		task.Phase, task.WorkspaceMode = agent.PhaseBuild, agent.WorkspaceWorktree
		if task.DriverID == 0 {
			task.OwnerID, task.DriverID = 2, 2
		}
		require.NoError(t, db.Insert(t.Context(), task))
	}
	require.NoError(t, anorak_model.PinAgentTask(t.Context(), 2, 4, 2))
	require.NoError(t, anorak_model.PinAgentTask(t.Context(), 2, 2, 1))
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	get := func(session *TestSession, path string) string {
		return session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body.String()
	}

	all := get(user2, "/user2/repo1/agents/sidebar")
	assert.Contains(t, all, `href="/user2/repo2/agents/1" data-title="Private plan"`, "another repo's task waiting on the doer")
	assert.Contains(t, all, `data-rename-url="/user2/repo2/agents/1/title"`, "acting on its own repo")
	assert.Contains(t, all, `<span class="agent-sidebar-where gt-ellipsis">repo2 · `)
	assert.Contains(t, all, ` · <span class="agent-sidebar-waits">plan</span>`, "a pin waiting on the doer says why")
	assert.Contains(t, all, `Needs you <span class="agent-sidebar-count-pill">1</span>`, "counted as Home counts it, though pinned")
	assert.NotContains(t, all, "Not mine to run", "not in a repo where the doer can't run agents")
	assert.Contains(t, all, `href="/user5/repo4/agents/2" data-title="Pinned elsewhere" data-unpin-url="/user5/repo4/agents/2/unpin"`, "a pin of a repo the doer reads, no rename")
	assert.Contains(t, all, `data-open-url="/user2/repo2/agents/sidebar/open"`)
	assert.Contains(t, all, `href="/user2/repo1/agents/shell"`, "the page's repo opened, with its parts")
	assert.NotContains(t, all, "Older private task", "a closed repo shows no tasks")

	search := func(query string) string { return get(user2, "/user2/repo1/agents/sidebar/search?"+query) }
	assert.Contains(t, search("q=older"), `href="/user2/repo2/agents/2"`, "search reaches every repo")
	assert.NotContains(t, search("q=older&only=1"), "Older private task")
	assert.NotContains(t, search("q=mine"), "Not mine to run")
	assert.Contains(t, search("q=older"), `<div class="agent-sidebar-history">`, "and the tasks found by what was said")
	assert.NotContains(t, search("q=o"), "agent-sidebar-history", "from two characters on")
	assert.Contains(t, search("q=zz&only=1"), `<p class="agent-sidebar-history-scope">Only repo1.`, "narrowed, it says so")

	assert.NotContains(t, get(user2, "/user2/repo1/agents/all"), `<div class="agent-sidebar-only">`, "every repo until the AI tab narrows it")
	assert.Contains(t, get(user2, "/user2/repo1/agents"), `<div class="agent-sidebar-only">`, "the AI tab narrows its own page")
	narrowed := get(user2, "/user2/repo1/agents/all")
	_, box, _ := strings.Cut(narrowed, `<div class="agent-sidebar-only">`)
	box, rest, above := strings.Cut(box, `data-title="Fix the build"`)
	assert.True(t, above, "the repo's box tops its tasks")
	assert.Contains(t, box, `<span class="agent-sidebar-owner">user2/</span>repo1</span><button type="button" class="agent-sidebar-show-all"`)
	assert.Contains(t, box, `href="/user2/repo1/agents/shell"`, "with its parts")
	assert.NotContains(t, rest, "agent-sidebar-repo-group", "the repo shows once")
	_, box, _ = strings.Cut(get(user2, "/user2/repo1/agents/shell"), `<div class="agent-sidebar-only">`)
	assert.Contains(t, box, `href="/user2/repo1/agents/shell" class="active" aria-current="page"`, "marking the open page")
	assert.Contains(t, narrowed, " data-only data-search-url=", "its script refreshes it narrowed")
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar?only=1"), `<div class="agent-sidebar-only">`, "and the box comes with it")
	assert.NotContains(t, narrowed, "Private plan")
	assert.NotContains(t, get(user2, "/user2/repo2/agents/all"), `<div class="agent-sidebar-only">`, "another repo's page keeps every repo")
	assert.NotContains(t, get(user2, "/user2/repo1/agents/sidebar"), `<div class="agent-sidebar-only">`, "a refresh keeps what its page shows")
	user4.MakeRequest(t, NewRequest(t, "POST", "/user2/repo1/agents/sidebar/all"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "POST", "/user2/repo1/agents/sidebar/all"), http.StatusNoContent)
	assert.NotContains(t, get(user2, "/user2/repo1/agents/all"), `<div class="agent-sidebar-only">`)

	user2.MakeRequest(t, NewRequest(t, "POST", "/user2/repo2/agents/sidebar/open"), http.StatusBadRequest)
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user5/repo4/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNotFound)
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar"), `href="/user2/repo2/agents/2"`, "an opened repo shows its tasks")
}
