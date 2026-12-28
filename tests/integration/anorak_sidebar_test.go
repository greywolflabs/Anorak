// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakSidebarAcrossRepos lists the doer's tasks of every repo they may run agents in, and their pins of every
// repo they may read, each row acting on its own repo, on every page, its search too.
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
	assert.Contains(t, all, `<span class="agent-sidebar-where gt-ellipsis"><span class="repo-sq repo-c-grey" aria-hidden="true" data-tooltip-content="repo2"></span>repo2 · `, "grey until picked")
	assert.Contains(t, all, ` · <span class="agent-sidebar-waits">plan</span>`, "a pin waiting on the doer says why")
	assert.Contains(t, all, `Needs you</button> <span class="agent-sidebar-count-pill">1</span>`, "counted as Home counts it, though pinned")
	assert.NotContains(t, all, "Not mine to run", "not in a repo where the doer can't run agents")
	assert.Contains(t, all, `href="/user5/repo4/agents/2" data-title="Pinned elsewhere" data-unpin-url="/user5/repo4/agents/2/unpin"`, "a pin of a repo the doer reads, no rename")
	assert.Contains(t, all, `<span class="agent-dot agent-dot-done" aria-hidden="true"><svg `, "a finished task has a tick, no colour")
	assert.Contains(t, all, `data-open-url="/user2/repo2/agents/sidebar/open"`)
	assert.Contains(t, all, `class="agent-sidebar-repo-new" href="/?repo=user2/repo2" aria-label="New task in repo2"`, "a row starts a task in its repo")
	assert.Contains(t, all, `href="/user2/repo1/agents/shell"`, "the page's repo opened, with its parts")
	assert.NotContains(t, all, "Older private task", "a closed repo shows no tasks")

	search := func(query string) string { return get(user2, "/user2/repo1/agents/sidebar/search?"+query) }
	assert.Contains(t, search("q=older"), `href="/user2/repo2/agents/2"`, "search reaches every repo")
	assert.Contains(t, search("q=older&only=1"), `href="/user2/repo2/agents/2"`, "always")
	assert.NotContains(t, search("q=mine"), "Not mine to run")
	assert.Contains(t, search("q=older"), `<div class="agent-sidebar-history">`, "and the tasks found by what was said")
	assert.NotContains(t, search("q=o"), "agent-sidebar-history", "from two characters on")
	assert.NotContains(t, search("q=zz"), "agent-sidebar-history-scope", "of every repo, so nothing to widen")

	page := get(user2, "/user2/repo1/agents/shell") // a repo's workspace page lists every repo, its own opened
	assert.Contains(t, page, `href="/user2/repo2/agents/1" data-title="Private plan"`)
	assert.Contains(t, page, `aria-expanded="true" data-open-url="/user2/repo1/agents/sidebar/open"`)
	assert.Contains(t, page, `href="/user2/repo1/agents/shell" class="active" aria-current="page"`, "marking the open page")
	assert.Contains(t, page, `<a class="agent-sidebar-new" href="/?repo=user2/repo1">`, "New task is Home's box on the repo")
	assert.NotContains(t, page, "agent-sidebar-only")

	user4.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNotFound) // a repo they can't see
	user2.MakeRequest(t, NewRequest(t, "POST", "/user2/repo2/agents/sidebar/open"), http.StatusBadRequest)
	user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar"), `href="/user2/repo2/agents/2"`, "an opened repo shows its tasks")

	fold := func(values map[string]string, status int) {
		user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/sidebar/fold", values), status)
	}
	fold(map[string]string{"section": "needs"}, http.StatusBadRequest)
	fold(map[string]string{"section": "nope", "folded": "true"}, http.StatusBadRequest)
	folded := func(doc *HTMLDoc, id string) bool {
		return doc.Find(`[data-section="` + id + `"]`).HasClass("folded")
	}
	for _, id := range []string{"pinned", "repos"} {
		fold(map[string]string{"section": id, "folded": "true"}, http.StatusNoContent)
	}
	doc := NewHTMLParser(t, strings.NewReader(get(user2, "/")))
	assert.True(t, folded(doc, "pinned"), "remembered on every page with the list")
	assert.Equal(t, "false", doc.Find(`[data-section="pinned"] .agent-sidebar-fold`).AttrOr("aria-expanded", ""))
	assert.Equal(t, "· 2", doc.Find(`[data-section="pinned"] .agent-sidebar-folded-count`).Text(), "its tasks counted beside its title")
	assert.Equal(t, 2, doc.Find(`[data-section="pinned"] .agent-sidebar-task`).Length(), "still listed, for the search")
	assert.True(t, folded(doc, "repos"))
	assert.False(t, folded(doc, "needs"))
	fold(map[string]string{"section": "pinned", "folded": "false"}, http.StatusNoContent)
	doc = NewHTMLParser(t, strings.NewReader(get(user2, "/user2/repo1/agents/sidebar")))
	assert.False(t, folded(doc, "pinned"))
	assert.True(t, folded(doc, "repos"))
}

// heldAnswer holds its request before the first byte of the page, until release.
type heldAnswer struct {
	*httptest.ResponseRecorder
	once             sync.Once
	started, release chan struct{}
}

