// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakMakeProject: what a project's repository is made of, and that nothing is left of one that fails.
func TestAnorakMakeProject(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	t.Cleanup(test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true)))
	ctx := t.Context()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	code := func(err error) string {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			return ae.Code
		}
		return ""
	}

	t.Run("Made", func(t *testing.T) {
		defer test.MockVariableValue(&unit_model.DefaultRepoUnits, []unit_model.Type{unit_model.TypeCode, unit_model.TypeIssues, unit_model.TypePullRequests})()
		doer.LastRepoVisibility = false
		require.NoError(t, user_model.UpdateUserCols(ctx, doer, "last_repo_visibility"))

		made, err := anorak_service.MakeProject(ctx, doer, anorak_service.NewProject{Name: " Home <lab> plans ", Color: "teal", Icon: "rocket"})
		require.NoError(t, err)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: made.ID})
		assert.Equal(t, "home-lab-plans", repo.Name)
		assert.True(t, repo.IsPrivate)
		assert.False(t, repo.IsEmpty)
		assert.Equal(t, repo_model.RepositoryReady, repo.Status)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}).LastRepoVisibility, "the New Repository form keeps its choice")
		require.NoError(t, repo.LoadUnits(ctx))
		units := []unit_model.Type{}
		for _, u := range repo.Units {
			units = append(units, u.Type)
		}
		assert.ElementsMatch(t, []unit_model.Type{unit_model.TypeCode, unit_model.TypeAgents}, units)

		p, err := anorak_model.ProjectOf(ctx, repo.ID)
		require.NoError(t, err)
		assert.Equal(t, "Home <lab> plans", p.Name)
		assert.Equal(t, doer.ID, p.OwnerID)
		setups, err := anorak_model.AgentRepoSetupsOf(ctx, doer.ID, []int64{repo.ID})
		require.NoError(t, err)
		assert.Equal(t, anorak_model.AgentRepoMark{Color: "teal", Icon: "rocket", Project: true}, setups[repo.ID].Mark())

		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		defer gitRepo.Close()
		commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
		require.NoError(t, err)
		assert.Equal(t, doer.GetEmail(), commit.Author.Email)
		readme, err := commit.GetFileContent(ctx, gitRepo, "README.md", 1024)
		if assert.NoError(t, err) {
			assert.Equal(t, "# Home \\<lab> plans\n", readme)
		}

		_, err = anorak_service.MakeProject(ctx, doer, anorak_service.NewProject{Name: "HOME <LAB> plans"})
		assert.Equal(t, "name_taken", code(err))
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, doer, repo, "plans"))
		is, err := anorak_model.IsProject(ctx, repo.ID)
		require.NoError(t, err)
		assert.True(t, is, "its address is no part of the mark")

		_, err = anorak_service.MakeProject(ctx, doer, anorak_service.NewProject{Name: "x", Color: "mauve"})
		assert.Equal(t, "invalid", code(err))

		other := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, repo_service.TransferOwnershipDirectly(ctx, doer, other, repo))
		assert.Equal(t, other.ID, unittest.AssertExistsAndLoadBean(t, &anorak_model.Project{RepoID: repo.ID}).OwnerID, "the mark follows the repository")
		require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, repo.ID))
		unittest.AssertNotExistsBean(t, &anorak_model.Project{RepoID: repo.ID})
	})

	t.Run("AtOnce", func(t *testing.T) {
		names := []string{"At once", "At once", "At, once"} // the third shares only the address
		errs := make([]error, len(names))
		var wg sync.WaitGroup
		for i, name := range names {
			wg.Go(func() {
				own := *doer
				_, errs[i] = anorak_service.MakeProject(ctx, &own, anorak_service.NewProject{Name: name})
			})
		}
		wg.Wait()
		assert.ElementsMatch(t, []string{"", "name_taken"}, []string{code(errs[0]), code(errs[1])})
		require.NoError(t, errs[2])
		unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: doer.ID, LowerName: "at-once"})
		unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: doer.ID, LowerName: "at-once-2"})
	})

	t.Run("Failed", func(t *testing.T) {
		restore := test.MockVariableValue(&setting.Repository.DefaultBranch, "no..branch")
		_, err := anorak_service.MakeProject(ctx, doer, anorak_service.NewProject{Name: "Cut short"})
		restore()
		require.Error(t, err)
		unittest.AssertNotExistsBean(t, &repo_model.Repository{OwnerID: doer.ID, LowerName: "cut-short"})
		unittest.AssertNotExistsBean(t, &anorak_model.Project{LowerName: "cut short"})

		repo, err := anorak_service.MakeProject(ctx, doer, anorak_service.NewProject{Name: "Cut short"})
		require.NoError(t, err)
		assert.Equal(t, "cut-short", repo.Name)
	})
}

