// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentsLayout saves a person's order of the cards beside a task's chat, and the ones they hid, through POST /user/agents/layout: it
// comes back with the task page, one change touches one list of one person, and only that person's own pages may
// send it.
func TestAnorakAgentsLayout(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	connectAnorakEngine(t, 1, 2)
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	const setting = "anorak.agents.layout"
	stored := func(userID int64) string {
		value, err := user_model.GetUserSetting(t.Context(), userID, setting)
		require.NoError(t, err)
		return value
	}
	change := func(session *TestSession, body any) anorak_service.AgentLayout {
		t.Helper()
		return DecodeJSON(t, session.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", body), http.StatusOK), anorak_service.AgentLayout{})
	}
	move := func(names ...string) anorak_service.AgentLayoutChange {
		return anorak_service.AgentLayoutChange{Kind: "move", List: "cards", Names: names}
	}

	created := DecodeJSON(t, user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user2/repo1/agents", api.CreateAgentTaskOption{Title: "Layout", BaseBranch: "master", Engine: "claude", Text: "plan it"}).SetHeader("Idempotency-Key", "layout"), http.StatusCreated), map[string]any{})
	taskPath := fmt.Sprintf("/user2/repo1/agents/%v", created["index"])
	pageLayout := func(session *TestSession) anorak_service.AgentTaskLayout {
		t.Helper()
		el := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", taskPath), http.StatusOK).Body).Find("#repo-agent-task")
		assert.Equal(t, "/user/agents/layout", el.AttrOr("data-layout-url", ""))
		var layout anorak_service.AgentTaskLayout
		require.NoError(t, json.Unmarshal([]byte(el.AttrOr("data-layout", "")), &layout))
		return layout
	}
	pageOrder := func(session *TestSession) []string {
		t.Helper()
		return pageLayout(session).Order
	}
	eye := func(kind, card string) anorak_service.AgentLayoutChange {
		return anorak_service.AgentLayoutChange{Kind: kind, Card: card}
	}
	assert.Equal(t, anorak_service.AgentLayoutCards, pageOrder(user2), "nothing saved: Anorak's order")

	// a move keeps what other changes stored, and the places of the cards the page didn't show
	require.NoError(t, user_model.SetUserSetting(t.Context(), 2, setting, `{"task":{"hidden":["commits"]},"list":{"sections":["repos","pinned"],"repos":[3,1],"pins":[7]}}`))
	got := change(user2, move("pull", "issues", "branch", "nope", "pull"))
	want := strings.Fields("artifacts epic pull repos project issues commits changes branch ci upstream runs agents context mcp")
	assert.Equal(t, want, got.Task.Order)
	assert.Equal(t, []string{"commits"}, got.Task.Hidden)
	assert.Equal(t, []int64{3, 1}, got.List.Repos)
	assert.JSONEq(t, `{"task":{"order":["artifacts","epic","pull","repos","project","issues","commits","changes","branch","ci","upstream","runs","agents","context","mcp"],"hidden":["commits"]},"list":{"sections":["repos","pinned"],"repos":[3,1],"pins":[7]}}`, stored(2))
	assert.Equal(t, want, pageOrder(user2), "the task page comes in the saved order")

	assert.Equal(t, got, DecodeJSON(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/layout"), http.StatusOK), anorak_service.AgentLayout{}), "read on its own, as after a failed save")
	MakeRequest(t, NewRequest(t, "GET", "/user/agents/layout"), http.StatusSeeOther)

	// one person's save is that person's alone
	assert.Equal(t, anorak_service.AgentLayoutCards, pageOrder(user4))
	change(user4, move("mcp", "artifacts"))
	assert.Equal(t, want, pageOrder(user2))
	assert.Equal(t, "mcp", pageOrder(user4)[0])

	// the eye: one card hidden or shown, each known name once, and never the order
	got = change(user2, eye("hide", "runs"))
	assert.Equal(t, []string{"commits", "runs"}, got.Task.Hidden)
	assert.Equal(t, got.Task.Hidden, change(user2, eye("hide", "runs")).Task.Hidden)
	assert.Equal(t, anorak_service.AgentTaskLayout{Order: want, Hidden: []string{"runs"}}, change(user2, eye("show", "commits")).Task)
	assert.Equal(t, anorak_service.AgentTaskLayout{Order: want, Hidden: []string{"runs"}}, pageLayout(user2))
	assert.Empty(t, pageLayout(user4).Hidden)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", eye("hide", "preview")), http.StatusUnprocessableEntity)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", eye("show", "")), http.StatusUnprocessableEntity)

	// refused: signed out, from another site, too big, and a change that is none
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", move("mcp")), http.StatusSeeOther)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", move("mcp")).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", move(strings.Repeat("x", anorak_service.AgentLayoutBodyMax))), http.StatusRequestEntityTooLarge)
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", map[string]any{"kind": "move", "list": "users", "names": []string{"mcp"}}), http.StatusUnprocessableEntity)
	one := `{"kind":"move","list":"cards","names":["mcp","artifacts"]}`
	for body, status := range map[string]int{one + one: http.StatusUnprocessableEntity, one + strings.Repeat(" ", anorak_service.AgentLayoutBodyMax): http.StatusRequestEntityTooLarge} {
		user2.MakeRequest(t, NewRequestWithBody(t, "POST", "/user/agents/layout", strings.NewReader(body)).SetHeader("Content-Type", "application/json"), status)
	}
	assert.Equal(t, want, pageOrder(user2))
	assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", taskPath), http.StatusOK).Body.String(), "data-layout", "a signed-out reader gets Anorak's order")

	// saves at once all land
	var wg sync.WaitGroup
	for _, names := range [][]string{{"mcp", "context"}, {"epic", "artifacts"}} {
		wg.Go(func() { change(user2, move(names...)) })
	}
	wg.Go(func() { change(user2, eye("hide", "mcp")) })
	wg.Wait()
	assert.Equal(t, []string{"runs", "mcp"}, pageLayout(user2).Hidden)
	now := pageOrder(user2)
	assert.Equal(t, []string{"epic", "artifacts"}, now[:2])
	assert.Equal(t, []string{"mcp", "context"}, now[len(now)-2:])

	// Reset of the task side: Anorak's order again, the list side untouched
	got = change(user2, anorak_service.AgentLayoutChange{Kind: "reset", Side: "task"})
	assert.Equal(t, anorak_service.AgentLayoutCards, got.Task.Order)
	assert.Empty(t, got.Task.Hidden)
	assert.JSONEq(t, `{"list":{"sections":["repos","pinned"],"repos":[3,1],"pins":[7]}}`, stored(2))
	assert.Equal(t, anorak_service.AgentLayoutCards, pageOrder(user2))
}

// TestAnorakSidebarOrder draws the task list's repositories in the order the doer saved, on a repo's pages and on Home,
// and changes nothing else: which ones are listed, and the order of Home's own list.
func TestAnorakSidebarOrder(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 2, 4} { // repo4 is user5's: user2 may not run its agents
		enableAnorakAgents(t, repo)
	}
	for _, id := range []int64{1, 2} { // the automatic order: the latest change first
		_, err := db.GetEngine(ctx).ID(id).NoAutoTime().Cols("updated_unix").Update(&repo_model.Repository{UpdatedUnix: timeutil.TimeStamp(1_700_000_000 + 100*id)})
		require.NoError(t, err)
	}
	user2 := loginUser(t, "user2")
	page := func(path string) (*HTMLDoc, []string) {
		t.Helper()
		doc := NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
		var repos []string
		for _, el := range doc.Find(".agent-sidebar-repos > .agent-sidebar-repo-group").EachIter() {
			repos = append(repos, el.AttrOr("data-repo", ""))
		}
		return doc, repos
	}
	order := func(path string) []string {
		t.Helper()
		_, repos := page(path)
		return repos
	}
	words := func(path string) string {
		doc, _ := page(path)
		return doc.Find(".agent-sidebar-order").Text()
	}
	save := func(ids ...int64) []int64 {
		t.Helper()
		change := anorak_service.AgentLayoutChange{Kind: "move", List: "repos", IDs: ids}
		return DecodeJSON(t, user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", change), http.StatusOK), anorak_service.AgentLayout{}).List.Repos
	}
	const aside, pageOf1 = "/user2/repo1/agents/sidebar", "/user2/repo1/agents/shell"

	assert.Equal(t, []string{"2", "1"}, order(aside))
	assert.Equal(t, "automatic order", words(aside))
	homeList := func() []string {
		var repos []string
		doc, _ := page("/")
		for _, el := range doc.Find(".agents-home-repo-items .item").EachIter() {
			repos = append(repos, el.AttrOr("data-value", ""))
		}
		return repos
	}
	home := homeList()
	require.Contains(t, home, "2")

	// the dragged order, on every page; an id the doer may not list is skipped, and nothing of it shows
	assert.Equal(t, []int64{1, 4, 2}, save(1, 4, 2, 1, 0))
	for _, path := range []string{aside, pageOf1, "/", "/?repo=user2/repo2"} {
		assert.Equal(t, []string{"1", "2"}, order(path), path)
		assert.Equal(t, "your order", words(path), path)
	}
	assert.NotContains(t, user2.MakeRequest(t, NewRequest(t, "GET", aside), http.StatusOK).Body.String(), "repo4")
	assert.Equal(t, home, homeList(), "Home's own list keeps its order")

	// a busier repository stays where it is
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{RepoID: 2, Index: 1, Title: "Waits", Status: agent.StatusPlanReady, Phase: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceWorktree, OwnerID: 2, DriverID: 2}))
	assert.Equal(t, []string{"1", "2"}, order(aside))

	// a move by a page that shows fewer keeps the others' places
	assert.Equal(t, []int64{2, 4, 1}, save(2, 1))
	assert.Equal(t, []int64{2, 4, 1}, save(1, 1, -1), "a repository alone keeps its place")

	// a listed repository the order lacks is on top, here the page's own, opened
	require.NoError(t, user_model.SetUserSetting(ctx, 2, "anorak.agents.layout", `{"task":{"hidden":["runs"]},"list":{"repos":[2]}}`))
	doc, repos := page(pageOf1)
	assert.Equal(t, []string{"1", "2"}, repos)
	assert.Equal(t, "true", doc.Find(`[data-repo="1"] .agent-sidebar-repo`).AttrOr("aria-expanded", ""))
	assert.Equal(t, "Move repo1", doc.Find("#agent-move-repo-1").AttrOr("aria-label", ""))

	// Reset of the list: the automatic order again, the cards' layout untouched
	layout := DecodeJSON(t, user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", anorak_service.AgentLayoutChange{Kind: "reset", Side: "list"}), http.StatusOK), anorak_service.AgentLayout{})
	assert.Empty(t, layout.List.Repos)
	assert.Equal(t, []string{"runs"}, layout.Task.Hidden)
	assert.Equal(t, []string{"2", "1"}, order(aside))
	assert.Equal(t, "automatic order", words(aside))
}

