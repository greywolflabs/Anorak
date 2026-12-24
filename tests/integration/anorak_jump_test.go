// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakJumpBox: the jump box is on every page for whoever gets the AI button; with nothing typed it lists what
// waits for them, then their latest tasks, and with words their tasks whose title holds them, waiting ones first, by
// the task list's rules: never another person's task, nor one in a repo where they may not run agents.
func TestAnorakJumpBox(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	user2 := loginUser(t, "user2")
	get := func(path string) string {
		t.Helper()
		return user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body.String()
	}
	const button, box, keys = `<button type="button" class="item navbar-jump not-mobile"`, `<dialog id="jump-box"`, `<dialog id="key-list"`
	off := get("/user/dashboard")
	assert.NotContains(t, off, button, "agents off: no AI button, no box")
	assert.NotContains(t, off, keys, "nor the list of keys")
	user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump"), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump"), http.StatusSeeOther) // signed out

	for _, repo := range []int64{1, 2, 4} { // repo4 is user5's: user2 only reads it
		enableAnorakAgents(t, repo)
	}
	index := map[int64]int64{}
	add := func(repo int64, title string, status agent.Status, edit ...func(*anorak_model.AgentTask)) int64 {
		index[repo]++
		task := &anorak_model.AgentTask{RepoID: repo, Index: index[repo], Title: title, Status: status, OwnerID: 2, DriverID: 2, Phase: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceWorktree}
		for _, e := range edit {
			e(task)
		}
		require.NoError(t, db.Insert(t.Context(), task))
		return task.Index
	}
	add(1, "Hidden but mine", agent.StatusDone)
	add(1, "Unlisted one", agent.StatusDone, func(t *anorak_model.AgentTask) { t.Unlisted = true })
	for i := range 22 { // more than a page of reads
		add(1+int64(i%2), fmt.Sprintf("Waiting %d", i), agent.StatusPlanReady)
	}
	add(4, "Not mine to run", agent.StatusPlanReady)
	theirs := add(1, "Someone else's", agent.StatusPlanReady, func(t *anorak_model.AgentTask) { t.OwnerID, t.DriverID = 5, 5 })
	require.NoError(t, anorak_model.PinAgentTask(t.Context(), 2, 1, theirs))
	add(2, "Old archived one", agent.StatusDone, func(t *anorak_model.AgentTask) { t.Archived = true })
	add(1, "Reach 50% <b>coverage</b>", agent.StatusDone)
	add(1, "Reach 50 tests", agent.StatusRunning)
	add(1, "Rename a_b", agent.StatusDone)
	add(1, "Rename axb", agent.StatusDone)
	add(2, "fix the LOGIN form", agent.StatusDone)
	for i := range 101 { // newer than every task of theirs they may see, in a repo where they may not run agents: more than any read
		add(4, fmt.Sprintf("Hidden %d", i), agent.StatusDone)
	}

	page := get("/user2/repo1/issues")
	assert.Contains(t, page, button)
	assert.Contains(t, page, box)
	assert.Contains(t, page, keys)
	assert.Contains(t, page, `<a class="jump-row jump-new" role="option" tabindex="-1" href="/?repo=user2/repo1" data-new-task>`, "New task is the AI button's Home")
	assert.Contains(t, page, `Search conversations for <span class="jump-quote">“<span class="jump-words"></span>”</span>`, "the script puts the words in, as text")

	untyped := get("/user/agents/jump")
	needs, recent, ok := strings.Cut(untyped, `data-group="recent"`)
	require.True(t, ok, "Needs you, then Recent")
	assert.Contains(t, needs, `Needs you <span class="agent-sidebar-count-pill">22</span>`, "the AI button's count")
	assert.Equal(t, 22, anorak_service.NeedsYouCountOf(t.Context(), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})))
	assert.Equal(t, 6, strings.Count(needs, `class="jump-row" role="option" tabindex="-1"`), "five tasks and the way to all, out of the Tab order: Enter opens the picked one")
	assert.Contains(t, needs, `href="/"><span class="jump-icon">`)
	assert.Contains(t, needs, "All 22 that need you")
	assert.Contains(t, needs, `<span class="jump-word jump-waits">plan</span>`)
	assert.NotContains(t, untyped, "Not mine to run", "not where they may not run agents")
	assert.NotContains(t, untyped, "Someone else&#39;s", "pinned, but driven by someone else")
	assert.NotContains(t, untyped, "Hidden")
	assert.Equal(t, 5, strings.Count(recent, `class="jump-row"`), "five latest")
	assert.NotContains(t, recent, "Waiting", "nothing twice")
	assert.NotContains(t, recent, "Old archived one")
	assert.Contains(t, recent, `<span class="jump-word jump-running">Running</span>`)

	// opened on a task's page, which lists its actions instead: that task is left out, the count stays and five others show
	onTask := func(repo, index int64) (needs, recent string) {
		needs, recent, _ = strings.Cut(get(fmt.Sprintf("/user/agents/jump?task=%d/%d", repo, index)), `data-group="recent"`)
		return needs, recent
	}
	newest := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{Title: "Waiting 21"})
	require.Contains(t, needs, "Waiting 21")
	left, _ := onTask(newest.RepoID, newest.Index)
	assert.NotContains(t, left, "Waiting 21")
	assert.Contains(t, left, `<span class="agent-sidebar-count-pill">22</span>`)
	assert.Equal(t, 6, strings.Count(left, `class="jump-row"`), "five others and the way to all")
	login := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentTask{Title: "fix the LOGIN form"})
	require.Contains(t, recent, "fix the LOGIN form")
	_, left = onTask(login.RepoID, login.Index)
	assert.NotContains(t, left, "fix the LOGIN form")
	assert.Equal(t, 5, strings.Count(left, `class="jump-row"`))
	assert.Contains(t, get("/user/agents/jump?task=nonsense"), "Waiting 21")

	typed := func(q string) string { return get("/user/agents/jump?q=" + q) }
	assert.Contains(t, get(fmt.Sprintf("/user/agents/jump?q=login&task=%d/%d", login.RepoID, login.Index)), `fix the <mark>LOGIN</mark> form`, "its name still finds it")
	assert.Contains(t, typed("LOGIN"), `<span class="jump-title">fix the <mark>LOGIN</mark> form</span>`, "any case, the letters marked")
	assert.Contains(t, typed("login"), `fix the <mark>LOGIN</mark> form`)
	found := typed("50%25")
	assert.Contains(t, found, `Reach <mark>50%</mark> &lt;b&gt;coverage&lt;/b&gt;`, "a title shows as typed")
	assert.NotContains(t, found, "Reach 50 tests", "% is a percent sign")
	found = typed("a_b")
	assert.Contains(t, found, "Rename <mark>a_b</mark>")
	assert.NotContains(t, found, "axb", "_ is an underscore")
	assert.Contains(t, typed("archived"), `<span class="jump-word">Archived</span>`, "archived ones are found and named")
	all := typed("n")
	_, tasks, _ := strings.Cut(all, `data-group="tasks"`)
	assert.Equal(t, 8, strings.Count(tasks, `class="jump-row"`), "eight at most")
	zero := typed("0")
	assert.Positive(t, strings.Index(zero, "Reach 5<mark>0</mark>"))
	assert.Less(t, strings.Index(zero, "Waiting 2<mark>0</mark>"), strings.Index(zero, "Reach 5<mark>0</mark>"), "waiting ones first, though older")
	assert.Positive(t, strings.Index(zero, "Waiting 2<mark>0</mark>"))
	assert.NotContains(t, all, "Not mine to run")
	assert.Contains(t, typed("zzz"), "No task, repository or action has that name.")
	hidden := typed("hidden")
	assert.Contains(t, hidden, "<mark>Hidden</mark> but mine", "found past the ones they may not see")
	assert.NotContains(t, hidden, "Hidden 1")
	assert.Contains(t, typed("unlisted"), "No task, repository or action has that name.")

	_, err := db.GetEngine(t.Context()).Where("status = ?", agent.StatusPlanReady).NotIn("title", "Waiting 16", "Waiting 17", "Waiting 18", "Waiting 19", "Waiting 20", "Waiting 21").Cols("status").Update(&anorak_model.AgentTask{Status: agent.StatusStopped})
	require.NoError(t, err)
	left, _ = onTask(newest.RepoID, newest.Index)
	assert.Contains(t, left, `<span class="agent-sidebar-count-pill">6</span>`)
	assert.Contains(t, left, "Waiting 16")
	assert.NotContains(t, left, "All 6 that need you", "the sixth is the open task")
	left, _ = onTask(1, theirs)
	assert.Contains(t, left, "All 6 that need you", "someone else's open task was never counted")
}

