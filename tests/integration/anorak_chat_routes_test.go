// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakChatRoutes drives a task through the web routes the chat page uses, which answer as the API does: reads
// for code readers, anonymous ones of a public repo included, writes for signed-in people the operation allows, and
// none from another site.
func TestAnorakChatRoutes(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	post := func(session *TestSession, path, key string, body any, status int) map[string]any {
		t.Helper()
		req := NewRequestWithJSON(t, "POST", path, body)
		if key != "" {
			req.SetHeader("Idempotency-Key", key)
		}
		resp := session.MakeRequest(t, req, status)
		if status == http.StatusSeeOther {
			return nil
		}
		return DecodeJSON(t, resp, map[string]any{})
	}

	created := post(user2, "/user2/repo1/agents", "create", api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}, http.StatusCreated)
	base := fmt.Sprintf("/user2/repo1/agents/%v", created["index"])
	again := post(user2, "/user2/repo1/agents", "create", api.CreateAgentTaskOption{Title: "Add dark mode", BaseBranch: "master", Engine: "claude", Text: "plan it"}, http.StatusOK)
	assert.Equal(t, true, again["replayed"], "the same key gets the first answer")

	list := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all"), http.StatusOK).Body.String()
	assert.Contains(t, list, "Add dark mode")
	assert.Contains(t, list, `href="/user2/repo1/agents/shell"`, "the AI sub-menu")
	assert.Contains(t, list, `id="agent-sidebar"`, "the workspace sidebar for whom may run the repo's agents")
	sidebar := user2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/sidebar?sel=%v", created["index"])), http.StatusOK).Body.String()
	assert.Contains(t, sidebar, `href="`+base+`" data-title="Add dark mode" aria-current="page"`, "the open task, highlighted")
	assert.Contains(t, sidebar, `aria-current="page" data-rename-url="`+base+`/title" aria-keyshortcuts="F2"`, "its driver renames it")
	assert.Contains(t, sidebar, "agent-dot-blue", "under Running")
	assert.NotContains(t, sidebar, "data-delete-url", "nothing deletes a queued task")
	fragment := user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all?fragment=1"), http.StatusOK).Body.String() // the list alone, as it refreshes
	assert.Contains(t, fragment, `href="`+base+`" data-rename-url="`+base+`/title"`)
	assert.NotContains(t, fragment, `id="agent-sidebar"`)
	readers := user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String()
	assert.NotContains(t, readers, `id="agent-sidebar"`, "readers keep the AI menu")
	assert.NotContains(t, readers, "data-rename-url", "nor rename")
	user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusNotFound)
	start := user2.MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1"), http.StatusOK).Body.String() // Home's box, on the repo
	assert.Contains(t, start, `data-action="/user2/repo1/agents"`)
	assert.Contains(t, start, `<input type="hidden" name="agent" value="">`, "the agent chip in place of the engine and model pickers")
	assert.NotContains(t, start, `name="model"`)
	assert.Contains(t, start, `&#34;agents&#34;:[{&#34;id&#34;:`, "the doer's Coding agents, starters included")
	assert.Contains(t, start, `&#34;id&#34;:&#34;opus&#34;`, "the CLI's aliases name the agents' models while the host listed no models")
	assert.Contains(t, start, `href="/user/settings/agents">Manage agents…</a>`)
	assert.Contains(t, start, `<input type="hidden" name="base_branch" value="master">`)
	assert.Contains(t, start, `class="active" type="button" data-mode="build" aria-pressed="true"`, "new tasks start in Work")
	assert.Contains(t, start, `<input type="hidden" name="mode" value="build"`)
	assert.Contains(t, start, `<div class="item" data-value="branch2">`, "the branch chip lists the repo's branches")
	assert.Contains(t, start, "Anyone who can see this repo's code can see this task")
	assert.Contains(t, start, `class="agent-start-suggestions agents-home-suggestions" role="group"`, "the repo's suggestions")
	asked := user2.MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1&branch=branch2&path=README.md"), http.StatusOK).Body.String() // the Code tab's Ask Anorak
	assert.Contains(t, asked, `<input type="hidden" name="base_branch" value="branch2">`)
	assert.Contains(t, asked, "About `README.md`: </textarea>")
	assert.Contains(t, asked, `class="active" type="button" data-mode="plan" aria-pressed="true"`, "a question plans")
	assert.Contains(t, asked, `<input type="hidden" name="mode" value="plan"`)
	assert.Contains(t, asked, `class="agent-start-suggestions agents-home-suggestions tw-hidden"`, "and makes way for it")
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/?repo=user2/repo1&branch=nope"), http.StatusOK).Body.String(), `name="base_branch" value="master"`, "no such branch")
	assert.Equal(t, "/?repo=user2/repo1&branch=branch2&path=README.md", test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents?branch=branch2&path=README.md"), http.StatusSeeOther)), "the old AI page's address goes to Home's box")
	assert.Equal(t, "/user2/repo1/agents", test.RedirectURL(user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/new"), http.StatusSeeOther)), "the old new task page, for a reader")
	assert.Equal(t, "/user2/repo1/agents/all?state=completed&driver=me", test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents?state=completed&driver=me"), http.StatusSeeOther)))
	assert.Contains(t, user4.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents"), http.StatusOK).Body.String(), "Add dark mode", "readers land on the list")
	listed := func(q string) string { // the list only: the sidebar holds the doer's tasks whatever the search
		return NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all?q="+q), http.StatusOK).Body).Find("#repo-agent-tasks").Text()
	}
	assert.Contains(t, listed("DARK"), "Add dark mode")
	for _, q := range []string{"_", "%25", "%5Ba-z%5D", "light"} { // the wildcards match only themselves
		assert.NotContains(t, listed(q), "Add dark mode", q)
	}
	page := MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String() // an anonymous reader of a public repo
	assert.Contains(t, page, "Add dark mode")
	assert.Contains(t, page, "plan it", "the first instruction")
	assert.NotContains(t, page, "data-terminal")
	assert.NotContains(t, user4.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String(), "data-terminal", "a reader who can't run the repo's agents")
	own := user2.MakeRequest(t, NewRequest(t, "GET", base), http.StatusOK).Body.String() // the drawer's connection, for whoever may run the agents
	assert.Contains(t, own, fmt.Sprintf(`&#34;page_url&#34;:&#34;/user2/repo1/agents/shell?task=%v&#34;`, created["index"]))
	assert.Contains(t, own, `&#34;socket_url&#34;:&#34;/user2/repo1/agents/terminal&#34;`)
	for _, path := range []string{"/user2/repo1/agents/999", "/user2/repo1/agents/abc", "/user2/repo1/agents/0", "/user2/repo2/agents", "/user2/repo2/agents/1"} {
		MakeRequest(t, NewRequest(t, "GET", path), http.StatusNotFound) // no such task, or a private repo
	}

	type state struct {
		Task    api.AgentTask         `json:"task"`
		May     map[string]bool       `json:"may"`
		Users   map[string]json.Value `json:"users"`
		Engines []struct {
			Name   string `json:"name"`
			Models []struct {
				ID string `json:"id"`
			} `json:"models"`
		} `json:"engines"`
		PipelineRuns *struct {
			Runs []struct {
				ID          int64  `json:"id"`
				Status      string `json:"status"`
				StatusLabel string `json:"status_label"`
				RefLabel    string `json:"ref_label"`
				URL         string `json:"url"`
			} `json:"runs"`
			AllURL string `json:"all_url"`
		} `json:"pipeline_runs"`
		Issues []struct {
			IssueID     int64  `json:"issue_id"`
			Ref         string `json:"ref"`
			Title       string `json:"title"`
			State       string `json:"state"`
			URL         string `json:"url"`
			Closes      bool   `json:"closes"`
			AgentHidden bool   `json:"agent_hidden"`
		} `json:"issues"`
	}
	stateOf := func(session *TestSession) *state {
		return DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", base+"/state"), http.StatusOK), &state{})
	}
	st := stateOf(user2)
	assert.Equal(t, "queued", st.Task.Status)
	assert.Equal(t, map[string]bool{"drive": true, "comment": true, "take_over": false, "manage": true, "delete": false, "delete_soon": false, "reopen": false, "rename": true, "link_issues": true, "terminal": true, "terminal_theirs": false}, st.May, "nothing deletes a queued task")
	assert.Contains(t, st.Users, "2")
	require.Len(t, st.Engines, 1)
	assert.Len(t, st.Engines[0].Models, 3, "the driver's picks, the CLI's aliases while the host listed none")
	assert.Equal(t, map[string]bool{"drive": false, "comment": true, "take_over": false, "manage": false, "delete": false, "delete_soon": false, "reopen": false, "rename": false, "link_issues": false, "terminal": false, "terminal_theirs": false}, stateOf(user4).May, "a reader who can't run the repo's agents")
	notDriving := stateOf(loginUser(t, "user1")).May // a writer who doesn't drive: the folder is the driver's
	assert.True(t, notDriving["take_over"])
	assert.False(t, notDriving["terminal"])
	assert.True(t, notDriving["terminal_theirs"])
	assert.Equal(t, map[string]bool{"drive": false, "comment": false, "take_over": false, "manage": false, "delete": false, "delete_soon": false, "reopen": false, "rename": false, "link_issues": false, "terminal": false, "terminal_theirs": false}, stateOf(emptyTestSession(t)).May)

	// the side column's runs: the task's branch's, its pull request's and those it started by hand, newest first
	assert.Nil(t, st.PipelineRuns, "no card without runs")
	index, ok := created["index"].(float64)
	require.True(t, ok)
	task, has, err := anorak_model.GetAgentTask(t.Context(), 1, int64(index))
	require.NoError(t, err)
	require.True(t, has)
	_, err = db.GetEngine(t.Context()).ID(task.ID).Cols("branch", "pr_index").Update(&anorak_model.AgentTask{Branch: "anorak/dark-mode", PRIndex: 7})
	require.NoError(t, err)
	insertRun := func(ref string) int64 {
		run := &anorak_model.Run{OwnerID: 2, RepoID: 1, TriggerID: 1, TriggerName: "build", Ref: ref, Status: anorak_model.RunSuccess}
		require.NoError(t, anorak_model.InsertRun(t.Context(), run))
		return run.ID
	}
	other := insertRun("refs/heads/master")
	oldest := insertRun("refs/heads/anorak/dark-mode")
	for range 9 {
		insertRun("refs/heads/anorak/dark-mode")
	}
	pull := insertRun("refs/pull/7/head")
	byTask := insertRun("refs/heads/master")
	require.NoError(t, anorak_model.InsertTriggerHistory(t.Context(), &anorak_model.TriggerHistory{OwnerID: 2, RepoID: 1, TriggerID: 1, Action: anorak_model.TriggerHistoryRun, AgentTask: task.Index, RunID: byTask}))
	runs := stateOf(emptyTestSession(t)).PipelineRuns // code readers see them
	require.NotNil(t, runs)
	require.Len(t, runs.Runs, 10, "at most ten")
	assert.Equal(t, byTask, runs.Runs[0].ID)
	assert.Equal(t, "master", runs.Runs[0].RefLabel)
	assert.Equal(t, fmt.Sprintf("/user2/repo1/triggers/runs/%d", byTask), runs.Runs[0].URL)
	assert.Equal(t, "success", runs.Runs[0].Status)
	assert.Equal(t, "Success", runs.Runs[0].StatusLabel, "the status as a screen reader reads it")
	assert.Equal(t, pull, runs.Runs[1].ID)
	assert.Equal(t, "#7", runs.Runs[1].RefLabel)
	assert.Equal(t, "anorak/dark-mode", runs.Runs[2].RefLabel)
	ids := make([]int64, len(runs.Runs))
	for i, r := range runs.Runs {
		ids[i] = r.ID
	}
	assert.NotContains(t, ids, other, "another branch's")
	assert.NotContains(t, ids, oldest, "past the newest ten")
	assert.Equal(t, "/user2/repo1/pipelines/runs?ref=anorak%2Fdark-mode", runs.AllURL)
	_, err = db.GetEngine(t.Context()).ID(task.ID).Cols("branch", "pr_index").Update(&anorak_model.AgentTask{}) // the rest drives a task without git
	require.NoError(t, err)

	type event struct {
		Kind string `json:"kind"`
	}
	events := DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", base+"/events?after=0"), http.StatusOK), &struct {
		Events []event               `json:"events"`
		Users  map[string]json.Value `json:"users"`
	}{})
	assert.True(t, slices.ContainsFunc(events.Events, func(e event) bool { return e.Kind == "task.created" }))
	assert.Contains(t, events.Users, "2")

	// linked issues: the card lists those the viewer reads, and the chat names only those
	no := false
	post(user2, base+"/issues", "l1", api.AgentLinkIssueOption{IssueID: 1}, http.StatusOK)
	post(user2, base+"/issues", "l4", api.AgentLinkIssueOption{IssueID: 4, Closes: &no}, http.StatusOK) // private repo2's
	assert.Equal(t, "forbidden", post(user4, base+"/issues", "l4-4", api.AgentLinkIssueOption{IssueID: 1}, http.StatusForbidden)["error"], "a reader links nothing")
	limited := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 39}) // limited_org's private repo, which user2 can't read
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	secret := &issues_model.Issue{RepoID: limited.ID, Repo: limited, Title: "secret", PosterID: admin.ID, Poster: admin}
	require.NoError(t, issues_model.NewIssue(t.Context(), limited, secret, nil, nil))
	user1 := loginUser(t, "user1")
	post(user1, base+"/issues", "l-secret", api.AgentLinkIssueOption{IssueID: secret.ID}, http.StatusOK) // an admin's issue the driver can't read
	refs := func(session *TestSession) (out []string) {
		for _, l := range stateOf(session).Issues {
			out = append(out, l.Ref)
		}
		return out
	}
	mine := stateOf(user2).Issues
	require.Len(t, mine, 2, "not the issue user2 can't read")
	assert.Equal(t, int64(1), mine[0].IssueID)
	assert.Equal(t, "#1", mine[0].Ref, "the task's repo's")
	assert.Equal(t, "issue1", mine[0].Title)
	assert.Equal(t, "open", mine[0].State)
	assert.Equal(t, "/user2/repo1/issues/1", mine[0].URL)
	assert.True(t, mine[0].Closes)
	assert.Equal(t, "user2/repo2#1", mine[1].Ref)
	assert.Equal(t, "closed", mine[1].State)
	assert.False(t, mine[1].Closes)
	assert.False(t, mine[1].AgentHidden)
	assert.Equal(t, []string{"#1", "user2/repo2#1", "limited_org/private_repo_on_limited_org#1"}, refs(user1))
	assert.True(t, stateOf(user1).Issues[2].AgentHidden, "the driver can't read it, so the agent won't get it")
	assert.Equal(t, []string{"#1"}, refs(user4))
	assert.Equal(t, []string{"#1"}, refs(emptyTestSession(t)))

	type linkEvent struct {
		Kind string         `json:"kind"`
		Data map[string]any `json:"data"`
	}
	linkLines := func(session *TestSession) (lines []map[string]any, issues map[string]json.Value) {
		page := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", base+"/events?after=0"), http.StatusOK), &struct {
			Events []linkEvent           `json:"events"`
			Issues map[string]json.Value `json:"issues"`
		}{})
		for _, e := range page.Events {
			if e.Kind == "issue.linked" {
				lines = append(lines, e.Data)
			}
		}
		return lines, page.Issues
	}
	lines, issues := linkLines(emptyTestSession(t))
	require.Len(t, lines, 3)
	assert.InDelta(t, 1, lines[0]["issue_id"], 0)
	assert.Empty(t, lines[1], "an issue the reader can't read: no ID on the page")
	assert.Empty(t, lines[2])
	assert.Len(t, issues, 1)
	assert.JSONEq(t, `{"ref":"#1","title":"issue1","url":"/user2/repo1/issues/1"}`, string(issues["1"]))
	lines, issues = linkLines(user2)
	assert.InDelta(t, 4, lines[1]["issue_id"], 0)
	assert.Empty(t, lines[2])
	assert.Len(t, issues, 2)

	post(user2, base+"/issues", "l1-off", api.AgentLinkIssueOption{IssueID: 1, Closes: &no}, http.StatusOK)
	post(user2, base+"/issues/4/unlink", "u4", nil, http.StatusOK)
	mine = stateOf(user2).Issues
	require.Len(t, mine, 1)
	assert.False(t, mine[0].Closes)
	assert.Equal(t, "invalid", post(user2, base+"/issues", "l-pull", api.AgentLinkIssueOption{IssueID: 2}, http.StatusUnprocessableEntity)["error"], "a pull request")
	apiToken := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteRepository)
	withIssues := api.CreateAgentTaskOption{Title: "Linked from the start", BaseBranch: "master", Engine: "claude", Text: "x", Issues: []api.AgentLinkIssueOption{{IssueID: 1}, {IssueID: 4}}}
	linked := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", withIssues).AddTokenAuth(apiToken).SetHeader("Idempotency-Key", "linked-start"), http.StatusCreated), &api.AgentCommandResult{})
	firstEvent := func(session *TestSession) map[string]any {
		page := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%d/events?after=0&limit=1", linked.Index)), http.StatusOK), &struct {
			Events []linkEvent `json:"events"`
		}{})
		return page.Events[0].Data
	}
	assert.Len(t, firstEvent(user2)["issues"], 2)
	assert.Equal(t, []any{map[string]any{"issue_id": float64(1), "closes": true}}, firstEvent(emptyTestSession(t))["issues"], "not private repo2's")
	assert.Equal(t, "x", firstEvent(emptyTestSession(t))["text"], "the rest of the event stays")

	// the composers ask no title: the one issue linked names the task when every reader of the task reads it
	composed := func(key string, issues ...api.AgentLinkIssueOption) (string, any) {
		t.Helper()
		created := post(user2, "/user2/repo1/agents", key, api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "Fix the crash", Issues: issues}, http.StatusCreated)
		page := DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%v/events?after=0&limit=1", created["index"])), http.StatusOK), &struct {
			Events []linkEvent `json:"events"`
		}{})
		title, _ := page.Events[0].Data["title"].(string)
		return title, page.Events[0].Data["auto_title"]
	}
	title, auto := composed("web-1", api.AgentLinkIssueOption{IssueID: 1, Closes: &no})
	assert.Equal(t, "issue1", title, "the task's repo's issue")
	assert.Nil(t, auto)
	_, err = db.GetEngine(t.Context()).ID(1).Cols("name").Update(&issues_model.Issue{Title: "issue1 renamed"})
	require.NoError(t, err)
	replayed := post(user2, "/user2/repo1/agents", "web-1", api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "Fix the crash", Issues: []api.AgentLinkIssueOption{{IssueID: 1, Closes: &no}}}, http.StatusOK)
	assert.Equal(t, true, replayed["replayed"], "a retry is the request it repeats, whatever the issue's title now")
	_, err = db.GetEngine(t.Context()).ID(1).Cols("name").Update(&issues_model.Issue{Title: "issue1"})
	require.NoError(t, err)
	title, _ = composed("web-16", api.AgentLinkIssueOption{IssueID: 16})
	assert.Equal(t, "just a normal issue", title, "a public repo's issue")
	for key, issues := range map[string][]api.AgentLinkIssueOption{"web-4": {{IssueID: 4}}, "web-two": {{IssueID: 1}, {IssueID: 5}}} {
		title, auto = composed(key, issues...)
		assert.Equal(t, "Fix the crash", title, "private repo2's issue, or two: the instruction names it")
		assert.Equal(t, true, auto)
	}
	for _, id := range []int64{2, secret.ID, 99999} {
		assert.Equal(t, "invalid_issue", post(user2, "/user2/repo1/agents", fmt.Sprintf("web-bad-%d", id), api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "x", Issues: []api.AgentLinkIssueOption{{IssueID: id}}}, http.StatusUnprocessableEntity)["error"], "a pull request, an issue user2 can't read, none")
	}

	// ?issue=owner/repo%23N starts Home's box linked to issues the doer may link, and says nothing of the others
	prefilled := func(query string) string {
		return user2.MakeRequest(t, NewRequest(t, "GET", "/?"+query), http.StatusOK).Body.String()
	}
	assert.Contains(t, prefilled("issue=user2/repo1%231&issue=%234&issue=user2/repo1%234&issue=user2/repo2%231"), `name="issues" value="[{&#34;id&#34;:1,&#34;number&#34;:1,&#34;repo&#34;:&#34;user2/repo1&#34;,&#34;repo_id&#34;:1,&#34;title&#34;:&#34;issue1&#34;,&#34;state&#34;:&#34;open&#34;,&#34;closes&#34;:true},{&#34;id&#34;:5,`, "#N alone names no repo on Home")
	for _, query := range []string{"issue=user2/repo1%232", "issue=" + url.QueryEscape(limited.FullName()) + fmt.Sprintf("%%23%d", secret.Index), "issue=user2/nope%231", "issue=user2/repo1#1"} {
		assert.Contains(t, prefilled(query), `<input type="hidden" name="issues" value="" autocomplete="off">`, query)
	}
	assert.Equal(t, "/?repo=user2/repo1&issue=user2%2Frepo1%231", test.RedirectURL(user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/new?issue=user2/repo1%231"), http.StatusSeeOther)))

	post(user4, base+"/comments", "c4", api.AgentCommentOption{Text: "looks good"}, http.StatusOK)
	assert.Equal(t, "forbidden", post(user4, base+"/stop", "s4", nil, http.StatusForbidden)["error"], "only the driver or a repo admin stops it")
	assert.Equal(t, "active", post(user2, base+"/delete", "", nil, http.StatusConflict)["error"])
	post(user2, base+"/stop", "s2", nil, http.StatusOK)
	assert.True(t, stateOf(user2).May["delete"])
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all"), http.StatusOK).Body.String(), "agent-task-delete")
	post(user2, base+"/pin", "", nil, http.StatusOK) // pinned, it shows whatever its age: a repo's group shows five, and five newer ones can share task 1's second
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusOK).Body.String(), `data-delete-url="`+base+`/delete"`, "its menu deletes it")
	post(user2, base+"/unpin", "", nil, http.StatusOK)
	doomed := post(user2, "/user2/repo1/agents", "doomed", api.CreateAgentTaskOption{Title: "Doomed", BaseBranch: "master", Engine: "claude", Text: "x"}, http.StatusCreated)
	post(user2, fmt.Sprintf("/user2/repo1/agents/%v/stop", doomed["index"]), "doomed-stop", nil, http.StatusOK)
	post(user2, fmt.Sprintf("/user2/repo1/agents/%v/close", doomed["index"]), "doomed-close", nil, http.StatusOK)
	assert.Equal(t, "forbidden", post(user4, fmt.Sprintf("/user2/repo1/agents/%v/archive", doomed["index"]), "doomed-archive4", nil, http.StatusForbidden)["error"])
	post(user2, fmt.Sprintf("/user2/repo1/agents/%v/archive", doomed["index"]), "doomed-archive", nil, http.StatusOK)
	inState := func(state string) string {
		return NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all?state="+state), http.StatusOK).Body).Find("#repo-agent-tasks").Text()
	}
	assert.Contains(t, inState("archived"), "Doomed", "a completed task archives")
	assert.NotContains(t, inState("completed"), "Doomed")
	doomedLink := fmt.Sprintf("/user2/repo1/agents/%v", doomed["index"])
	sidebarHTML := func() string {
		return user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusOK).Body.String()
	}
	post(user4, doomedLink+"/pin", "", nil, http.StatusOK) // anyone who can read it pins it, for themselves only
	assert.NotContains(t, sidebarHTML(), doomedLink+"/unpin")
	pinned := func(session *TestSession) bool { // as the page's state says it, on load and later
		t.Helper()
		page := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", doomedLink), http.StatusOK).Body)
		var loaded, later struct {
			Task struct {
				Pinned bool `json:"pinned"`
			} `json:"task"`
		}
		require.NoError(t, json.Unmarshal([]byte(page.Find("#repo-agent-task").AttrOr("data-state", "")), &loaded))
		DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "GET", doomedLink+"/state"), http.StatusOK), &later)
		assert.Equal(t, loaded.Task.Pinned, later.Task.Pinned)
		return later.Task.Pinned
	}
	assert.True(t, pinned(user4))
	assert.False(t, pinned(user2), "someone else's pin")
	assert.False(t, pinned(emptyTestSession(t)))
	post(user2, doomedLink+"/pin", "", nil, http.StatusOK)
	assert.True(t, pinned(user2))
	assert.Contains(t, sidebarHTML(), `data-unpin-url="`+doomedLink+`/unpin"`, "an archived task shows once pinned")
	assert.Contains(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/all?state=archived"), http.StatusOK).Body.String(), `data-unpin-url="`+doomedLink+`/unpin"`)
	post(user2, doomedLink+"/unpin", "", nil, http.StatusOK)
	assert.False(t, pinned(user2))
	assert.NotContains(t, sidebarHTML(), doomedLink+"/unpin")
	post(emptyTestSession(t), doomedLink+"/pin", "", nil, http.StatusSeeOther) // to sign in
	assert.Equal(t, "not_found", post(user2, "/user2/repo1/agents/999/pin", "", nil, http.StatusNotFound)["error"])
	assert.Equal(t, "forbidden", post(user4, fmt.Sprintf("/user2/repo1/agents/%v/reopen", doomed["index"]), "doomed-reopen4", nil, http.StatusForbidden)["error"])
	assert.Equal(t, "idle", post(user2, fmt.Sprintf("/user2/repo1/agents/%v/reopen", doomed["index"]), "doomed-reopen", nil, http.StatusOK)["status"], "a completed task comes back")
	user2.MakeRequest(t, NewRequest(t, "POST", fmt.Sprintf("/user2/repo1/agents/%v/delete", doomed["index"])), http.StatusNoContent)
	assert.Equal(t, "forbidden", post(user4, base+"/delete", "", nil, http.StatusForbidden)["error"])
	post(emptyTestSession(t), base+"/delete", "", nil, http.StatusSeeOther) // to sign in
	stale := post(user2, base+"/messages", "m2", api.AgentMessageOption{Text: "go on", Mode: "plan", AfterSeq: 0}, http.StatusConflict)
	assert.Equal(t, "stale", stale["error"], "the driver acted on an older head")
	assert.Contains(t, stale["current"], "after_seq")
	refused := post(user2, "/user2/repo1/agents", "codex", api.CreateAgentTaskOption{Title: "x", BaseBranch: "master", Engine: "codex", Text: "y"}, http.StatusConflict)
	assert.Equal(t, "not_connected", refused["error"])
	assert.NotEmpty(t, refused["connect_url"])
	untitled := post(user2, "/user2/repo1/agents", "untitled", api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "## Fix the **login** page\nsoon"}, http.StatusCreated)
	named := DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user2/repo1/agents/%v/state", untitled["index"])), http.StatusOK), &state{})
	assert.Equal(t, "Fix the login page", named.Task.Title, "the composer's task is named after its instruction")
	token := getTokenForLoggedInUser(t, user2, auth_model.AccessTokenScopeWriteRepository)
	noTitle := NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", api.CreateAgentTaskOption{BaseBranch: "master", Engine: "claude", Text: "y"}).AddTokenAuth(token).SetHeader("Idempotency-Key", "api-untitled")
	MakeRequest(t, noTitle, http.StatusUnprocessableEntity) // the API still needs a title

	MakeRequest(t, NewRequest(t, "GET", base+"/events?after=0"), http.StatusOK) // an anonymous reader of a public repo
	for _, path := range []string{"/user2/repo1/agents/0/state", "/user2/repo1/agents/abc/events", "/user2/repo1/agents/999/state"} {
		assert.Equal(t, "not_found", DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusNotFound), map[string]any{})["error"], path)
	}
	assert.Equal(t, "not_found", post(user2, "/user2/repo1/agents/-1/comments", "neg", api.AgentCommentOption{Text: "hi"}, http.StatusNotFound)["error"])

	crossSite := NewRequestWithJSON(t, "POST", base+"/comments", api.AgentCommentOption{Text: "hi"}).SetHeader("Idempotency-Key", "x").SetHeader("Sec-Fetch-Site", "cross-site")
	user2.MakeRequest(t, crossSite, http.StatusForbidden)
	post(emptyTestSession(t), base+"/comments", "anon", api.AgentCommentOption{Text: "hi"}, http.StatusSeeOther) // to sign in
	MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/agents/1/state"), http.StatusNotFound)                     // a private repo

	// an archived repo takes no comment, nor anything but stop and close; with agents off, nothing is there
	_, err = db.GetEngine(t.Context()).ID(1).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"drive": false, "comment": false, "take_over": false, "manage": true, "delete": false, "delete_soon": false, "reopen": false, "rename": false, "link_issues": false, "terminal": false, "terminal_theirs": false}, stateOf(user2).May)
	assert.Equal(t, "not_eligible", post(user2, base+"/delete", "", nil, http.StatusForbidden)["error"])
	_, err = db.GetEngine(t.Context()).ID(1).Cols("is_archived").Update(&repo_model.Repository{IsArchived: false})
	require.NoError(t, err)
	MakeRequest(t, NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%v", created["index"])).AddTokenAuth(token), http.StatusNoContent)
	assert.Equal(t, "not_found", post(user2, base+"/delete", "", nil, http.StatusNotFound)["error"])
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	assert.Equal(t, "not_found", DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", base+"/state"), http.StatusNotFound), map[string]any{})["error"])
}