func (h *heldAnswer) Write(b []byte) (int, error) {
	h.once.Do(func() {
		close(h.started)
		<-h.release
	})
	return h.ResponseRecorder.Write(b)
}

// TestAnorakSidebarOpenDuringRefresh opens and closes a repo while a refresh that read the list before is still being
// answered.
func TestAnorakSidebarOpenDuringRefresh(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}
	session := loginUser(t, "user2")
	for _, open := range []string{"true", "false"} {
		t.Run("open="+open, func(t *testing.T) {
			refresh := NewRequest(t, "GET", "/user2/repo1/agents/sidebar").Request
			refresh.RemoteAddr = "test-mock:12345"
			refresh.AddCookie(session.GetRawCookie(setting.SessionConfig.CookieName))
			held := &heldAnswer{ResponseRecorder: httptest.NewRecorder(), started: make(chan struct{}), release: make(chan struct{})}
			done := make(chan struct{})
			go func() {
				defer close(done)
				testWebRoutes.ServeHTTP(held, refresh)
			}()
			finish := sync.OnceFunc(func() {
				close(held.release)
				<-done
			})
			defer finish()
			select {
			case <-held.started:
			case <-done:
				require.FailNow(t, "the refresh answered nothing", "status %d", held.Code)
			}
			session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/open", map[string]string{"open": open}), http.StatusNoContent)
			finish()
			assert.Equal(t, http.StatusOK, held.Code)
			list := session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusOK).Body.String()
			assert.Contains(t, list, `aria-expanded="`+open+`" data-open-url="/user2/repo2/agents/sidebar/open"`)
		})
	}
}

// TestAnorakSidebarOtherRepos lists, past the repos the doer may run agents in, those where they have saved work or a
// memory note but may not run agents any more, with only the links they may still open and never in Home's box; an
// empty repo they may run agents in is listed with its terminal.
func TestAnorakSidebarOtherRepos(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}
	_, err := db.GetEngine(ctx).ID(2).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
	require.NoError(t, err)
	session := loginUser(t, "user2")
	sidebar := func() string {
		return session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusOK).Body.String()
	}
	assert.NotContains(t, sidebar(), `data-open-url="/user2/repo2/agents/sidebar/open"`, "archived, with nothing of theirs there")

	require.NoError(t, db.Insert(ctx, &anorak_model.AgentSave{
		Operation: "01a1eb52-d2a5-71c2-82d5-86848515dcd9", SubjectKey: "repo2-build-3", OwnerID: 2, RepoID: 2, HostID: 1, UserID: 2, OSUser: "anorak-u",
		OSUID: 1002, Kind: agent.WorkspaceBuild, Task: 3, Gen: 1, Reason: agent.SaveRetired, State: anorak_model.SaveComplete,
	}))
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	require.NoError(t, anorak_service.SetMemoryNote(ctx, user2, memory.NoteMine, 16, "Uses tabs.", "")) // repo16 has no Agents unit
	list := sidebar()
	assert.Contains(t, list, `data-open-url="/user2/repo2/agents/sidebar/open"`, "their saved work's repo")
	assert.Contains(t, list, `data-open-url="/user2/repo16/agents/sidebar/open"`, "their note's repo")
	for _, repo := range []string{"repo2", "repo16"} {
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/"+repo+"/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	}
	list = sidebar()
	assert.Contains(t, list, `href="/user2/repo2/agents/saved"`)
	assert.Contains(t, list, `href="/user2/repo16/agents/memory"`)
	assert.NotContains(t, list, `href="/user2/repo2/agents/shell"`, "no terminal where they can't run agents")
	assert.NotContains(t, list, `href="/user2/repo16/agents/shell"`)
	assert.Contains(t, list, `href="/?repo=user2/repo1"`)
	assert.NotContains(t, list, `href="/?repo=user2/repo2"`, "nor a new task")
	assert.NotContains(t, list, `href="/?repo=user2/repo16"`)
	session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/agents/saved"), http.StatusOK)
	session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo16/agents/memory"), http.StatusOK)
	home := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/"), http.StatusOK).Body)
	assert.Equal(t, 1, home.Find(`.agents-home-repo-items .item[data-value="1"]`).Length())
	assert.Zero(t, home.Find(`.agents-home-repo-items .item[data-value="2"], .agents-home-repo-items .item[data-value="16"]`).Length(), "no new task there")
	assert.Equal(t, 1, home.Find(`#agent-sidebar [data-open-url="/user2/repo16/agents/sidebar/open"]`).Length(), "Home's list has them too")

	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/repos", &api.CreateRepoOption{Name: "empty"}).AddTokenAuth(token), http.StatusCreated)
	empty := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "empty"})
	if !empty.UnitEnabled(ctx, unit_model.TypeAgents) {
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: empty.ID, Type: unit_model.TypeAgents}))
	}
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/empty/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	list = sidebar()
	assert.Contains(t, list, `href="/user2/empty/agents/shell"`, "an empty repo's terminal, which the AI tab was the other way to")
	assert.NotContains(t, list, `href="/?repo=user2/empty"`, "Home starts no task in an empty repo")
	popup := session.MakeRequest(t, NewRequest(t, "GET", "/user2/empty/agents/sidebar/setup"), http.StatusOK).Body.String()
	assert.Contains(t, popup, `value="shell" checked>`)
	assert.NotContains(t, popup, `value="releases"`, "an empty repo has no releases")
	assert.NotContains(t, popup, `value="activity"`)

	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 1, CreatedFor: 16})) // an older version's hidden store
	assert.NotContains(t, sidebar(), `href="/?repo=user2/repo1"`, "nor in a hidden repo, which only its own page lists")
}