// TestAnorakJumpRepos: typing a repository's name opens the best match up above the tasks, with New task in it where
// Home offers it, its links as the person's task list has them and All tasks in it, more words narrowing to one row;
// four more follow, ranked across every repository the person may read and never one they may not.
func TestAnorakJumpRepos(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 4} { // repo4 is user5's: user2 only reads it
		enableAnorakAgents(t, repo)
	}
	user2 := loginUser(t, "user2")
	typed := func(q string) string {
		t.Helper()
		body := user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump?q="+url.QueryEscape(q)), http.StatusOK).Body.String()
		repos, _, _ := strings.Cut(body, `data-group="tasks"`)
		return repos
	}
	row := func(repo, text string) string { return fmt.Sprintf(`aria-label="%s: %s"`, repo, text) }
	inOrder := func(body string, parts ...string) {
		t.Helper()
		at := -1
		for _, p := range parts {
			i := strings.Index(body, p)
			if assert.Greater(t, i, at, "%s after the one before", p) {
				at = i
			}
		}
	}

	found := typed("repo1")
	assert.Contains(t, found, `<span class="jump-owner">user2/</span><mark>repo1</mark>`)
	inOrder(found, `data-group="repos"`, `href="/?repo=user2/repo1" `+row("user2/repo1", "New task in repo1")+` data-new-task>`,
		row("user2/repo1", "Code"), row("user2/repo1", "Issues"), row("user2/repo1", "Pulls"), row("user2/repo1", "Drive"),
		row("user2/repo1", "Memory"), row("user2/repo1", "Terminal"), `href="/user2/repo1/agents/all?driver=me" `+row("user2/repo1", "All tasks in repo1"))
	assert.NotContains(t, found, row("user2/repo1", "Settings"))

	setup := func(values map[string]string) {
		user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", values), http.StatusOK)
	}
	setup(map[string]string{"link": "issues", "on": "false"})
	setup(map[string]string{"link": "settings", "on": "true"})
	found = typed("repo1")
	assert.NotContains(t, found, row("user2/repo1", "Issues"), "the links the person picked in the task list")
	inOrder(found, row("user2/repo1", "Terminal"), row("user2/repo1", "Settings"), row("user2/repo1", "All tasks in repo1"))
	setup(map[string]string{"do": "reset"})

	narrowed := typed("repo1 iss")
	assert.Contains(t, narrowed, row("user2/repo1", "Issues"))
	assert.Equal(t, 1, strings.Count(narrowed, `aria-label="user2/repo1: `), "more words leave one row")
	assert.Contains(t, narrowed, `class="jump-row jump-repo"`, "the other matches stay one arrow away")
	assert.Equal(t, 1, strings.Count(typed("REPO1 New"), `data-new-task`))
	none := user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump?q=repo1+zzz"), http.StatusOK).Body.String()
	assert.NotContains(t, none, `data-group="repos"`, "no row holds the words")
	assert.Contains(t, none, "No task, repository or action has that name.")

	readOnly := typed("user5/repo4")
	assert.NotContains(t, readOnly, "data-new-task", "they may not run its agents")
	assert.Contains(t, readOnly, row("user5/repo4", "All tasks in repo4"))
	_, first, _ := strings.Cut(readOnly, `class="jump-row"`)
	assert.Contains(t, first[:200], row("user5/repo4", "Code"), "its first link comes first")

	insert := func(owner *user_model.User, name string, updated int64, edit func(*repo_model.Repository), units ...unit_model.Type) *repo_model.Repository {
		t.Helper()
		repo := &repo_model.Repository{OwnerID: owner.ID, OwnerName: owner.Name, Name: name, LowerName: strings.ToLower(name)}
		if edit != nil {
			edit(repo)
		}
		require.NoError(t, db.Insert(ctx, repo))
		for _, u := range units {
			require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repo.ID, Type: u}))
		}
		_, err := db.GetEngine(ctx).Exec("UPDATE repository SET updated_unix = ? WHERE id = ?", updated, repo.ID)
		require.NoError(t, err)
		return repo
	}
	u2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	u5 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
	insert(u2, "zqweb", 1, nil) // the exact name, the least recently updated of all
	var starts []*repo_model.Repository
	for i := range 6 { // more than one read of a rank, each newer than the exact one
		starts = append(starts, insert(u2, fmt.Sprintf("zqweb%02d", i), int64(100+i), nil))
	}
	insert(u2, "a-zqweb-x", 200, nil) // holds it, the newest
	insert(u2, "zqwebarch", 2, func(r *repo_model.Repository) { r.IsArchived = true })
	insert(u2, "zqwebmirror", 3, func(r *repo_model.Repository) { r.IsMirror = true })
	insert(u5, "zqsecret", 300, func(r *repo_model.Repository) { r.IsPrivate = true }, unit_model.TypeCode)
	insert(u5, "zqissues", 4, nil, unit_model.TypeIssues)
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{RepoID: starts[0].ID, Index: 1, Title: "elsewhere", Status: agent.StatusDone, OwnerID: 2, DriverID: 2, Phase: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceWorktree}))

	ranked := typed("zqweb")
	head, _, _ := strings.Cut(ranked, `class="jump-row jump-repo"`)
	assert.Contains(t, head, `<span class="jump-owner">user2/</span><mark>zqweb</mark></span>`, "the exact name is opened up, though least recently updated")
	assert.Contains(t, head, row("user2/zqweb", "Settings"), "none of the picked links there: the first page they may open")
	assert.Equal(t, 4, strings.Count(ranked, `class="jump-row jump-repo"`), "four more")
	inOrder(ranked, `href="/user2/zqweb00"`, `href="/user2/zqweb05"`, `href="/user2/zqweb04"`, `href="/user2/zqweb03"`)
	assert.NotContains(t, ranked, "a-zqweb-x", "starting with it beats holding it")
	assert.NotContains(t, ranked, "zqweb01", "the cut comes after the ranking")

	assert.Contains(t, typed("user2/zqweb"), `<span class="jump-owner"><mark>user2/</mark></span><mark>zqweb</mark>`, "owner/name, the slash as typed")
	assert.Contains(t, typed("ser2/zqweb0"), `<span class="jump-owner">u<mark>ser2/</mark></span><mark>zqweb0</mark>0</span></div>`, "owner/name holding it")
	assert.Contains(t, typed("zqwebarch"), `<mark>zqwebarch</mark>`, "archived ones are found")
	assert.Contains(t, typed("zqwebmirror"), `<mark>zqwebmirror</mark>`, "and mirrors")
	assert.NotContains(t, typed("zqsecret"), `data-group="repos"`, "someone else's private repository is never found")
	issues := typed("zqissues")
	assert.Contains(t, issues, row("user5/zqissues", "Issues"))
	assert.NotContains(t, issues, "All tasks in", "its AI pages need its code")
	assert.NotContains(t, issues, "data-new-task")
	assert.NotContains(t, typed("zq_web"), `data-group="repos"`, "_ is an underscore")
}