// TestAnorakSidebarOrderSections draws the task list's sections and the pinned tasks where the doer dragged them, with
// Projects among the sections once they may make one and the links always last.
func TestAnorakSidebarOrderSections(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	for i, title := range []string{"Seven", "Eight", "Nine", "Waits"} {
		status := agent.StatusDone
		if title == "Waits" {
			status = agent.StatusPlanReady
		}
		require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{RepoID: 1, Index: int64(7 + i), Title: title, Status: status, Phase: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceWorktree, OwnerID: 2, DriverID: 2}))
	}
	pin := func(index int64) int64 {
		t.Helper()
		require.NoError(t, anorak_model.PinAgentTask(ctx, 2, 1, index))
		pins, err := anorak_model.AgentTaskPinsOf(ctx, 2, 1)
		require.NoError(t, err)
		return pins[0].ID
	}
	seven, eight, nine := pin(7), pin(8), pin(9)
	user2 := loginUser(t, "user2")
	const aside = "/user2/repo1/agents/sidebar"
	page := func(path string) (doc *HTMLDoc, sections, pins string) {
		t.Helper()
		doc = NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
		names := func(selector string) string {
			var out []string
			for _, el := range doc.Find(selector).EachIter() {
				out = append(out, el.AttrOr("data-name", ""))
			}
			return strings.Join(out, ", ")
		}
		assert.Zero(t, doc.Find(".agent-sidebar-sections + .agent-sidebar-new-links").Next().Length(), "the links are last")
		assert.Equal(t, 1, doc.Find(".agent-sidebar-sections + .agent-sidebar-new-links").Length())
		return doc, names(".agent-sidebar-sections > .agent-sidebar-section"), names(".agent-sidebar-pins > .agent-sidebar-pinned")
	}
	change := func(change anorak_service.AgentLayoutChange) anorak_service.AgentListLayout {
		t.Helper()
		return DecodeJSON(t, user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", change), http.StatusOK), anorak_service.AgentLayout{}).List
	}
	sectionsTo := func(names ...string) []string {
		t.Helper()
		return change(anorak_service.AgentLayoutChange{Kind: "move", List: "sections", Names: names}).Sections
	}
	pinsTo := func(ids ...int64) []int64 {
		t.Helper()
		return change(anorak_service.AgentLayoutChange{Kind: "move", List: "pins", IDs: ids}).Pins
	}

	repoLimit := func(n int) {
		t.Helper()
		_, err := db.GetEngine(ctx).ID(2).Cols("max_repo_creation").Update(&user_model.User{MaxRepoCreation: n})
		require.NoError(t, err)
	}
	repoLimit(0)
	doc, sections, pins := page(aside)
	assert.Equal(t, "Pinned, Needs you, Ready to review, Running, Repositories", sections, "Anorak's order, without Projects for who may not make one")
	assert.Equal(t, "Nine, Eight, Seven", pins, "the latest pinned first")
	assert.Equal(t, "Ready to review, Running", doc.Find(".ghost").First().AttrOr("data-name", "")+", "+doc.Find(".ghost").Last().AttrOr("data-name", ""), "empty, for Customize alone")
	assert.Equal(t, 1, doc.Find("[data-section=needs] .agent-sidebar-task").Length())
	assert.Equal(t, "Move Needs you", doc.Find("[data-section=needs] .agent-sidebar-grip").AttrOr("aria-label", ""), "the title's dots alone: its tasks don't move")
	assert.Equal(t, "Move Nine", doc.Find(fmt.Sprintf("#agent-move-pin-%d", nine)).AttrOr("aria-label", ""))
	assert.False(t, doc.Find(".agent-sidebar-sections").HasClass("mine"))

	// sections: the ones not sent keep their places, on every page
	assert.Equal(t, []string{"repos", "needs", "review", "running", "projects", "pinned"}, sectionsTo("repos", "nope", "pinned", "repos"))
	for _, path := range []string{aside, "/"} {
		doc, sections, _ = page(path)
		assert.Equal(t, "Repositories, Needs you, Ready to review, Running, Pinned", sections, path)
		assert.True(t, doc.Find(".agent-sidebar-sections").HasClass("mine"), path)
		assert.Equal(t, "automatic order", doc.Find(".agent-sidebar-order").Text(), "the repositories' own order is another list")
	}

	// Projects takes its saved place once the doer has the group, and one the saved order lacks goes after Running
	repoLimit(-1)
	assert.Equal(t, "projects", sectionsTo("projects", "repos", "needs", "pinned")[0])
	doc, sections, _ = page(aside)
	assert.Equal(t, "Projects, Repositories, Ready to review, Running, Needs you, Pinned", sections)
	assert.Equal(t, 1, doc.Find("[data-section=projects] [data-new-project]").Length())
	require.NoError(t, user_model.SetUserSetting(ctx, 2, "anorak.agents.layout", `{"list":{"sections":["repos","pinned","tasks"]}}`))
	_, sections, _ = page(aside)
	assert.Equal(t, "Repositories, Pinned, Needs you, Ready to review, Running, Projects", sections)

	// pinned tasks: one the order lacks is on top, a move of fewer keeps the others' places
	assert.Equal(t, []int64{seven, nine}, pinsTo(seven, nine))
	_, _, pins = page(aside)
	assert.Equal(t, "Eight, Seven, Nine", pins)
	assert.Equal(t, []int64{nine, eight, seven}, pinsTo(nine, eight, seven))
	assert.Equal(t, []int64{seven, eight, nine}, pinsTo(seven, nine))
	_, _, pins = page("/")
	assert.Equal(t, "Seven, Eight, Nine", pins)

	// pinned again is a new pin, on top; the old one's id is skipped
	require.NoError(t, anorak_model.UnpinAgentTask(ctx, 2, 1, 8))
	_, _, pins = page(aside)
	assert.Equal(t, "Seven, Nine", pins)
	assert.NotEqual(t, eight, pin(8))
	_, _, pins = page(aside)
	assert.Equal(t, "Eight, Seven, Nine", pins)

	change(anorak_service.AgentLayoutChange{Kind: "reset", Side: "list"})
	doc, sections, pins = page(aside)
	assert.Equal(t, "Pinned, Needs you, Ready to review, Running, Projects, Repositories", sections)
	assert.Equal(t, "Eight, Nine, Seven", pins)
	assert.False(t, doc.Find(".agent-sidebar-sections").HasClass("mine"))
}