// TestAnorakSidebarLinks sets up the links of a repo in the doer's sidebar from its "+", for that repo and that person
// alone, copies them to all their repos, those made later too, and resets them
//.
func TestAnorakSidebarLinks(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}
	session := loginUser(t, "user2")
	sidebar := func() string {
		return session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar"), http.StatusOK).Body.String()
	}
	set := func(repo string, values map[string]string) string {
		return session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/"+repo+"/agents/sidebar/setup", values), http.StatusOK).Body.String()
	}
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)

	list := sidebar()
	for _, link := range []string{"/user2/repo1/src/branch/master", "/user2/repo1/issues", "/user2/repo1/pulls", "/user2/repo1/drive", "/user2/repo1/agents/shell"} {
		assert.Contains(t, list, `href="`+link+`"`, "today's links to start with")
	}
	assert.NotContains(t, list, `href="/user2/repo1/settings"`)
	assert.Contains(t, list, `aria-label="Set up repo1"`)
	popup := session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar/setup"), http.StatusOK).Body.String()
	assert.Contains(t, popup, `value="issues" checked>`)
	assert.Contains(t, popup, `value="settings">`, "offered to whom administers it, unticked")
	assert.Contains(t, session.MakeRequest(t, NewRequest(t, "GET", "/"), http.StatusOK).Body.String(), `data-setup-url="/user2/repo2/agents/sidebar/setup"`, "Home's list sets up a repo by its own address")
	reader := loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/agents/sidebar/setup"), http.StatusOK).Body.String()
	assert.Contains(t, reader, `value="issues" checked>`)
	assert.NotContains(t, reader, `value="settings"`, "not to a reader")
	assert.NotContains(t, reader, `value="shell"`, "nor a terminal where they can't run agents")

	assert.Contains(t, set("repo1", map[string]string{"link": "issues", "on": "false"}), `value="issues">`, "answers the popup again")
	set("repo1", map[string]string{"link": "settings", "on": "true"})
	list = sidebar()
	assert.NotContains(t, list, `href="/user2/repo1/issues"`)
	assert.Contains(t, list, `href="/user2/repo1/settings"`)
	assert.Contains(t, list, `href="/user2/repo2/issues"`, "for that repo alone")
	unittest.AssertCount(t, &anorak_model.AgentRepoSetup{RepoID: 1}, 1) // and that person alone

	set("repo1", map[string]string{"do": "copy"})
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
	MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/repos", &api.CreateRepoOption{Name: "later", AutoInit: true}).AddTokenAuth(token), http.StatusCreated)
	later := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "later"})
	if !later.UnitEnabled(ctx, unit_model.TypeAgents) {
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: later.ID, Type: unit_model.TypeAgents}))
	}
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/later/agents/sidebar/open", map[string]string{"open": "true"}), http.StatusNoContent)
	list = sidebar()
	for _, repo := range []string{"repo2", "later"} {
		assert.NotContains(t, list, `href="/user2/`+repo+`/issues"`, "copied to all")
		assert.Contains(t, list, `href="/user2/`+repo+`/settings"`)
	}

	set("repo1", map[string]string{"do": "reset"})
	list = sidebar()
	assert.Contains(t, list, `href="/user2/repo1/issues"`, "the shipped links back")
	assert.NotContains(t, list, `href="/user2/repo1/settings"`)
	assert.NotContains(t, list, `href="/user2/repo2/issues"`, "on that repo alone")

	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", map[string]string{"link": "nope", "on": "true"}), http.StatusBadRequest)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", map[string]string{"link": "issues"}), http.StatusBadRequest)
	loginUser(t, "user4").MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo2/agents/sidebar/setup", map[string]string{"do": "reset"}), http.StatusNotFound) // a repo they can't see
	emptyTestSession(t).MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", map[string]string{"do": "reset"}), http.StatusSeeOther)

	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/repos/user2/later").AddTokenAuth(token), http.StatusNoContent)
	unittest.AssertNotExistsBean(t, &anorak_model.AgentRepoSetup{RepoID: later.ID})
}

