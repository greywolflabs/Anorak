// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"net/http"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakHome: signed out, / is the start page with its sign-in button and docs cards; signing in lands on the
// agents home for whom the instance lets use agents, with the repos they may run agents in, running tasks first; the
// git dashboard is at /user/dashboard for everyone.
func TestAnorakHome(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	page := func(session *TestSession, path string) string {
		t.Helper()
		return session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body.String()
	}
	const home, dashboard = `class="page-content agents-home"`, `class="page-content dashboard feeds"`
	startPage := MakeRequest(t, NewRequest(t, "GET", "/"), http.StatusOK).Body.String()
	for _, part := range []string{`class="home-btn primary" rel="nofollow" href="/user/login"`, `class="home-btn" href="/user/sign_up"`, `ai-workspace/"`, `pipelines/"`, `drive/"`, `agent-hosts/"`} {
		assert.Contains(t, startPage, part, "signed out")
	}
	assert.Contains(t, page(user2, "/"), dashboard, "agents off")

	enableAnorakAgents(t, 1)
	enableAnorakAgents(t, 2)
	connectAnorakEngine(t, 1, 2)
	req := NewRequestWithJSON(t, "POST", "/user2/repo1/agents", api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"})
	req.SetHeader("Idempotency-Key", "home")
	user2.MakeRequest(t, req, http.StatusCreated)
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 1, Title: "Fix the login form", Phase: agent.PhasePlan, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 2, LastAgentText: "Should it also lock after five tries?", Headline: "Asks: lock after five tries?", Replies: []string{"Yes", "No"}, RepliesLive: true, AskedMode: agent.PhasePlan,
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 2, Title: "What models do you use?", Phase: agent.PhasePlan, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 2, LastAgentText: "This one is quiet", AskedMode: agent.PhasePlan,
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 1, Index: 9, Title: "Add the retry", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 2, PRIndex: 3, Branch: "branch2", BaseBranch: "master", Headline: "Added the retry; waiting for your review", LastAgentText: "The retry is in.",
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 3, Title: "Broken turn", Phase: agent.PhaseBuild, Status: agent.StatusFailed, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 2, FailReason: "engine_failed", Headline: "Not the failure", StatusSince: timeutil.TimeStampNow(),
	}))

	body := page(user2, "/")
	assert.Contains(t, body, home)
	assert.Contains(t, body, "2 need you", "the question and the failure")
	assert.Contains(t, body, "1 running")
	assert.Contains(t, body, "Asks: lock after five tries?", "the agent's headline is the row's line")
	assert.NotContains(t, body, "Should it also lock after five tries?", "over the last message")
	assert.Contains(t, body, "What models do you use?")
	assert.NotContains(t, body, "This one is quiet", "Quiet rows show no line")
	assert.Contains(t, body, "Added the retry; waiting for your review", "a review row's headline")
	assert.Contains(t, body, ">PR #3</a>", "a review row links its pull request")
	assert.NotContains(t, body, "agents-inbox-eng", "every task runs on the default engine")
	assert.Contains(t, body, "Agent pull requests", "the side column lists the task's open pull request")
	anorak_service.ForgetAgentsPill(2) // an earlier test's hosts, kept in this process's cache
	assert.Contains(t, page(user2, "/user/dashboard"), "Agents ok", "the navbar pill, on any page")
	assert.Contains(t, body, "The turn failed: engine_failed", "a failure's line comes first")
	assert.NotContains(t, body, "Not the failure")
	assert.Contains(t, body, "Working…", "the queued task shows its step, not a headline")
	assert.Contains(t, body, `data-delete-url="/user2/repo2/agents/1/delete"`, "an idle task deletes from its menu")
	assert.NotContains(t, body, `data-delete-url="/user2/repo1/agents/1/delete"`, "the queued one doesn't")
	assert.NotContains(t, body, `data-text="Yes"`, "replies are the chat's")
	list, inbox, _ := strings.Cut(body, `id="agents-home-content"`) // the sidebar lists waiting tasks first
	assert.Contains(t, list, `agent-sidebar-count-pill">2</span>`, "the list's Needs you holds the inbox's")
	assert.NotContains(t, list, `href="/user2/repo2/agents/2"`, "a task that asks nothing leaves the top of the list")
	assert.Contains(t, list, `data-tooltip-content="2 need you">2</span>`, "repo2's count")
	assert.Contains(t, page(user2, "/user2/repo2/issues"), `id="repo-agents-waiting" data-tooltip-content="Tasks that need you">2</span>`, "the AI tab's count, the same tasks")
	_, recent, _ := strings.Cut(page(user2, "/user2/repo2/agents/sidebar?only=1"), ">Recent<")
	assert.Contains(t, recent, `href="/user2/repo2/agents/2"`, "the narrowed list's Recent keeps it")
	waiting, running := strings.Index(inbox, `href="/user2/repo2/agents/1"`), strings.Index(inbox, `href="/user2/repo1/agents/1"`)
	assert.Positive(t, waiting)
	assert.Greater(t, waiting, running, "running first, under the prompt box")
	assert.NotContains(t, body, `href="/user2/repo16"`, "no Agents unit")
	assert.Contains(t, body, `href="/user/settings/agents"`)
	assert.Contains(t, page(user2, "/user/dashboard"), dashboard)
	content := page(user2, "/user/agents/home")
	assert.Contains(t, content, `href="/user2/repo2/agents/1"`, "the content the page asks for again")
	assert.NotContains(t, content, home)
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusSeeOther) // signed out
	assert.Contains(t, body, `data-action="/user2/repo2/agents"`, "the prompt box starts on the repo of the latest task")
	assert.Contains(t, body, `<input type="hidden" name="issues" value="" autocomplete="off">`)
	assert.Contains(t, page(user2, "/?issue=user2/repo2%231&issue=%231"), `name="issues" value="[{&#34;id&#34;:4,&#34;number&#34;:1,&#34;repo&#34;:&#34;user2/repo2&#34;`, "Start a task's issue, and no #N without a repo")
	assert.Contains(t, content, `id="agents-home-composer"`)
	assert.NotContains(t, content, `id="agents-home-text"`, "a refresh hands the kept box only its repos")
	assert.Contains(t, content, `data-repos="[{&#34;id&#34;:`)
	assert.Contains(t, body, `data-url="/user/agents/sidebar?sel=0&at="`, "the workspace sidebar, with no task open")
	assert.Contains(t, body, `class="agent-sidebar-new" href="/" data-all-href="/" aria-current="page"`, "New task is Home's prompt box")
	assert.Contains(t, body, `data-open-url="/user2/repo2/agents/sidebar/open"`, "the repos are the sidebar's")
	assert.Contains(t, body, `href="/repo/create"`)
	assert.NotContains(t, content, `href="/repo/create"`, "and left the side column")
	rows := page(user2, "/user/agents/sidebar")
	assert.Contains(t, rows, `<span class="agent-sidebar-where gt-ellipsis">repo2 · `, "a row names its repo")
	assert.NotContains(t, rows, `aria-current="page"`, "no task open")
	assert.Contains(t, page(user2, "/user/agents/sidebar/search?q=login"), `data-title="Fix the login form"`)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo2/agents/2/pin", nil), http.StatusOK)
	assert.Contains(t, page(user2, "/user/agents/sidebar"), `data-unpin-url="/user2/repo2/agents/2/unpin"`, "a pin heads the list")
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusSeeOther) // signed out
	assert.Contains(t, page(user2, "/user2/repo1/agents"), "data-only", "the AI tab narrows the list")
	page(user2, "/")
	assert.NotContains(t, page(user2, "/user2/repo1/agents/all"), "data-only", "Home shows every repo again, so a task opened from it keeps the list")

	start := func(session *TestSession, status int) (answer shared_anorak.StartAnswer) {
		t.Helper()
		DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start"), status), &answer)
		return answer
	}
	answer := start(user2, http.StatusOK)
	assert.Equal(t, []string{"claude", "master", ""}, []string{answer.Engines[0].Name, answer.BaseBranch, answer.Error})
	assert.True(t, answer.Engines[0].Connected)
	assert.NotEmpty(t, answer.Engines[0].Models, "which name the agents' models")
	require.Len(t, answer.Agents, 1, "Home gave user2 a starter agent")
	assert.Equal(t, api.AgentTaskAgent{ID: answer.Agents[0].ID, Name: "Claude", Engine: "claude"}, *answer.Agents[0])
	user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), user5, perm_model.AccessModeWrite))
	unmapped := start(loginUser(t, "user5"), http.StatusOK)
	assert.Empty(t, unmapped.Engines, "the host's engines stay hidden from whom it doesn't list")
	assert.Equal(t, "not_mapped", unmapped.Error)
	req = NewRequestWithJSON(t, "POST", "/user2/repo1/agents", map[string]any{"text": "Add a retry", "base_branch": "master", "agent": answer.Agents[0].ID, "mode": "plan", "title": "", "attachments": []string{}})
	req.SetHeader("Idempotency-Key", "home-box")
	resp := user2.MakeRequest(t, req, NoExpectedStatus) // what Home's box sends: no title, the default branch, the chip's agent
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	_, err := db.GetEngine(ctx).Where("owner_id = ?", 2).Delete(new(anorak_model.AgentConnection))
	require.NoError(t, err)
	answer = start(user2, http.StatusOK)
	assert.Equal(t, []string{"not_connected", "/user/settings/agents"}, []string{answer.Error, answer.Link})
	assert.False(t, answer.Engines[0].Connected)
	body = page(user2, "/")
	assert.Contains(t, body, "you aren&#39;t signed in to Claude on the agent host", "a queued task says why its host can't start it")
	assert.Contains(t, body, "isn&#39;t signed in on")
	assert.Contains(t, body, "2 tasks paused", "the banner counts both of user2's queued tasks")

	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), perm_model.AccessModeRead))
	start(user4, http.StatusNotFound)  // reads repo1, can't run its agents
	anorak_service.ForgetAgentsPill(4) // an earlier test's hosts, kept in this process's cache
	assert.NotContains(t, page(user4, "/user/agents/pill"), "agents-pill", "no host to sign in on, no pill")
	body = page(user4, "/")
	assert.Contains(t, body, home)
	assert.NotContains(t, body, "Add dark mode", "user4 reads repo1 but can't write to it")
	assert.NotContains(t, page(user4, "/user/agents/sidebar/search?q=dark"), "Add dark mode", "nor finds it")
	assert.Contains(t, page(user4, "/user/dashboard"), `href="/user/dashboard"`, "switching back to oneself stays on the dashboard")

	repo1 := &repo_model.Repository{ID: 1, IsArchived: true}
	_, err = db.GetEngine(ctx).ID(1).Cols("is_archived").Update(repo1)
	require.NoError(t, err)
	assert.NotContains(t, page(user2, "/"), "Add dark mode", "an archived repo runs no agents")

	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 1, anorak_model.AgentPolicyOwner))
	assert.Contains(t, page(user2, "/"), dashboard, "the policy leaves user2 out")
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar/search?q=login"), http.StatusNotFound)
	assert.Contains(t, page(user2, "/user/dashboard"), dashboard)
}