// TestAnorakSidebarOrderLinks draws a repository's links in the order the doer dragged them, kept with the ticks of its
// "+": by ticks, copies and a reset, for a repository without links of its own, and in the jump box.
func TestAnorakSidebarOrderLinks(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}
	user2 := loginUser(t, "user2")
	for _, repo := range []string{"repo1", "repo2"} {
		user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/"+repo+"/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	}
	set := func(repo, field, value string, more ...string) *HTMLDoc {
		t.Helper()
		values := map[string]string{field: value}
		if len(more) > 0 {
			values["on"] = more[0]
		}
		return NewHTMLParser(t, user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/"+repo+"/agents/sidebar/setup", values), http.StatusOK).Body)
	}
	links := func(path, repo string) string {
		t.Helper()
		var keys []string
		for _, el := range NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body).Find(`.agent-sidebar-repo-group[data-repo="` + repo + `"] .agent-sidebar-links > *`).EachIter() {
			keys = append(keys, el.AttrOr("data-link", "+"))
		}
		return strings.Join(keys, " ")
	}
	saved := func(repo int64) string {
		t.Helper()
		setups, err := anorak_model.AgentRepoSetupsOf(ctx, 2, []int64{repo})
		require.NoError(t, err)
		if setups[repo] == nil || !setups[repo].LinksSet {
			return "none"
		}
		return strings.Join(setups[repo].Links, " ")
	}
	const aside, pageOf1 = "/user2/repo1/agents/sidebar", "/user2/repo1/agents/shell"
	shipped, shippedIn2 := links(aside, "1"), links(aside, "2") // repo2 has no pull requests and no pipelines
	require.Contains(t, shipped, "code issues pulls ")
	require.True(t, strings.HasSuffix(shipped, " shell +"))

	// the first drag gives the repository links of its own: the shipped ones, moved, on every page
	order := func(shown string) string { return strings.ReplaceAll(strings.TrimSuffix(shown, " +"), " ", ",") }
	moved := "shell " + strings.TrimSuffix(shipped, " shell +") + " +"
	assert.Equal(t, "none", saved(1))
	popup := set("repo1", "order", order(moved))
	assert.Equal(t, "code", popup.Find(`[name="link"]`).First().AttrOr("value", ""), "the popup keeps Anorak's order")
	for _, path := range []string{aside, pageOf1, "/"} {
		assert.Equal(t, moved, links(path, "1"), path)
	}
	assert.Contains(t, saved(1), "saved", "ticked, though the repository has no saved work")
	assert.Equal(t, shippedIn2, links(aside, "2"), "that repository alone")

	// ticks keep the order: a new one goes last, an unticked one leaves the rest as they are
	require.NoError(t, anorak_model.SaveAgentRepoLinks(ctx, 2, 1, strings.Fields("pulls saved shell code")))
	set("repo1", "link", "issues", "true")
	set("repo1", "link", "code", "false")
	assert.Equal(t, "pulls saved shell issues", saved(1))
	set("repo1", "link", "pulls", "true")
	assert.Equal(t, "pulls saved shell issues", saved(1), "ticked already")

	// a move keeps the place of a ticked one the page didn't show, and ticks nothing
	set("repo1", "order", "issues,code,pulls,nope,issues,shell")
	assert.Equal(t, "issues saved pulls shell", saved(1))
	assert.Equal(t, "issues pulls shell +", links(aside, "1"))

	jump := user2.MakeRequest(t, NewRequest(t, "GET", "/user/agents/jump?q=repo1"), http.StatusOK).Body.String()
	var at []int
	for _, text := range []string{"Issues", "Pulls", "Terminal", "All tasks in repo1"} {
		at = append(at, strings.Index(jump, `aria-label="user2/repo1: `+text+`"`))
	}
	assert.IsIncreasing(t, at, "the jump box lists them in the same order")
	assert.Positive(t, at[0])

	// a copy takes the order along, and the first drag of a repository on the starting set copies that
	set("repo1", "do", "copy")
	assert.Equal(t, "issues shell +", links(aside, "2"))
	assert.Equal(t, "none", saved(2))
	set("repo2", "order", "shell,issues")
	assert.Equal(t, "shell saved pulls issues", saved(2))
	assert.Equal(t, "shell issues +", links(aside, "2"))
	assert.Equal(t, "issues pulls shell +", links(aside, "1"))

	// changes at once all land
	var wg sync.WaitGroup
	wg.Go(func() { set("repo2", "order", "pulls,shell,issues") })
	wg.Go(func() { set("repo2", "link", "drive", "true") })
	wg.Go(func() { set("repo2", "link", "code", "true") })
	wg.Wait()
	now := saved(2)
	assert.True(t, strings.HasPrefix(now, "pulls saved shell issues "), now)
	assert.ElementsMatch(t, strings.Fields("pulls saved shell issues drive code"), strings.Fields(now))

	set("repo1", "do", "reset")
	assert.Equal(t, shipped, links(aside, "1"), "Anorak's order")

	// Customize's Reset leaves the links alone
	user2.MakeRequest(t, NewRequestWithJSON(t, "POST", "/user/agents/layout", anorak_service.AgentLayoutChange{Kind: "reset", Side: "list"}), http.StatusOK)
	assert.Equal(t, now, saved(2))
}