// TestAnorakSidebarRepoMarks gives a repo a colour and an icon from its popup, for the person who picked them alone:
// its sidebar row, its tasks' rows and search results, Home's prompt box, and its header show them
//.
func TestAnorakSidebarRepoMarks(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	enableAnorakAgents(t, 1)
	task := &anorak_model.AgentTask{RepoID: 1, Index: 7, Title: "Fix the build", Status: agent.StatusIdle, OwnerID: 2, DriverID: 2, Phase: agent.PhaseBuild, WorkspaceMode: agent.WorkspaceWorktree}
	require.NoError(t, db.Insert(ctx, task))
	user2, user4 := loginUser(t, "user2"), loginUser(t, "user4")
	get := func(session *TestSession, path string) string {
		return session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body.String()
	}
	set := func(values map[string]string) string {
		return user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", values), http.StatusOK).Body.String()
	}
	const (
		tile   = `<span class="repo-tile repo-c-blue" aria-hidden="true" data-color="blue" data-pick="octicon-rocket" data-fallback="octicon-repo"><svg`
		square = `<span class="repo-sq repo-c-blue" aria-hidden="true" data-tooltip-content="repo1"></span>repo1`
	)

	popup := get(user2, "/user2/repo1/agents/sidebar/setup")
	assert.Contains(t, popup, `aria-label="Grey" checked>`, "grey with the plain icon until picked")
	assert.Contains(t, popup, `aria-label="Repository" checked>`)
	assert.Contains(t, set(map[string]string{"color": "blue"}), `aria-label="Blue" checked>`, "answers the popup again")
	set(map[string]string{"icon": "rocket"})

	sidebar := get(user2, "/user2/repo1/agents/sidebar")
	assert.Contains(t, sidebar, `aria-label="Set up repo1" data-tooltip-content="Set up repo1" aria-haspopup="dialog" aria-expanded="false" aria-controls="agent-setup" data-repo="1" data-setup-url="/user2/repo1/agents/sidebar/setup">`+tile, "the repo's row, whose tile opens its popup")
	assert.Contains(t, sidebar, "octicon-rocket")
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar/search?q=build"), square+" · ", "a task's row in search results")
	home := get(user2, "/")
	assert.Contains(t, home, `&#34;color&#34;:&#34;blue&#34;,&#34;icon&#34;:&#34;octicon-rocket&#34;`, "the prompt box's repos")
	assert.Contains(t, home, `<span class="agents-home-repo-tile">`+tile, "its chip")
	assert.Contains(t, get(user2, "/user2/repo1/issues"), `<span class="repo-tile repo-c-blue big"`, "the repo's header")
	assert.Contains(t, get(user2, "/user2/repo1/agents/all"), `data-repo-id="1">`+tile, "the box naming the repo on its AI pages")

	assert.NotContains(t, get(user4, "/user2/repo1/issues"), "repo-c-blue", "another person sees their own, grey")
	assert.Contains(t, get(user4, "/user2/repo1/issues"), `<span class="repo-tile repo-c-grey big" aria-hidden="true" data-color="grey" data-pick="" data-fallback="octicon-repo">`)

	set(map[string]string{"link": "issues", "on": "false"})
	set(map[string]string{"do": "copy"})
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar"), tile, "copying links to all keeps the colour and icon")
	set(map[string]string{"do": "reset"})
	sidebar = get(user2, "/user2/repo1/agents/sidebar")
	assert.NotContains(t, sidebar, "repo-c-blue", "Reset puts back grey")
	assert.Contains(t, sidebar, `href="/user2/repo1/issues"`, "and the shipped links")

	for _, values := range []map[string]string{{"color": "red"}, {"icon": "octicon-rocket"}, {"color": "blue", "icon": "rocket"}} {
		user2.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/agents/sidebar/setup", values), http.StatusBadRequest)
	}

	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	repo1.Avatar = "uploaded"
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(ctx, repo1, "avatar"))
	set(map[string]string{"color": "teal"})
	header := NewHTMLParser(t, user2.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues"), http.StatusOK).Body).Find(".repo-header")
	assert.Equal(t, 1, header.Find("img.ui.avatar").Length(), "an uploaded picture stays in the header")
	assert.Zero(t, header.Find(".repo-tile").Length())
	assert.Contains(t, get(user2, "/user2/repo1/agents/sidebar"), "repo-c-teal", "while the sidebar shows the tile")
}