// TestAnorakProjectsOnHome: the New project popup's three requests, and the project they make in Home's sidebar and
// prompt box; switched off, no page offers one, and those made stay listed.
func TestAnorakProjectsOnHome(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	session := loginUser(t, "user2")
	page := func(path string) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", path), http.StatusOK).Body)
	}
	const newProject, address = "/user/agents/projects/new", "/user/agents/projects/address?name="
	post := func(values map[string]string, status int) string {
		t.Helper()
		return session.MakeRequest(t, NewRequestWithValues(t, "POST", newProject, values), status).Body.String()
	}

	repoLimit := func(n int) {
		t.Helper()
		_, err := db.GetEngine(t.Context()).ID(2).Cols("max_repo_creation").Update(&user_model.User{MaxRepoCreation: n})
		require.NoError(t, err)
	}
	repoLimit(0)
	home := page("/")
	assert.Zero(t, home.Find("[data-new-project], #new-project, .agent-sidebar-projects, .agents-home-projects-head, .agents-home-new-project").Length(), "not for who may not make one")
	session.MakeRequest(t, NewRequest(t, "GET", newProject), http.StatusNotFound)
	session.MakeRequest(t, NewRequest(t, "GET", address+"x"), http.StatusNotFound)
	assert.Contains(t, post(map[string]string{"name": "x"}, http.StatusForbidden), `"refused":`)

	repoLimit(-1)
	home = page("/")
	assert.Equal(t, 1, home.Find("#navbar [data-new-project]").Length())
	assert.Equal(t, 1, home.Find("#new-project").Length())
	assert.Equal(t, 1, home.Find(".agent-sidebar-projects [data-new-project]").Length(), "the group shows before the first project")
	assert.Equal(t, 1, home.Find(".agents-home-new-project").Length())
	form := page(newProject)
	assert.Equal(t, "grey", form.Find("[name=color][checked]").AttrOr("value", ""))
	assert.Equal(t, "comment", form.Find("[name=icon][checked]").AttrOr("value", ""))

	says := func(name string) string {
		t.Helper()
		return session.MakeRequest(t, NewRequest(t, "GET", address+url.QueryEscape(name)), http.StatusOK).Body.String()
	}
	assert.JSONEq(t, `{"line":"Private · user2/home-lab-plans"}`, says("Home lab plans"))
	assert.JSONEq(t, `{"line":"user2/repo1 is taken. Private · user2/repo1-2"}`, says("Repo1"))
	assert.JSONEq(t, `{"refused":"A name is one line of 1 to 100 characters."}`, says(strings.Repeat("x", 101)))

	made := struct {
		Link string `json:"link"`
		Repo struct {
			ID      int64  `json:"id"`
			Short   string `json:"short"`
			Color   string `json:"color"`
			Icon    string `json:"icon"`
			Seen    string `json:"seen"`
			Project bool   `json:"project"`
		} `json:"repo"`
	}{}
	body := post(map[string]string{"name": "Home <lab> plans", "color": "teal", "icon": "rocket"}, http.StatusCreated)
	require.NoError(t, json.Unmarshal([]byte(body), &made))
	assert.Equal(t, "/?repo=user2/home-lab-plans", made.Link)
	assert.Equal(t, []any{"Home <lab> plans", "teal", "octicon-rocket", "only_you", true}, []any{made.Repo.Short, made.Repo.Color, made.Repo.Icon, made.Repo.Seen, made.Repo.Project})
	assert.JSONEq(t, `{"refused":"You already have a project called home <LAB> plans."}`, says("home <LAB> plans"))
	post(map[string]string{"name": "Home <lab> plans"}, http.StatusConflict)

	links := func(doc *HTMLDoc) (got []string) {
		group := doc.Find(".agent-sidebar-projects .agent-sidebar-repo-group")
		assert.Equal(t, 1, group.Length())
		assert.Equal(t, "Home <lab> plans", strings.TrimSpace(group.Find(".agent-sidebar-repo-name").Text()), "by its name alone")
		assert.Zero(t, group.Find(".agent-sidebar-grip").Length())
		for _, a := range group.Find(".agent-sidebar-links a").EachIter() {
			got = append(got, strings.TrimSpace(a.Text()))
		}
		return got
	}
	home = page(made.Link)
	assert.Equal(t, []string{"Files", "Drive", "Memory", "Terminal"}, links(home), "opened, as it was just made")
	assert.Zero(t, home.Find(`.agent-sidebar-repos [data-name="Home <lab> plans"]`).Length())
	assert.Equal(t, 1, home.Find(`.agent-sidebar-repos .agent-sidebar-repo-group[data-repo="1"]`).Length())
	assert.Equal(t, 1, home.Find(".agents-home-compose[data-project]").Length(), "picked")
	assert.Equal(t, "Home <lab> plans", strings.TrimSpace(home.Find(".agents-home-repo > .text").Text()))
	assert.Equal(t, "Only you can see this task", home.Find(".agents-home-seen").Text())
	items := home.Find(".agents-home-repo-items").Children()
	assert.True(t, items.Eq(0).HasClass("agents-home-projects-head"))
	assert.True(t, items.Eq(1).HasClass("agents-home-project"))
	assert.True(t, items.Eq(2).HasClass("agents-home-repos-head"), "projects first")

	setup := "/user2/home-lab-plans/agents/sidebar/setup"
	popup := page(setup)
	assert.Equal(t, 1, popup.Find(`[value=settings]`).Length())
	assert.Zero(t, popup.Find(`[value=issues], [value=pulls], [value=releases]`).Length(), "only a project's parts")
	set := func(path string, values map[string]string) {
		session.MakeRequest(t, NewRequestWithValues(t, "POST", path, values), http.StatusOK)
	}
	for _, link := range []string{"code", "memory", "drive"} {
		set("/user2/repo1/agents/sidebar/setup", map[string]string{"link": link, "on": "false"})
	}
	set("/user2/repo1/agents/sidebar/setup", map[string]string{"do": "copy"})
	assert.Equal(t, []string{"Files", "Terminal"}, links(page("/")), "a starting set without the code keeps a project's Files")

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: made.Repo.ID})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), perm.AccessModeRead))
	assert.Equal(t, "Anyone who can see this project can see this task", page(made.Link).Find(".agents-home-seen").Text())

	repoLimit(0)
	home = page("/")
	assert.Zero(t, home.Find("[data-new-project], #new-project, .agents-home-new-project").Length())
	assert.Equal(t, []string{"Files", "Terminal"}, links(home), "one made stays")
}

