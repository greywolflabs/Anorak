// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"

	"github.com/PuerkitoBio/goquery"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakProjectPage reads a project's states, files and History as the project's page and REST do.
func TestAnorakProjectPage(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		session := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
		call := func(token, method, path string, body any, status int) *httptest.ResponseRecorder {
			t.Helper()
			req := NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token)
			if method == "POST" && strings.HasSuffix(path, "/add") {
				req.SetHeader("Idempotency-Key", uuid.NewString())
			}
			return MakeRequest(t, req, status)
		}
		const repoPath = "/repos/user2/home-lab-plans"
		project := DecodeJSON(t, call(token, "POST", "/user/agents/projects", api.CreateAgentProjectOption{Name: "Home lab plans"}, http.StatusCreated), &api.Repository{})
		main := project.DefaultBranch
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: project.ID})
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
		require.NoError(t, err)
		write := func(branch, file, message string) string {
			t.Helper()
			resp := call(token, "POST", repoPath+"/contents/"+file, api.CreateFileOptions{
				FileOptions: api.FileOptions{BranchName: branch, Message: message}, ContentBase64: base64.StdEncoding.EncodeToString([]byte("# " + file + "\n")),
			}, http.StatusCreated)
			return DecodeJSON(t, resp, &api.FileResponse{}).Commit.SHA
		}
		first := DecodeJSON(t, call(token, "GET", repoPath+"/git/commits/"+main, nil, http.StatusOK), &api.Commit{}).SHA
		write(main, "notes.md", "write notes\n\nAnorak-Task: 1") // a trailer names chat 1, which didn't make it

		conn := connectAnorakEngine(t, repo.ID, driver.ID)
		chat := func(title string) *anorak_model.AgentTask {
			t.Helper()
			created, err := anorak_service.RunAgentCommand(ctx, driver, perm, repo, 0, anorak_service.AgentCommand{
				Op: anorak_service.OpCreate, IdempotencyKey: uuid.NewString(), Title: title, BaseBranch: main, Engine: "claude", Text: "write it", Mode: agent.PhaseBuild,
			})
			require.NoError(t, err)
			task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, created.Index)
			require.NoError(t, err)
			return task
		}
		plan := chat("Write the plan")
		attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, plan.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		planHead := write(plan.Branch, "plan.md", "write plan.md")
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, plan.Index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
			{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: plan.TurnID, Data: []byte(`{}`)},
		})
		require.NoError(t, err)

		// a node chat, which a project hides from everyone as its Actions part is off, and a commit only a deleted ref holds
		hidden := chat("A pipeline's chat")
		hiddenHead := write(hidden.Branch, "secret.md", "write secret.md")
		_, err = db.GetEngine(ctx).ID(hidden.ID).Cols("node_run_id").Update(&anorak_model.AgentTask{NodeRunID: 1})
		require.NoError(t, err)
		call(token, "POST", repoPath+"/branches", api.CreateBranchRepoOption{BranchName: "gone", OldRefName: main}, http.StatusCreated)
		gone := write("gone", "gone.md", "write gone.md")
		call(token, "DELETE", repoPath+"/branches/gone", nil, http.StatusNoContent)

		read := func(page, query string, status int) *httptest.ResponseRecorder {
			t.Helper()
			return session.MakeRequest(t, NewRequest(t, "GET", "/user2/home-lab-plans/files/-/"+page+"?"+query), status)
		}
		head := func(query string) *anorak_service.ProjectHead {
			t.Helper()
			return DecodeJSON(t, read("head", query, http.StatusOK), &anorak_service.ProjectHead{})
		}
		now := head("")
		assert.True(t, now.Live)
		assert.Equal(t, []any{"write notes", "user2", (*api.ProjectChangeChat)(nil)}, []any{now.Last.Message, now.Last.Author.Login, now.Last.Chat}, "a trailer names no chat")
		ofChat := head(fmt.Sprintf("chat=%d", plan.Index))
		assert.Equal(t, []any{planHead, "not_added", "/user2/home-lab-plans/agents/1/compare"}, []any{ofChat.SHA, ofChat.Chat.Work, ofChat.Chat.CompareURL})
		then := head("at=" + first[:7])
		assert.Equal(t, []any{first, first, false}, []any{then.SHA, then.At, then.Live})
		onlyChat := head("at=" + planHead)
		assert.Equal(t, plan.Index, onlyChat.Chat.Index, "a commit only a chat's branch holds is that chat's state")

		missing := read("head", "at="+strings.Repeat("d", 40), http.StatusNotFound).Body.String()
		for _, refused := range []string{"at=" + gone, "at=" + hiddenHead, fmt.Sprintf("chat=%d", hidden.Index), fmt.Sprintf("chat=%d&at=%s", plan.Index, hiddenHead), "chat=99", "chat=x", "at=HEAD"} {
			assert.Equal(t, missing, read("head", refused, http.StatusNotFound).Body.String(), refused)
		}
		call(token, "GET", repoPath+"/agents/project/history?at="+gone, nil, http.StatusNotFound)

		// the project's own page: its heading and four tabs, and a code address lands on the same file and state on Files
		page := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user2/home-lab-plans"), http.StatusOK).Body)
		assert.Equal(t, []any{"Home lab plans", "Project · private", 1, 1}, []any{
			strings.TrimSpace(page.Find(".project-header > a").Text()),
			strings.TrimSpace(page.Find(".project-header .label").Text()), page.Find("#project-files").Length(), page.Find(`.repo-header a[href^="/?repo=user2"]`).Length(),
		})
		assert.Equal(t, []string{"Files", "Drive", "Memory", "Settings"}, menuItems(page))
		pages := "/user2/home-lab-plans"
		for from, to := range map[string]string{
			"/src/branch/" + main + "/notes.md":                   "/files/notes.md",
			"/src/branch/" + util.PathEscapeSegments(plan.Branch): fmt.Sprintf("/files?chat=%d", plan.Index),
			"/src/commit/" + first:                                "/files?at=" + first,
			"/blame/branch/" + main + "/notes.md":                 "/files/notes.md",
			"/issues":                                             "/files",
			"/branches":                                           "/files",
			"/compare":                                            "/files",
		} {
			assert.Equal(t, pages+to, test.RedirectURL(session.MakeRequest(t, NewRequest(t, "GET", pages+from), http.StatusSeeOther)), from)
		}
		for _, refused := range []string{"/src/commit/" + hiddenHead, "/src/branch/" + util.PathEscapeSegments(hidden.Branch), "/src/branch/" + main + "/none.md", "/files?at=" + gone, "/files/none.md"} {
			session.MakeRequest(t, NewRequest(t, "GET", pages+refused), http.StatusNotFound)
		}
		session.MakeRequest(t, NewRequest(t, "GET", pages+"/files/notes.md?at="+now.SHA), http.StatusOK)
		memory := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages+"/agents/memory"), http.StatusOK).Body)
		assert.Equal(t, "Memory", strings.TrimSpace(memory.Find(".overflow-menu-items a.active").Text()))
		assert.Zero(t, memory.Find(`nav[aria-label="AI"]`).Length(), "the project's tabs alone")
		pill := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/agents/%d", pages, plan.Index)), http.StatusOK).Body).Find(".agent-task-meta .agent-where")
		assert.Equal(t, []string{"Home lab plans", "user2/home-lab-plans"}, []string{strings.TrimSpace(pill.Text()), pill.AttrOr("data-tooltip-content", "")}, "a chat's heading names its project")
		assert.Equal(t, 1, pill.Find(".repo-tile > .octicon-comment").Length())
		settings := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages+"/settings"), http.StatusOK).Body)
		assert.Equal(t, "Home lab plans", settings.GetInputValueByName("project_name"))
		form := map[string]string{"action": "update", "repo_name": "repo1", "project_name": "Lab notes"}
		session.MakeRequest(t, NewRequestWithValues(t, "POST", pages+"/settings", form), http.StatusOK) // the address is taken: nothing is saved
		assert.Equal(t, "Home lab plans", unittest.AssertExistsAndLoadBean(t, &anorak_model.Project{RepoID: repo.ID}).Name)
		form["repo_name"] = "home-lab-plans"
		session.MakeRequest(t, NewRequestWithValues(t, "POST", pages+"/settings", form), http.StatusSeeOther)
		assert.Equal(t, "Lab notes", unittest.AssertExistsAndLoadBean(t, &anorak_model.Project{RepoID: repo.ID}).Name)
		session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/issues"), http.StatusOK) // a code repository keeps its pages

		folder := DecodeJSON(t, read("folder", "sha="+now.SHA, http.StatusOK), &anorak_service.AgentTaskFolder{})
		names := map[string]int64{}
		for _, n := range folder.Nodes {
			names[n.EntryName] = n.Changed
		}
		assert.Len(t, names, 2)
		assert.Positive(t, names["notes.md"])
		stale := DecodeJSON(t, read("folder", "sha="+first, http.StatusConflict), &api.AgentError{})
		assert.Equal(t, "stale", stale.Error)
		file := DecodeJSON(t, read("file", "path=notes.md&sha="+now.SHA, http.StatusOK), &anorak_service.ProjectFile{})
		assert.Contains(t, string(file.HTML), "<h1")
		assert.Equal(t, now.SHA, file.Last.Commit)
		list := DecodeJSON(t, read("names", fmt.Sprintf("chat=%d&sha=%s", plan.Index, planHead), http.StatusOK), &anorak_service.AgentTaskFileList{})
		assert.ElementsMatch(t, []string{"README.md", "notes.md", "plan.md"}, list.Files)

		// History: who made each change comes from Anorak's own record, and an Add counts what it brought to the main line
		later := write(main, "later.md", "write later.md")
		tasks := fmt.Sprintf("%s/agents/tasks/%d", repoPath, plan.Index)
		git := DecodeJSON(t, call(token, "GET", tasks+"/git", nil, http.StatusOK), &api.AgentTaskGit{})
		added := DecodeJSON(t, call(token, "POST", tasks+"/add", api.AgentAddToProjectOption{Head: git.Project.Head}, http.StatusOK), &api.AgentCommandResult{})
		history := DecodeJSON(t, call(token, "GET", repoPath+"/agents/project/history", nil, http.StatusOK), &api.ProjectHistory{})
		require.Len(t, history.Changes, 4)
		assert.False(t, history.More)
		assert.Equal(t, []any{added.Commit, later, "Write the plan", "added", api.AgentProjectFiles{Added: 1}, []string{"plan.md"}},
			[]any{history.Changes[0].Commit, history.Changes[0].Parent, history.Changes[0].Chat.Title, history.Changes[0].Chat.How, history.Changes[0].Files, history.Changes[0].Paths})
		assert.Equal(t, []any{(*api.ProjectChangeChat)(nil), "user2", "write later.md"}, []any{history.Changes[1].Chat, history.Changes[1].Author.Login, history.Changes[1].Message})
		assert.Equal(t, []any{first, ""}, []any{history.Changes[3].Commit, history.Changes[3].Parent})
		ofPlan := DecodeJSON(t, call(token, "GET", fmt.Sprintf("%s/agents/project/history?chat=%d", repoPath, plan.Index), nil, http.StatusOK), &api.ProjectHistory{})
		assert.Equal(t, []any{planHead, "write plan.md"}, []any{ofPlan.Changes[0].Commit, ofPlan.Changes[0].Message}, "a chat's own History")
		paged := DecodeJSON(t, call(token, "GET", repoPath+"/agents/project/history?path=README.md&limit=1", nil, http.StatusOK), &api.ProjectHistory{})
		assert.Equal(t, []any{1, first, false}, []any{len(paged.Changes), paged.Changes[0].Commit, paged.More})
		assert.Empty(t, DecodeJSON(t, call(token, "GET", repoPath+"/agents/project/history?path=*.md", nil, http.StatusOK), &api.ProjectHistory{}).Changes, "a path is a name, not a pattern")
		call(token, "GET", repoPath+"/agents/project/history?chat=x", nil, http.StatusNotFound)
		paged = DecodeJSON(t, call(token, "GET", repoPath+"/agents/project/history?limit=1&page=2", nil, http.StatusOK), &api.ProjectHistory{})
		assert.Equal(t, []any{1, history.Changes[1].Commit, true}, []any{len(paged.Changes), paged.Changes[0].Commit, paged.More})

		// History's page and Compare, and the code addresses that land on them
		compare := fmt.Sprintf("%s/agents/%d/compare", pages, plan.Index)
		assert.Equal(t, []string{compare, compare}, []string{git.Project.CompareURL, git.Branch.CompareURL})
		rows := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages+"/history"), http.StatusOK).Body).Find(".project-history-row")
		assert.Equal(t, 4, rows.Length())
		assert.Contains(t, rows.First().Text(), `"Write the plan"`)
		session.MakeRequest(t, NewRequest(t, "GET", compare), http.StatusOK)
		for from, to := range map[string]string{
			"/commits/branch/" + main + "/README.md":                  "/history?path=README.md",
			"/commits/branch/" + util.PathEscapeSegments(plan.Branch): fmt.Sprintf("/history?chat=%d", plan.Index),
			"/commit/" + later: "/history?at=" + later,
			"/compare/" + main + "..." + util.PathEscapeSegments(plan.Branch): fmt.Sprintf("/agents/%d/compare", plan.Index),
			"/compare/" + first + "..." + later:                               "/history?at=" + later,
			"/compare/" + first + "..." + main:                                "/history?at=" + added.Commit,
		} {
			assert.Equal(t, pages+to, test.RedirectURL(session.MakeRequest(t, NewRequest(t, "GET", pages+from), http.StatusSeeOther)), from)
		}
		for _, refused := range []string{"/history?at=" + gone, "/commit/" + hiddenHead, "/commits/branch/" + util.PathEscapeSegments(hidden.Branch), fmt.Sprintf("/agents/%d/compare", hidden.Index), "/compare/nothing..." + main, "/compare/" + hiddenHead + "..." + main} {
			session.MakeRequest(t, NewRequest(t, "GET", pages+refused), http.StatusNotFound)
		}
		session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/history"), http.StatusNotFound)

		// renaming: the name only, admins only, one name per owner
		renamed := DecodeJSON(t, call(token, "PATCH", repoPath+"/agents/project", api.RenameProjectOption{Name: "Lab plans"}, http.StatusOK), &api.Repository{})
		assert.Equal(t, []string{"Lab plans", "home-lab-plans"}, []string{renamed.ProjectName, renamed.Name})
		call(token, "POST", "/user/agents/projects", api.CreateAgentProjectOption{Name: "Garden"}, http.StatusCreated)
		taken := DecodeJSON(t, call(token, "PATCH", repoPath+"/agents/project", api.RenameProjectOption{Name: "garden"}, http.StatusConflict), &api.AgentError{})
		assert.Equal(t, "name_taken", taken.Error)
		call(token, "PUT", repoPath+"/collaborators/user4", api.AddCollaboratorOption{Permission: new(api.RepoWritePermissionRead)}, http.StatusNoContent)
		reader := getTokenForLoggedInUser(t, loginUser(t, "user4"), auth_model.AccessTokenScopeWriteRepository)
		call(reader, "PATCH", repoPath+"/agents/project", api.RenameProjectOption{Name: "Mine"}, http.StatusForbidden)
		call(reader, "GET", repoPath+"/agents/project/history", nil, http.StatusOK)
		readerPage := NewHTMLParser(t, loginUser(t, "user4").MakeRequest(t, NewRequest(t, "GET", "/user2/home-lab-plans"), http.StatusOK).Body)
		assert.Equal(t, []string{"Files", "Drive", "Memory"}, menuItems(readerPage))
		assert.Zero(t, readerPage.Find(`.repo-header a[href^="/?repo=user2"]`).Length(), "a reader can't start a task")

		// Add code: the card is its admin's, and afterwards the page is a repository's, with the same files and chats
		card := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages+"/settings"), http.StatusOK).Body).Find(".project-add-code")
		assert.Contains(t, card.Text(), "This project has no code pages.")
		assert.Equal(t, pages+"/settings/add-code", card.Find(".link-action").AttrOr("data-url", ""))
		loginUser(t, "user4").MakeRequest(t, NewRequest(t, "POST", pages+"/settings/add-code"), http.StatusNotFound)
		resp := session.MakeRequest(t, NewRequest(t, "POST", pages+"/settings/add-code"), http.StatusOK)
		assert.Equal(t, pages, test.RedirectURL(resp))
		code := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages), http.StatusOK).Body)
		assert.Subset(t, menuItems(code), []string{"Code", "Issues", "Pull Requests"})
		assert.Contains(t, code.Find("#repo-files-table").Text(), "notes.md")
		assert.Zero(t, NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", pages+"/settings"), http.StatusOK).Body).Find(".project-add-code").Length())
		refused := DecodeJSON(t, session.MakeRequest(t, NewRequest(t, "POST", pages+"/settings/add-code"), http.StatusBadRequest), map[string]string{})
		assert.Equal(t, "the repository is not a project", refused["errorMessage"], "a page left open says why")
		git = DecodeJSON(t, call(token, "GET", fmt.Sprintf("%s/agents/tasks/%d/git", repoPath, plan.Index), nil, http.StatusOK), &api.AgentTaskGit{})
		assert.Nil(t, git.Project, "an own-branch chat is an ordinary task")
		assert.NotNil(t, git.Branch)

		// a code repository has neither
		assert.Equal(t, "not_a_project", DecodeJSON(t, call(token, "GET", "/repos/user2/repo1/agents/project/history", nil, http.StatusNotFound), &api.AgentError{}).Error)
		call(token, "PATCH", "/repos/user2/repo1/agents/project", api.RenameProjectOption{Name: "Repo"}, http.StatusNotFound)
		session.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/files/-/head"), http.StatusNotFound)
	})
}

func menuItems(page *HTMLDoc) (items []string) {
	page.Find(".overflow-menu-items a.item").Each(func(_ int, s *goquery.Selection) { items = append(items, strings.TrimSpace(s.Text())) })
	return items
}