// TestAnorakSidebarFocus focuses one browser's task list and Home on a repo: set and ended by a POST, read for the
// focus before every cap, the top bar's count whole, ended by opening a page for another repo but never by a refresh,
// and forgotten once the repo can't run agents.
func TestAnorakSidebarFocus(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}
	insert := func(repo, index int64, title string, status agent.Status) {
		t.Helper()
		task := &anorak_model.AgentTask{
			OwnerID: 2, DriverID: 2, CreatorID: 2, RepoID: repo, Index: index, Title: title, Status: status, Phase: agent.PhaseBuild,
			WorkspaceMode: agent.WorkspaceWorktree, FailReason: "engine_failed", StatusSince: timeutil.TimeStampNow(),
		}
		require.NoError(t, db.Insert(ctx, task))
	}
	insert(2, 1, "Focused failure", agent.StatusFailed)
	insert(2, 2, "Focused pin", agent.StatusDone)
	insert(2, 3, "Focused run", agent.StatusRunning)
	require.NoError(t, anorak_model.PinAgentTask(ctx, 2, 2, 2))
	for i := range int64(50) { // inserted after repo2's, so as new or newer with higher IDs: they fill each group's 50
		insert(1, 100+i, "Busy failure", agent.StatusFailed)
		insert(1, 200+i, "Busy pin", agent.StatusDone)
		insert(1, 300+i, "Busy run", agent.StatusRunning)
		require.NoError(t, anorak_model.PinAgentTask(ctx, 2, 1, 200+i))
	}
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentTask{
		OwnerID: 2, DriverID: 2, CreatorID: 2, RepoID: 1, Index: 9, Title: "Add the retry", Status: agent.StatusIdle, Phase: agent.PhaseBuild,
		WorkspaceMode: agent.WorkspaceWorktree, PRIndex: 3, Branch: "branch2", BaseBranch: "master",
	}))
	session := loginUser(t, "user2")
	get := func(path string) string {
		t.Helper()
		return session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body.String()
	}
	focus := func(values map[string]string, status int) {
		t.Helper()
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/focus", values), status)
	}
	const focusedRow, focusedPin, focusedRun = `href="/user2/repo2/agents/1"`, `href="/user2/repo2/agents/2"`, `href="/user2/repo2/agents/3"`
	whole := get("/user2/repo1/agents/sidebar")
	assert.NotContains(t, whole, focusedRow, "past the 50 without a focus")
	assert.NotContains(t, whole, focusedPin)
	assert.NotContains(t, whole, focusedRun)
	assert.NotContains(t, whole, "data-focus", "no focus, no change")
	assert.Equal(t, 2, NewHTMLParser(t, strings.NewReader(whole)).Find(`.agent-sidebar-repo-group[data-can-focus]`).Length(), "each row's menu offers a focus")
	assert.Contains(t, get("/user/agents/home"), "Add the retry", "Overview's pull request")

	focus(nil, http.StatusBadRequest)
	focus(map[string]string{"repo": "99999"}, http.StatusNotFound)
	focus(map[string]string{"repo": "4"}, http.StatusNotFound) // user5's, which user2 reads but may not run agents in
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/focus", map[string]string{"repo": "2"}).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
	assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "data-focus")
	focus(map[string]string{"repo": "2"}, http.StatusNoContent)

	doc := NewHTMLParser(t, strings.NewReader(get("/user2/repo1/agents/sidebar"))) // a refresh of repo1's page
	sections := doc.Find(".agent-sidebar-sections")
	assert.Equal(t, "2", sections.AttrOr("data-focus", ""))
	assert.Equal(t, "50", sections.AttrOr("data-elsewhere", ""), "repo1's, from this read")
	assert.Equal(t, 1, doc.Find(`[data-section="needs"] `+`a[`+focusedRow+`]`).Length(), "read for the focus before the cap")
	assert.Equal(t, 1, doc.Find(`.agent-sidebar-pins a[`+focusedPin+`]`).Length())
	assert.Equal(t, 1, doc.Find(`[data-section="running"] a[`+focusedRun+`]`).Length())
	assert.Equal(t, "1", doc.Find(`[data-section="needs"] .agent-sidebar-count-pill`).Text())
	assert.Zero(t, doc.Find(`a[href^="/user2/repo1/agents/1"], a[href^="/user2/repo1/agents/2"], a[href="/user2/repo1/agents/9"]`).Length(), "no row of repo1's")
	assert.Equal(t, 1, doc.Find(`[data-open-url="/user2/repo1/agents/sidebar/open"]`).Length(), "though the page's repo stays listed")
	assert.Equal(t, "2", doc.Find(`.agent-sidebar-repo-group[data-can-focus]`).AttrOr("data-repo", ""), "listed for the page alone, repo1's menu offers none")
	assert.Equal(t, `true`, doc.Find(`[data-open-url="/user2/repo2/agents/sidebar/open"]`).AttrOr("aria-expanded", ""), "the focused group opened")
	assert.Contains(t, get("/user/agents/needs-you"), `data-count="51"`, "the top bar counts everything, after a focused read too")
	assert.Equal(t, "50 need you elsewhere", strings.TrimSpace(doc.Find(".agent-sidebar-elsewhere-text").Text()))
	assert.Equal(t, 1, doc.Find(".agent-sidebar-elsewhere button[data-focus-all]").Length(), "Show all")
	assert.NotContains(t, doc.Find(`[data-section="needs"] a[`+focusedRow+`] .agent-sidebar-where`).Text(), "repo2", "the one focused isn't named above its group")

	list := NewHTMLParser(t, strings.NewReader(get("/user/agents/focus")))
	assert.Equal(t, "false", list.Find("#agent-focus-all").AttrOr("aria-selected", ""))
	assert.Equal(t, "true", list.Find("#agent-focus-2").AttrOr("aria-selected", ""), "the focused one ticked")
	assert.Equal(t, 1, list.Find("#agent-focus-2 .agent-focus-tick").Length())
	assert.True(t, strings.HasPrefix(list.Find("#agent-focus-1 .agent-focus-count").Text(), "50"), "its amber number")
	assert.Equal(t, "/user2/repo2/agents/sidebar/setup", list.Find("#agent-focus-2 .agent-focus-gear").AttrOr("data-setup-url", ""))
	assert.Equal(t, "user2/repo1", list.Find("#agent-focus-1").AttrOr("data-name", ""))
	assert.Zero(t, list.Find("#agent-focus-4").Length(), "only what the task list lists")
	page := NewHTMLParser(t, strings.NewReader(get("/user/agents/home")))
	assert.Equal(t, "repo2", strings.TrimSpace(page.Find(".agents-home-focus-chip .gt-ellipsis").Text()), "Home's chip")
	assert.Equal(t, "End the focus on repo2", page.Find(`.agents-home-focus-x[data-focus-remove="2"]`).AttrOr("aria-label", ""))
	home := get("/user/agents/home")
	assert.Contains(t, home, `class="agents-home-grid" data-focus="2" data-focus-start="2"`)
	assert.NotContains(t, home, "Add the retry", "Overview's pull requests narrowed")

	ended := func(path, msg string) {
		t.Helper()
		get(path)
		assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "data-focus", msg)
	}
	kept := func(path, msg string) {
		t.Helper()
		get(path)
		assert.Contains(t, get("/user/agents/sidebar"), `data-focus="2"`, msg)
	}
	kept("/user2/repo1/agents/sidebar?sel=1", "a refresh never ends it")
	kept("/user/agents/sidebar?repo=user2/repo1", "nor Home's")
	kept("/user2/repo2/agents/shell", "a page of the focused repo")
	button := NewHTMLParser(t, strings.NewReader(get("/user2/repo2/agents/shell"))).Find("button.agent-sidebar-focus")
	assert.Equal(t, "Focus: repo2", button.AttrOr("aria-label", ""), "the button wears the focus")
	assert.Equal(t, 1, button.Find(".repo-tile").Length())
	kept("/?repo=user2/repo2", "Home asked for it")
	assert.Contains(t, get("/"), `data-action="/user2/repo2/agents"`, "the prompt box starts on it")
	ended("/?repo=user2/repo1", "Home asked for another")
	focus(map[string]string{"repo": "2"}, http.StatusNoContent)
	ended("/user2/repo1/agents/shell", "a page of another repo")
	focus(map[string]string{"repo": "2"}, http.StatusNoContent)
	focus(map[string]string{"all": "true"}, http.StatusNoContent)
	assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "data-focus", "all again")
	assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "agent-sidebar-elsewhere")
	assert.Equal(t, "true", NewHTMLParser(t, strings.NewReader(get("/user/agents/focus"))).Find("#agent-focus-all").AttrOr("aria-selected", ""), "All ticked")
	assert.Equal(t, "Focus on a project or repository: none", NewHTMLParser(t, strings.NewReader(get("/user2/repo1/agents/shell"))).Find("button.agent-sidebar-focus").AttrOr("aria-label", ""))
	assert.NotContains(t, get("/user/agents/home"), "agents-home-focus")

	focus(map[string]string{"repo": "2"}, http.StatusNoContent) // several
	focus(map[string]string{"add": "1"}, http.StatusNoContent)
	focus(map[string]string{"add": "1"}, http.StatusNoContent) // in already
	focus(map[string]string{"add": "4"}, http.StatusNotFound)
	focus(map[string]string{"remove": "0"}, http.StatusBadRequest)
	focus(map[string]string{"add": "1", "remove": "2"}, http.StatusBadRequest)
	doc = NewHTMLParser(t, strings.NewReader(get("/user2/repo1/agents/sidebar")))
	sections = doc.Find(".agent-sidebar-sections")
	assert.Equal(t, "2,1", sections.AttrOr("data-focus", ""))
	assert.Equal(t, "repo2, repo1", sections.AttrOr("data-focus-name", ""))
	assert.Zero(t, doc.Find(".agent-sidebar-elsewhere").Length(), "nothing needs user2 outside the two")
	assert.Contains(t, doc.Find(`[data-section="needs"] .agent-sidebar-task .agent-sidebar-where`).First().Text(), "repo1", "with two, rows name their repo")
	assert.Equal(t, 5, doc.Find(`.agent-sidebar-repo-group[data-repo="1"] .agent-sidebar-task`).Length(), "each group its latest, not 50")
	assert.Equal(t, `true`, doc.Find(`[data-open-url="/user2/repo1/agents/sidebar/open"]`).AttrOr("aria-expanded", ""), "the one added opened")
	list = NewHTMLParser(t, strings.NewReader(get("/user/agents/focus")))
	assert.Equal(t, "true", list.Find("#agent-focus-1").AttrOr("aria-selected", ""))
	assert.Equal(t, "true", list.Find("#agent-focus-2").AttrOr("aria-selected", ""))
	button = NewHTMLParser(t, strings.NewReader(get("/user2/repo2/agents/shell"))).Find("button.agent-sidebar-focus")
	assert.Equal(t, "Focus: repo2, repo1", button.AttrOr("aria-label", ""))
	assert.Equal(t, "+1", button.Find(".agent-sidebar-focus-more").Text())
	page = NewHTMLParser(t, strings.NewReader(get("/user/agents/home")))
	assert.Equal(t, 2, page.Find(".agents-home-focus-chip").Length())
	assert.Equal(t, "Take repo1 out of the focus", page.Find(`.agents-home-focus-x[data-focus-remove="1"]`).AttrOr("aria-label", ""))
	assert.Equal(t, "1", page.Find(".agents-home-grid").AttrOr("data-focus-start", ""), "the one of the latest task")
	enableAnorakAgents(t, 16)
	focus(map[string]string{"add": "16"}, http.StatusNoContent)
	assert.Equal(t, "+2", NewHTMLParser(t, strings.NewReader(get("/user2/repo2/agents/shell"))).Find("button.agent-sidebar-focus .agent-sidebar-focus-more").Text(), "three")
	assert.Equal(t, 3, NewHTMLParser(t, strings.NewReader(get("/user/agents/home"))).Find(".agents-home-focus-chip").Length())
	focus(map[string]string{"remove": "1"}, http.StatusNoContent)
	doc = NewHTMLParser(t, strings.NewReader(get("/user/agents/sidebar")))
	assert.Equal(t, "2,16", doc.Find(".agent-sidebar-sections").AttrOr("data-focus", ""), "the others stay")
	assert.Contains(t, doc.Find(".agent-sidebar-elsewhere").Text(), "50 need you elsewhere", "all but the focused ones")
	kept2 := func(path, want, msg string) {
		t.Helper()
		get(path)
		assert.Contains(t, get("/user/agents/sidebar"), `data-focus="`+want+`"`, msg)
	}
	kept2("/?repo=user2/repo16", "2,16", "Home asked for one of them")
	_, err := db.GetEngine(ctx).ID(16).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
	require.NoError(t, err)
	kept2("/user2/repo2/agents/shell", "2", "one of several lost: the others stay")
	_, err = db.GetEngine(ctx).ID(16).Cols("is_archived").Update(&repo_model.Repository{IsArchived: false})
	require.NoError(t, err)
	focus(map[string]string{"remove": "16"}, http.StatusNoContent) // out already
	focus(map[string]string{"add": "1"}, http.StatusNoContent)
	ended("/?repo=user2/repo16", "Home asked for one outside")
	focus(map[string]string{"repo": "1"}, http.StatusNoContent)
	focus(map[string]string{"remove": "1"}, http.StatusNoContent)
	assert.NotContains(t, get("/user/agents/sidebar"), "data-focus", "the last one out ends it")

	focus(map[string]string{"repo": "1"}, http.StatusNoContent)
	assert.Contains(t, get("/user/agents/home"), "Add the retry", "the focused repo's pull request")
	archived := func(on bool) {
		t.Helper()
		_, err := db.GetEngine(ctx).ID(1).Cols("is_archived").Update(&repo_model.Repository{IsArchived: on})
		require.NoError(t, err)
	}
	archived(true)
	assert.NotContains(t, get("/user2/repo2/agents/sidebar"), "data-focus", "no agents to run there any more")
	archived(false)
	assert.Contains(t, get("/user2/repo2/agents/sidebar"), `data-focus="1"`, "a refresh only ignored it")
	archived(true)
	get("/")
	archived(false)
	assert.NotContains(t, get("/user2/repo2/agents/sidebar"), "data-focus", "a page opened meanwhile forgot it")

	focus(map[string]string{"repo": "2"}, http.StatusNoContent)
	_, err = db.GetEngine(ctx).Where("repo_id = 2").Cols("archived").Update(&anorak_model.AgentTask{Archived: true})
	require.NoError(t, err)
	assert.Contains(t, get("/user2/repo1/agents/sidebar"), "No tasks in repo2 yet", "a focus with nothing in it")
	_, err = db.GetEngine(ctx).Where("repo_id = 2 AND type = ?", unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "data-focus", "agents switched off there")
	enableAnorakAgents(t, 2)
	focus(map[string]string{"repo": "2"}, http.StatusNoContent)
	_, err = db.DeleteByID[repo_model.Repository](ctx, 2)
	require.NoError(t, err)
	assert.NotContains(t, get("/user2/repo1/agents/sidebar"), "data-focus", "gone")
}

