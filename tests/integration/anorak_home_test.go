// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	gitea_context "gitea.dev/services/context"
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
		HeadSeq: 4, NoticeSeq: 4, FoldVersion: 3, LastAgentText: "Should it also lock after five tries?", Headline: "Asks: lock after five tries?", Replies: []string{"Yes", "No"}, RepliesLive: true, AskedMode: agent.PhasePlan,
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 2, Title: "What models do you use?", Phase: agent.PhasePlan, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 3, LastAgentText: "This one is quiet", AskedMode: agent.PhasePlan,
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 1, Index: 9, Title: "Add the retry", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 3, PRIndex: 3, Branch: "branch2", BaseBranch: "master", Headline: "Added the retry; waiting for your review", LastAgentText: "The retry is in.",
	}))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 3, Title: "Broken turn", Phase: agent.PhaseBuild, Status: agent.StatusFailed, CreatorID: 2, DriverID: 2, Engine: "claude",
		FoldVersion: 3, FailReason: "engine_failed", Headline: "Not the failure", StatusSince: timeutil.TimeStampNow(),
	}))

	body := page(user2, "/")
	assert.Contains(t, body, home)
	list, content, _ := strings.Cut(body, `id="agents-home-content"`)
	assert.Contains(t, content, `<h1 class="agents-home-ask" id="agents-home-ask" data-live-keep data-ask="What should we build in %s?" data-ask-any="What should we build?">What should we build in repo2?</h1>`, "the question names the box's repo")
	for _, gone := range []string{"agents-inbox", "agents-home-head", "Working…", `href="/user2/repo2/agents/1"`} {
		assert.NotContains(t, content, gone, "no inbox and no title row: the task list is the one list of tasks")
	}
	assert.NotContains(t, content, "agents-home-need", "nothing waits for an approval or a sign-in")
	assert.Contains(t, content, `aria-controls="agents-home-overview" aria-expanded="false"><svg`, "Overview's tab, closed until the page says otherwise")
	assert.NotContains(t, content, "agents-home-cnt", "and no number on it")
	assert.NotContains(t, content, "agents-home-nostart", "a repo with a branch keeps the prompt box")
	assert.Contains(t, content, "Agent pull requests", "Overview lists the task's open pull request")
	anorak_service.ForgetAgentsPill(2) // an earlier test's hosts, kept in this process's cache
	assert.Contains(t, page(user2, "/user/dashboard"), "Agents ok", "the navbar pill, on any page")
	assert.Contains(t, list, `agent-sidebar-count-pill">2</span>`, "the list's Needs you: the question and the failure")
	assert.NotContains(t, list, `href="/user2/repo2/agents/2"`, "a task that asks nothing leaves the top of the list")
	assert.Contains(t, list, `data-tooltip-content="2 need you">2</span><span class="tw-sr-only" id="agent-repo-needs-2">2 need you</span>`, "repo2's count, and what its name's button says of it")
	assert.Contains(t, list, `data-title="Fix the login form" data-tooltip-content="your turn · Asks: lock after five tries?"`, "a waiting row's hover text: what it waits for, then the agent's headline")
	assert.Contains(t, list, `data-title="Broken turn" data-tooltip-content="failed · Not the failure"`)
	assert.Contains(t, list, `data-delete-url="/user2/repo2/agents/1/delete"`, "an idle task deletes from its menu")
	assert.Contains(t, list, `data-stop-url="/user2/repo1/agents/1/stop"`, "a queued one stops from it")
	assert.NotContains(t, list, `data-stop-url="/user2/repo2/agents/1/stop"`, "an idle one doesn't")
	assert.NotContains(t, page(user2, "/user2/repo2/issues"), "repo-agents-waiting", "no AI tab, so no count of its own")
	assert.NotContains(t, body, `href="/user2/repo16"`, "no Agents unit")
	assert.Contains(t, body, `href="/user/settings/agents"`)
	assert.Contains(t, page(user2, "/user/dashboard"), dashboard)
	content = page(user2, "/user/agents/home")
	assert.Contains(t, content, `id="agents-home-overview"`, "the content the page asks for again")
	assert.NotContains(t, content, home)
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusSeeOther) // signed out
	assert.Contains(t, body, `data-action="/user2/repo2/agents"`, "the prompt box starts on the repo of the latest task")
	assert.Contains(t, body, `<input type="hidden" name="issues" value="" autocomplete="off">`)
	assert.Contains(t, page(user2, "/?issue=user2/repo2%231&issue=%231"), `name="issues" value="[{&#34;id&#34;:4,&#34;number&#34;:1,&#34;repo&#34;:&#34;user2/repo2&#34;`, "Start a task's issue, and no #N without a repo")
	assert.Contains(t, content, `id="agents-home-composer"`)
	assert.NotContains(t, content, `id="agents-home-text"`, "a refresh hands the kept box only its repos")
	assert.Contains(t, content, `data-repos="[{&#34;id&#34;:`)
	assert.Contains(t, body, `data-url="/user/agents/sidebar?sel=0&at="`, "the workspace sidebar, with no task open")
	assert.Contains(t, body, `class="agent-sidebar-new" href="/" aria-current="page"`, "New task is Home's prompt box")
	assert.Contains(t, body, `data-open-url="/user2/repo2/agents/sidebar/open"`, "the repos are the sidebar's")
	assert.Contains(t, body, `href="/repo/create"`)
	assert.NotContains(t, content, `href="/repo/create"`, "and left the side column")
	rows := page(user2, "/user/agents/sidebar")
	assert.Contains(t, rows, `<span class="agent-sidebar-where gt-ellipsis"><span class="repo-sq repo-c-grey" aria-hidden="true" data-tooltip-content="repo2"></span>repo2 · `, "a row names its repo, grey until picked")
	assert.NotContains(t, rows, `aria-current="page"`, "no task open")
	assert.Contains(t, page(user2, "/user/agents/sidebar/search?q=login"), `data-title="Fix the login form"`)
	assert.Contains(t, list, `class="agent-sidebar-item agent-sidebar-task agent-sidebar-two agent-sidebar-unread" href="/user2/repo2/agents/1"`, "the agent answered and user2 hasn't looked")
	assert.Contains(t, list, `class="agent-unread-dot" data-tooltip-content="Has tasks with new activity"`, "repo2, closed, holds it")
	assert.Contains(t, page(user2, "/user/agents/sidebar/search?q=login"), "agent-sidebar-unread", "and in search results")
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/1/seen", map[string]string{"seq": "4"}), http.StatusNoContent)
	assert.NotContains(t, page(user2, "/user/agents/sidebar"), "agent-unread-dot", "seen")
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo2/agents/2/pin", nil), http.StatusOK)
	assert.Contains(t, page(user2, "/user/agents/sidebar"), `data-unpin-url="/user2/repo2/agents/2/unpin"`, "a pin heads the list")
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusSeeOther) // signed out

	// the navbar's Ai mark, in the logo's place: for whom Home is, with the sidebar's count, naming the page's repo where they may run agents
	const aiCount = `class="navbar-ai-count" data-count="2" aria-hidden="true">2</span><span class="tw-sr-only">, 2 tasks need you</span>`
	assert.NotContains(t, startPage, "navbar-ai", "signed out")
	assert.Contains(t, startPage, `<a class="item" id="navbar-logo" href="/"`, "the plain logo")
	assert.Contains(t, body, `<a class="item navbar-ai active" id="navbar-logo" href="/" aria-current="page">`, "lit on Home")
	assert.Contains(t, body, `</svg><span class="tw-sr-only">AI</span>`, "named AI")
	assert.Contains(t, body, aiCount, "the sidebar's and the title's 2")
	assert.Contains(t, body, `<span class="agent-list-tab-count"><span `+aiCount, "the hidden task list's tab carries it too")
	board := page(user2, "/user/dashboard")
	assert.Contains(t, board, `<a class="item navbar-ai" id="navbar-logo" href="/">`, "on every page")
	assert.Equal(t, 1, strings.Count(board, "navbar-ai\""), "no logo or phone button besides")
	assert.Contains(t, board, aiCount)
	assert.Contains(t, page(user2, "/user2/repo2/issues"), `<a class="item navbar-ai" id="navbar-logo" href="/?repo=user2/repo2">`, "from a repo's page it names the repo")
	assert.Contains(t, page(user2, "/user/agents/needs-you"), aiCount, "the count the pages ask for again")
	repoPage := page(user2, "/user2/repo1/agents/all") // a repo's workspace page lists and counts every repo
	assert.Contains(t, repoPage, `agent-sidebar-count-pill">2</span>`)
	assert.Contains(t, repoPage, aiCount)
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/needs-you"), http.StatusSeeOther) // signed out

	// Home picks the repo ?repo= names and opens its group, whatever the session remembers; a name Home doesn't offer is ignored
	const repo1Group, repo1Open = ` data-open-url="/user2/repo1/agents/sidebar/open"`, `aria-expanded="true" data-forced`
	picked := page(user2, "/?repo=user2/repo1")
	assert.Contains(t, picked, `data-action="/user2/repo1/agents"`, "over the latest task's repo")
	assert.Contains(t, picked, repo1Open+repo1Group)
	assert.Contains(t, picked, `data-url="/user/agents/home?repo=user2%2frepo1"`, "which the refreshes keep")
	assert.Contains(t, picked, `data-url="/user/agents/sidebar?sel=0&at=&repo=user2%2frepo1&opened=1"`)
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/open", map[string]string{"open": "false"}), http.StatusNoContent)
	assert.Contains(t, page(user2, "/user/agents/sidebar?repo=user2/repo1"), `aria-expanded="false"`+repo1Group, "closed by hand, it stays closed on that page")
	assert.Contains(t, page(user2, "/?repo=user2/repo1"), repo1Open+repo1Group, "and opens again on coming from the repo")
	issued := page(user2, "/?issue=user2/repo1%231") // an issue's Start a task picks the issue's repo, as ?repo= does
	assert.Contains(t, issued, `data-action="/user2/repo1/agents"`)
	assert.Contains(t, issued, repo1Open+repo1Group)
	assert.Contains(t, issued, `data-url="/user/agents/home?repo=user2%2frepo1"`)
	both := page(user2, "/?repo=user2/repo1&issue=user2/repo2%231")
	assert.Contains(t, both, `data-action="/user2/repo1/agents"`, "?repo= wins over the issue's repo")
	assert.Contains(t, both, `&#34;repo&#34;:&#34;user2/repo2&#34;,&#34;repo_id&#34;:2`, "and the issue stays attached")
	loose := page(user2, "/?branch=branch2&path=README.md&pipeline=1")
	assert.Contains(t, loose, `data-action="/user2/repo2/agents"`, "the branch and the prefills need ?repo=")
	assert.Contains(t, loose, `<input type="hidden" name="base_branch" value="master">`)
	assert.Contains(t, loose, `(/ to focus)"></textarea>`, "an empty box")
	ignored := func(name string) {
		t.Helper()
		body := page(user2, "/?repo="+name)
		assert.Contains(t, body, `data-action="/user2/repo2/agents"`, name)
		assert.NotContains(t, body, "data-forced", name)
	}
	for _, name := range []string{"nope", "user2/", "/repo1", "user2/repo1/x", "user2/nope", "user2/repo16", "user10/repo6"} { // not a name, not there, no Agents unit, not theirs to read
		ignored(name)
	}
	for _, c := range []struct {
		col        string
		val, reset any
	}{{"is_empty", true, false}, {"is_mirror", true, false}, {"default_branch", "", "master"}} {
		_, err := db.GetEngine(ctx).Table("repository").Where("id = 1").Update(map[string]any{c.col: c.val})
		require.NoError(t, err)
		ignored("user2/repo1")
		_, err = db.GetEngine(ctx).Table("repository").Where("id = 1").Update(map[string]any{c.col: c.reset})
		require.NoError(t, err)
	}
	store := &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 1, CreatedFor: 2}
	require.NoError(t, db.Insert(ctx, store))
	ignored("user2/repo1") // a pipeline store of an older version, not converted yet
	_, err := db.DeleteByID[anorak_model.PipelineRepo](ctx, store.ID)
	require.NoError(t, err)
	admin := loginUser(t, "user1")
	assert.NotContains(t, page(admin, "/"), repo1Group, "not among the admin's own repos")
	picked = page(admin, "/?repo=user2/repo1")
	assert.Contains(t, picked, `data-action="/user2/repo1/agents"`, "a repo outside Home's list that they may run agents in")
	assert.Contains(t, picked, repo1Open+repo1Group)
	assert.Contains(t, picked, `&#34;name&#34;:&#34;user2/repo1&#34;`, "which the box lists")
	asked := &anorak_model.AgentTask{
		OwnerID: 2, RepoID: 2, Index: 10, Title: "Admin's question", Phase: agent.PhasePlan, Status: agent.StatusNeedsYou, CreatorID: 1, DriverID: 1, Engine: "claude",
		FoldVersion: 3, Headline: "Asks the admin", AskedMode: agent.PhasePlan,
	}
	require.NoError(t, db.Insert(ctx, asked))
	adminHome := page(admin, "/") // a waiting task outside Home's list is in the task list, and the counts agree
	adminList, _, _ := strings.Cut(adminHome, `id="agents-home-content"`)
	assert.Contains(t, adminList, `href="/user2/repo2/agents/10"`)
	assert.Contains(t, adminHome, `&#34;note&#34;:&#34;1 needs you&#34;`, "the prompt box's repo says so too")
	assert.Contains(t, adminList, `agent-sidebar-count-pill">1</span>`)
	assert.Contains(t, adminHome, `class="navbar-ai-count" data-count="1" aria-hidden="true">1</span>`)
	_, err = db.DeleteByID[anorak_model.AgentTask](ctx, asked.ID)
	require.NoError(t, err)
	anorak_service.ForgetNeedsYouCount(1)

	start := func(session *TestSession, status int) (answer shared_anorak.StartAnswer) {
		t.Helper()
		DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start"), status), &answer)
		return answer
	}
	answer := start(user2, http.StatusOK)
	assert.Equal(t, []string{"claude", "master", ""}, []string{answer.Engines[0].Name, answer.BaseBranch, answer.Error})
	assert.Subset(t, answer.Branches, []string{"master", "branch2"}, "what the branch chip lists")
	assert.Equal(t, "How is repo1 put together?", answer.Suggestions[len(answer.Suggestions)-1].Title, "the suggestions, a question last")
	branchOf := func(query string) string {
		t.Helper()
		var named shared_anorak.StartAnswer
		DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/start?"+query), http.StatusOK), &named)
		return named.BaseBranch
	}
	assert.Equal(t, []string{"branch2", "master"}, []string{branchOf("branch=branch2"), branchOf("branch=nope")}, "a re-read keeps the box's branch while it exists")
	newer := make([]*git_model.Branch, 500) // the default branch past the chip's first 500
	for i := range newer {
		newer[i] = &git_model.Branch{RepoID: 1, Name: fmt.Sprintf("zz-%03d", i), CommitID: "65f1bf27bc3bf70f64657658635e66094edbcb4d", PusherID: 2, CommitTime: timeutil.TimeStampNow()}
	}
	require.NoError(t, db.Insert(ctx, newer))
	answer = start(user2, http.StatusOK)
	assert.Equal(t, []any{"master", 501, "master"}, []any{answer.BaseBranch, len(answer.Branches), answer.Branches[500]})
	_, err = db.GetEngine(ctx).Where("repo_id = 1 AND name LIKE 'zz-%'").Delete(new(git_model.Branch))
	require.NoError(t, err)
	assert.True(t, answer.Engines[0].Connected)
	assert.NotEmpty(t, answer.Engines[0].Models, "which name the agents' models")
	require.Len(t, answer.Agents, 1, "Home gave user2 a starter agent")
	assert.Equal(t, api.AgentTaskAgent{ID: answer.Agents[0].ID, Name: "Claude", Engine: "claude"}, *answer.Agents[0])
	user5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), user5, perm_model.AccessModeWrite))
	unmapped := start(loginUser(t, "user5"), http.StatusOK)
	assert.Empty(t, unmapped.Engines, "the host's engines stay hidden from whom it doesn't list")
	assert.Empty(t, unmapped.Suggestions, "nothing to suggest where no task can start")
	assert.Equal(t, "not_mapped", unmapped.Error)
	req = NewRequestWithJSON(t, "POST", "/user2/repo1/agents", map[string]any{"text": "Add a retry", "base_branch": "master", "agent": answer.Agents[0].ID, "mode": "plan", "title": "", "attachments": []string{}})
	req.SetHeader("Idempotency-Key", "home-box")
	resp := user2.MakeRequest(t, req, NoExpectedStatus) // what Home's box sends: no title, the default branch, the chip's agent
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	_, err = db.GetEngine(ctx).Where("owner_id = ?", 2).Delete(new(anorak_model.AgentConnection))
	require.NoError(t, err)
	answer = start(user2, http.StatusOK)
	assert.Equal(t, []string{"not_connected", "/user/settings/agents"}, []string{answer.Error, answer.Link})
	assert.False(t, answer.Engines[0].Connected)
	body = page(user2, "/")
	assert.Contains(t, body, "isn&#39;t signed in on")
	assert.Contains(t, body, "2 tasks paused", "the banner counts both of user2's queued tasks")

	require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), perm_model.AccessModeRead))
	start(user4, http.StatusNotFound)  // reads repo1, can't run its agents
	anorak_service.ForgetAgentsPill(4) // an earlier test's hosts, kept in this process's cache
	assert.NotContains(t, page(user4, "/user/agents/pill"), "agents-pill", "no host to sign in on, no pill")
	for _, c := range []struct {
		header, value string
		clears        bool
	}{{"Accept", "*/*", false}, {"Upgrade", "websocket", false}, {"Accept", "text/html,*/*;q=0.8", true}} {
		req := NewRequest(t, "GET", "/user/agents/pill").SetHeader(c.header, c.value).SetHeader("Cookie", gitea_context.CookieNameFlash+"=success%3DSaved")
		cookies := strings.Join(user4.MakeRequest(t, req, http.StatusOK).Header().Values("Set-Cookie"), "\n")
		assert.Equal(t, c.clears, strings.Contains(cookies, gitea_context.CookieNameFlash), "a page's own request leaves the message for the next page load, %s: %s", c.header, c.value)
	}
	body = page(user4, "/")
	assert.Contains(t, body, home)
	assert.NotContains(t, body, "Add dark mode", "user4 reads repo1 but can't write to it")
	assert.NotContains(t, page(user4, "/user/agents/sidebar/search?q=dark"), "Add dark mode", "nor finds it")
	assert.Contains(t, page(user4, "/user2/repo1/issues"), `<a class="item navbar-ai" id="navbar-logo" href="/">`, "the Ai mark names no repo they can't run agents in")
	assert.NotContains(t, page(user4, "/?repo=user2/repo1"), "data-forced", "nor does Home pick it")
	mustChange := &user_model.User{ID: 4, MustChangePassword: true}
	require.NoError(t, user_model.UpdateUserCols(ctx, mustChange, "must_change_password"))
	assert.NotContains(t, page(user4, "/user/settings/change_password"), "navbar-ai", "no links while the password must change")
	mustChange.MustChangePassword = false
	require.NoError(t, user_model.UpdateUserCols(ctx, mustChange, "must_change_password"))
	assert.Contains(t, page(user4, "/user/dashboard"), `href="/user/dashboard"`, "switching back to oneself stays on the dashboard")

	repo1 := &repo_model.Repository{ID: 1, IsArchived: true}
	_, err = db.GetEngine(ctx).ID(1).Cols("is_archived").Update(repo1)
	require.NoError(t, err)
	assert.NotContains(t, page(user2, "/"), "Add dark mode", "an archived repo runs no agents")
	assert.NotContains(t, page(user2, "/?repo=user2/repo1"), "data-forced", "nor is picked")
	enableAnorakAgents(t, 4) // user5's only repo, once repo1 is archived, has no commits: Home says why it has no box
	_, err = db.GetEngine(ctx).Table("repository").Where("id = 4").Update(map[string]any{"is_empty": true})
	require.NoError(t, err)
	empty := page(loginUser(t, "user5"), "/")
	assert.Contains(t, empty, `<div id="agents-home-composer" class="tw-hidden"`)
	assert.Contains(t, empty, `repo4 has no commits yet, so a task has no branch to start from. <a href="/user5/repo4">Add a first commit to repo4</a>`)
	assert.Contains(t, empty, `>What should we build?</h1>`, "no repo for the question to name")
	_, err = db.GetEngine(ctx).Table("repository").Where("id = 4").Update(map[string]any{"is_empty": false, "default_branch": ""})
	require.NoError(t, err)
	assert.NotContains(t, page(loginUser(t, "user5"), "/"), "agents-home-nostart", "commits without a default branch aren't an empty repo")
	_, err = db.GetEngine(ctx).Table("repository").Where("id = 4").Update(map[string]any{"default_branch": "master"})
	require.NoError(t, err)

	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 1, anorak_model.AgentPolicyOwner))
	assert.Contains(t, page(user2, "/"), dashboard, "the policy leaves user2 out")
	assert.NotContains(t, page(user2, "/user/dashboard"), "navbar-ai", "and shows them the plain logo")
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/needs-you"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/home"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar"), http.StatusNotFound)
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/sidebar/search?q=login"), http.StatusNotFound)
	assert.Contains(t, page(user2, "/user/dashboard"), dashboard)
}