// TestAnorakStarterProject: Home makes everyone who may make projects one General questions, once, picked in the
// prompt box only when there's nothing else to start in.
func TestAnorakStarterProject(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	enableAnorakAgents(t, 1)
	defer test.MockVariableValue(&setting.AnorakAgents.StarterProject, true)()
	ctx := t.Context()
	home := func(session *TestSession) *HTMLDoc {
		t.Helper()
		return NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/"), http.StatusOK).Body)
	}
	starters := func(userID int64) int {
		return unittest.GetCount(t, &anorak_model.Project{OwnerID: userID})
	}
	repoLimit := func(userID int64, n int) {
		_, err := db.GetEngine(ctx).ID(userID).Cols("max_repo_creation").Update(&user_model.User{MaxRepoCreation: n})
		require.NoError(t, err)
	}
	ensure := func(doer *user_model.User) error {
		_, err := anorak_service.EnsureStarterProject(ctx, doer, "General questions", "About it.")
		return err
	}

	t.Run("NewPerson", func(t *testing.T) {
		session := loginUser(t, "user8")
		repoLimit(8, 0)
		home(session)
		assert.Zero(t, starters(8), "not while they can't make repositories")
		unittest.AssertNotExistsBean(t, &anorak_model.StarterProject{UserID: 8})

		repoLimit(8, -1)
		doc := home(session)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 8, LowerName: "general-questions"})
		assert.Equal(t, "General questions", unittest.AssertExistsAndLoadBean(t, &anorak_model.Project{RepoID: repo.ID}).Name)
		assert.Equal(t, repo.ID, unittest.AssertExistsAndLoadBean(t, &anorak_model.StarterProject{UserID: 8}).RepoID)
		setups, err := anorak_model.AgentRepoSetupsOf(ctx, 8, []int64{repo.ID})
		require.NoError(t, err)
		assert.Equal(t, anorak_model.AgentRepoMark{Color: "purple", Project: true}, setups[repo.ID].Mark())
		gitRepo, err := git.OpenRepository(ctx, repo)
		require.NoError(t, err)
		commit, err := gitRepo.GetBranchCommit(ctx, repo.DefaultBranch)
		require.NoError(t, err)
		readme, err := commit.GetFileContent(ctx, gitRepo, "README.md", 1024)
		gitRepo.Close()
		require.NoError(t, err)
		assert.True(t, strings.HasPrefix(readme, "# General questions\n\nA project is"), readme)
		assert.Contains(t, readme, "(https://docs.anorak.sh/ai-workspace/projects/)")
		assert.Equal(t, strconv.FormatInt(repo.ID, 10), doc.Find(".agents-home-compose[data-project]").AttrOr("data-repo-id", ""), "picked: there's nothing else")
		assert.Equal(t, "General questions", strings.TrimSpace(doc.Find(".agent-sidebar-projects .agent-sidebar-repo-name").Text()))
		assert.Equal(t, 4, doc.Find(".agent-sidebar-projects .agent-sidebar-links a").Length(), "opened, as mockup scene 1 draws it")

		home(session)
		assert.Equal(t, 1, starters(8), "once")
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8})
		doerPerm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
		require.NoError(t, err)
		require.NoError(t, anorak_service.RenameProject(ctx, doerPerm, repo, "Questions"))
		home(session)
		assert.Equal(t, 1, starters(8), "renamed, it isn't made again")
		require.NoError(t, repo_service.DeleteRepositoryDirectly(ctx, repo.ID))
		home(session)
		assert.Zero(t, starters(8), "deleted, it doesn't come back")
	})

	t.Run("AtOnce", func(t *testing.T) { // two tabs
		session := loginUser(t, "user28")
		picked := make([]string, 2)
		var wg sync.WaitGroup
		for i := range picked {
			wg.Go(func() {
				resp := session.MakeRequest(t, NewRequest(t, "GET", "/"), http.StatusOK)
				picked[i] = NewHTMLParser(t, resp.Body).Find(".agents-home-compose[data-project]").AttrOr("data-repo-id", "")
			})
		}
		wg.Wait()
		assert.Equal(t, 1, starters(28))
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 28, LowerName: "general-questions"})
		assert.Equal(t, []string{strconv.FormatInt(repo.ID, 10), strconv.FormatInt(repo.ID, 10)}, picked, "both pages have it")
	})

	t.Run("HasRepos", func(t *testing.T) {
		session := loginUser(t, "user2")
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		_, err := repo_service.CreateRepositoryDirectly(ctx, user, user, repo_service.CreateRepoOptions{Name: "general-questions"}, true)
		require.NoError(t, err)
		restore := test.MockVariableValue(&setting.AnorakAgents.StarterProject, false)
		before := home(session).Find(".agents-home-compose").AttrOr("data-repo-id", "")
		restore()
		require.NotEmpty(t, before)

		doc := home(session)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 2, LowerName: "general-questions-2"})
		unittest.AssertExistsAndLoadBean(t, &anorak_model.Project{RepoID: repo.ID})
		assert.Equal(t, before, doc.Find(".agents-home-compose").AttrOr("data-repo-id", ""), "the box starts where it did")
		assert.Equal(t, "General questions", strings.TrimSpace(doc.Find(".agent-sidebar-projects .agent-sidebar-repo-name").Text()))
	})

	t.Run("HadOne", func(t *testing.T) {
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		_, err := anorak_service.MakeProject(ctx, user, anorak_service.NewProject{Name: "general QUESTIONS"})
		require.NoError(t, err)
		home(loginUser(t, "user4"))
		assert.Equal(t, 1, starters(4), "theirs counts")
		assert.Zero(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.StarterProject{UserID: 4}).RepoID)
	})

	t.Run("Off", func(t *testing.T) {
		defer test.MockVariableValue(&setting.AnorakAgents.StarterProject, false)()
		home(loginUser(t, "user18"))
		assert.Zero(t, starters(18))
		unittest.AssertNotExistsBean(t, &anorak_model.StarterProject{UserID: 18})
	})

	t.Run("AgentsOff", func(t *testing.T) {
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		require.NoError(t, ensure(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 32})))
		unittest.AssertNotExistsBean(t, &anorak_model.StarterProject{UserID: 32})
	})

	t.Run("CutShort", func(t *testing.T) { // a crash after its transaction: the repository never became ready
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 31})
		stuck, err := anorak_service.MakeProject(ctx, user, anorak_service.NewProject{Name: "Stuck"})
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).ID(stuck.ID).Cols("status", "created_unix").NoAutoTime().
			Update(&repo_model.Repository{Status: repo_model.RepositoryBeingMigrated, CreatedUnix: timeutil.TimeStampNow() - 2*60*60})
		require.NoError(t, err)
		require.NoError(t, anorak_model.InsertStarterProject(ctx, 31, stuck.ID))
		require.NoError(t, ensure(user))
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerID: 31, LowerName: "general-questions"})
		assert.Equal(t, repo.ID, unittest.AssertExistsAndLoadBean(t, &anorak_model.StarterProject{UserID: 31}).RepoID)
	})

	t.Run("Failed", func(t *testing.T) {
		user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 24})
		restore := test.MockVariableValue(&setting.Repository.DefaultBranch, "no..branch")
		require.Error(t, ensure(user))
		restore()
		assert.Zero(t, starters(24))
		unittest.AssertNotExistsBean(t, &anorak_model.StarterProject{UserID: 24})
		require.NoError(t, ensure(user), "the next visit tries again")
		assert.Equal(t, 1, starters(24))
	})
}