// TestAnorakTaskListBeside puts the doer's task list beside the pages that are no AI page, read with the page only
// where this browser showed it last, and never beside the pages that set things up
//.
func TestAnorakTaskListBeside(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	ctx := t.Context()
	session, admin := loginUser(t, "user2"), loginUser(t, "user1")
	page := func(session *TestSession, path string) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
	}
	const host, list = ".full.height > .agent-list-page", ".agent-list-page > #agent-sidebar"
	assert.Zero(t, page(session, "/user2/repo1").Find(host).Length(), "nobody with a Home, no list")
	for _, repo := range []int64{1, 2} {
		enableAnorakAgents(t, repo)
	}

	code := page(session, "/user2/repo1")
	whole := code.Find(host).AttrOr("data-whole-url", "")
	assert.Equal(t, "/user/agents/sidebar/whole?at=code&beside=user2%2Frepo1", whole)
	assert.Equal(t, "false", code.Find(host).AttrOr("data-shown", ""))
	assert.Equal(t, 1, code.Find(".agent-list-page > .agent-list-shell").Length(), "hidden until this browser says otherwise: the page read no list")
	assert.Zero(t, code.Find("#agent-sidebar").Length())
	assert.Equal(t, 1, code.Find(".agent-list-page > .agent-list-edge .agent-list-tab").Length())
	assert.Equal(t, 1, code.Find(".agent-list-page > .agent-list-main .page-content").Length(), "the page itself beside it")
	asked := page(session, whole)
	assert.Equal(t, "page", asked.Find("#agent-sidebar #agent-move-link-1-code").AttrOr("aria-current", ""), "the script's read is the list the page would have had")

	session.MakeRequest(t, NewRequest(t, "POST", "/user/agents/sidebar/shown"), http.StatusBadRequest)
	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/sidebar/shown", map[string]string{"shown": "true"}), http.StatusNoContent)
	beside := func(path string) *HTMLDoc {
		t.Helper()
		doc := page(session, path)
		require.Equal(t, 1, doc.Find(list).Length(), path)
		return doc
	}
	refreshOf := func(doc *HTMLDoc) (string, url.Values) {
		t.Helper()
		refresh, err := url.Parse(doc.Find("#agent-sidebar").AttrOr("data-url", ""))
		require.NoError(t, err)
		return refresh.String(), refresh.Query()
	}
	code = beside("/user2/repo1")
	assert.Equal(t, "true", code.Find(host).AttrOr("data-shown", ""))
	_, hasWhole := code.Find(host).Attr("data-whole-url")
	assert.False(t, hasWhole)
	assert.Equal(t, "/?repo=user2/repo1", code.Find(".agent-sidebar-new").AttrOr("href", ""), "New task starts in the page's repository")
	assert.Equal(t, "true", code.Find(`[data-open-url="/user2/repo1/agents/sidebar/open"]`).AttrOr("aria-expanded", ""))
	for path, link := range map[string]string{"/user2/repo1": "code", "/user2/repo1/issues": "issues", "/user2/repo1/pulls": "pulls", "/user2/repo1/settings": ""} {
		lit := beside(path).Find(`#agent-sidebar a[aria-current="page"]`)
		assert.Equal(t, link, lit.AttrOr("data-link", ""), path) // Settings is no link of the row until a person adds it
	}
	refresh, query := refreshOf(code)
	assert.Equal(t, []string{"user2/repo1", "code"}, []string{query.Get("beside"), query.Get("at")})
	rows := page(session, refresh)
	assert.Equal(t, "page", rows.Find("#agent-move-link-1-code").AttrOr("aria-current", ""), "the refresh keeps the page's repository open and its link lit")
	assert.Zero(t, rows.Find("#agent-sidebar").Length(), "the rows alone")

	for _, path := range []string{"/user/settings", "/org/org3/settings", "/", "/user2/repo1/agents/memory"} {
		assert.Zero(t, page(session, path).Find(".agent-list-page").Length(), path)
	}
	assert.Zero(t, page(admin, "/-/admin").Find(".agent-list-page").Length())
	assert.Equal(t, 1, page(admin, "/user2/repo1").Find(".agent-list-page > .agent-list-shell").Length(), "each browser on its own")
	assert.Zero(t, NewHTMLParser(t, MakeRequest(t, NewRequest(t, "GET", "/user2/repo1"), http.StatusOK).Body).Find(".agent-list-page").Length(), "signed out")

	_, err := db.GetEngine(ctx).ID(2).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
	require.NoError(t, err)
	for _, path := range []string{"/user5/repo4", "/user2/repo16", "/user2/repo2", "/explore/repos"} { // read only, no Agents unit, archived, no repository
		doc := beside(path)
		_, query := refreshOf(doc)
		assert.Empty(t, query.Get("beside"), path)
		assert.Equal(t, "/", doc.Find(".agent-sidebar-new").AttrOr("href", ""), path)
		assert.Zero(t, doc.Find(`#agent-sidebar [aria-expanded="true"][data-open-url], #agent-sidebar a[aria-current="page"]`).Length(), path)
	}

	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/focus", map[string]string{"repo": "1"}), http.StatusNoContent)
	_, err = db.GetEngine(ctx).ID(2).Cols("is_archived").Update(&repo_model.Repository{IsArchived: false})
	require.NoError(t, err)
	outside := beside("/user2/repo2")
	assert.Equal(t, "1", outside.Find(".agent-sidebar-sections").AttrOr("data-focus", ""), "a page outside the focus leaves it on")
	assert.Zero(t, outside.Find(`[data-open-url="/user2/repo2/agents/sidebar/open"]`).Length(), "and is not listed")
	rows = page(session, "/user/agents/sidebar?beside=user2/repo2&at=code")
	assert.Equal(t, "1", rows.Find(".agent-sidebar-sections").AttrOr("data-focus", ""), "nor does a refresh naming it end the focus")
	assert.Zero(t, rows.Find(`[data-open-url="/user2/repo2/agents/sidebar/open"]`).Length())

	session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/agents/sidebar/shown", map[string]string{"shown": "false"}), http.StatusNoContent)
	assert.Equal(t, 1, page(session, "/user2/repo1").Find(".agent-list-page > .agent-list-shell").Length(), "hidden again, the next page reads none")
}
