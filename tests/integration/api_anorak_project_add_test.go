// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	activities_model "gitea.dev/models/activities"
	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakProjectAdd adds a chat's branch to its project over REST, through git's real push and hooks.
func TestAPIAnorakProjectAdd(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		token := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteUser, auth_model.AccessTokenScopeWriteRepository)
		call := func(token, method, path string, body any, status int, key ...string) *httptest.ResponseRecorder {
			t.Helper()
			req := NewRequestWithJSON(t, method, "/api/v1"+path, body).AddTokenAuth(token)
			for _, k := range key {
				req.SetHeader("Idempotency-Key", k)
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
		conn := connectAnorakEngine(t, repo.ID, driver.ID)
		created, err := anorak_service.RunAgentCommand(ctx, driver, perm, repo, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, IdempotencyKey: uuid.NewString(), Title: "Write the plan", BaseBranch: main, Engine: "claude", Text: "write it", Mode: agent.PhaseBuild,
		})
		require.NoError(t, err)
		index := created.Index
		attempt, gen, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		task, _, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
		require.NoError(t, err)
		write := func(branch, file, content string) {
			t.Helper()
			call(token, "POST", repoPath+"/contents/"+file, api.CreateFileOptions{
				FileOptions: api.FileOptions{BranchName: branch, Message: "write " + file}, ContentBase64: base64.StdEncoding.EncodeToString([]byte(content)),
			}, http.StatusCreated)
		}
		write(task.Branch, "plan.md", "a plan\n")

		tasks := fmt.Sprintf("%s/agents/tasks/%d", repoPath, index)
		card := func() *api.AgentGitProject {
			t.Helper()
			return DecodeJSON(t, call(token, "GET", tasks+"/git", nil, http.StatusOK), &api.AgentTaskGit{}).Project
		}
		refused := func(token string, body api.AgentAddToProjectOption, status int, code string) *api.AgentError {
			t.Helper()
			e := DecodeJSON(t, call(token, "POST", tasks+"/add", body, status, uuid.NewString()), &api.AgentError{})
			assert.Equal(t, code, e.Error)
			return e
		}
		now := card()
		assert.Equal(t, []any{"not_added", 1, "turn_running"}, []any{now.State, now.Files, now.Blocker})
		add := api.AgentAddToProjectOption{Head: now.Head}
		refused(token, add, http.StatusConflict, "turn_running")
		resp := call(anorak_model.AgentPushToken(attempt), "POST", tasks+"/add", add, http.StatusForbidden, uuid.NewString())
		assert.Contains(t, resp.Body.String(), "only reads agents", "only a person adds")
		_, err = anorak_service.IngestRunnerBatch(ctx, repo, index, conn.RunnerID, attempt, gen, []anorak_service.RunnerEvent{
			{ID: uuid.Must(uuid.NewV7()).String(), Kind: agent.KindTurnCompleted, Turn: task.TurnID, Data: []byte(`{}`)},
		})
		require.NoError(t, err)
		call(token, "POST", tasks+"/add", add, http.StatusUnprocessableEntity)

		// a protected main branch refuses it, in its own words
		call(token, "POST", repoPath+"/branch_protections", api.CreateBranchProtectionOption{RuleName: main}, http.StatusCreated)
		assert.Contains(t, refused(token, add, http.StatusForbidden, "protected").Message, "protected branch "+main)
		call(token, "DELETE", repoPath+"/branch_protections/"+main, nil, http.StatusNoContent)
		assert.Equal(t, "not_added", card().State)

		// the main branch moves under it once the fence is passed: git refuses the ref update, and the Add lands on top
		call(token, "POST", repoPath+"/branches", api.CreateBranchRepoOption{BranchName: "elsewhere", OldRefName: main}, http.StatusCreated)
		write("elsewhere", "theirs.md", "theirs\n")
		hook := filepath.Join(gitrepo.RepoLocalPath(repo), "hooks", "pre-receive.d", "zz-test")
		moved := filepath.Join(t.TempDir(), "moved")
		require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\n[ -e "+moved+" ] && exit 0\ntouch "+moved+"\nunset GIT_QUARANTINE_PATH\nexec git update-ref refs/heads/"+main+" refs/heads/elsewhere\n"), 0o755)) //nolint:gosec // git runs the hook
		defer os.Remove(hook)
		key := uuid.NewString()
		got := DecodeJSON(t, call(token, "POST", tasks+"/add", add, http.StatusOK, key), &api.AgentCommandResult{})
		assert.FileExists(t, moved)
		assert.Equal(t, &api.AgentProjectFiles{Added: 1}, got.Files)
		again := DecodeJSON(t, call(token, "POST", tasks+"/add", add, http.StatusOK, key), &api.AgentCommandResult{})
		assert.Equal(t, []any{true, got.Commit}, []any{again.Replayed, again.Commit})
		for _, file := range []string{"plan.md", "theirs.md"} {
			call(token, "GET", repoPath+"/contents/"+file+"?ref="+main, nil, http.StatusOK)
		}
		commit := DecodeJSON(t, call(token, "GET", repoPath+"/git/commits/"+main, nil, http.StatusOK), &api.Commit{})
		assert.Equal(t, got.Commit, commit.SHA)
		assert.Equal(t, []any{"user2", "Add \"Write the plan\"\n\nAnorak-Task: 1\n", 2}, []any{commit.Author.UserName, commit.RepoCommit.Message, len(commit.Parents)})
		now = card()
		assert.Equal(t, []any{"added", got.Commit, got.Commit}, []any{now.State, now.Added.Commit, now.Base})
		assert.Equal(t, anorak_model.ProjectOpDone, unittest.AssertExistsAndLoadBean(t, &anorak_model.ProjectOp{RepoID: repo.ID, Commit: got.Commit}).State)
		assert.Eventually(t, func() bool { // as any push of theirs
			return unittest.GetCount(t, &activities_model.Action{UserID: 2, ActUserID: 2, RepoID: repo.ID, OpType: activities_model.ActionCommitRepo, RefName: git.BranchPrefix + main}) > 0
		}, 5*time.Second, 50*time.Millisecond)
		refused(token, add, http.StatusConflict, "nothing_to_add")
		web := NewRequestWithJSON(t, "POST", fmt.Sprintf("/user2/home-lab-plans/agents/%d/add", index), add).SetHeader("Idempotency-Key", uuid.NewString())
		assert.Equal(t, "nothing_to_add", DecodeJSON(t, loginUser(t, "user2").MakeRequest(t, web, http.StatusConflict), &api.AgentError{}).Error, "the page's button, by the same rules")

		// every list knows the chat for a project's, whose Complete and Delete say when its work isn't in yet
		chat := fmt.Sprintf(`[data-project="/user2/home-lab-plans/agents/%d"]`, index)
		for page, rows := range map[string][]string{"/user2/home-lab-plans/agents/all": {".agent-sidebar-task", ".item-title a", ".agent-task-complete", ".agent-task-delete"}} {
			doc := NewHTMLParser(t, loginUser(t, "user2").MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body)
			for _, row := range rows {
				assert.NotZero(t, doc.Find(row+chat).Length(), "%s on %s", row, page)
			}
			assert.NotZero(t, doc.Find("[data-project-not-in][data-project-unknown][data-project-delete-body][data-project-complete-body]").Length(), page)
		}

		// a hook of the instance's own that refuses after the fence leaves nothing behind either
		write(task.Branch, "more.md", "more\n")
		require.NoError(t, os.WriteFile(hook, []byte("#!/bin/sh\necho no pushes on Fridays >&2\nexit 1\n"), 0o755)) //nolint:gosec // git runs the hook
		assert.Equal(t, "no pushes on Fridays", refused(token, api.AgentAddToProjectOption{Head: card().Head}, http.StatusForbidden, "protected").Message)
		require.NoError(t, os.Remove(hook))

		// a code repository's task has no such thing
		connectAnorakEngine(t, 1, driver.ID)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		perm, err = access_model.GetDoerRepoPermission(ctx, code, driver)
		require.NoError(t, err)
		created, err = anorak_service.RunAgentCommand(ctx, driver, perm, code, 0, anorak_service.AgentCommand{
			Op: anorak_service.OpCreate, IdempotencyKey: uuid.NewString(), Title: "Code", BaseBranch: "master", Engine: "claude", Text: "x",
		})
		require.NoError(t, err)
		tasks = fmt.Sprintf("/repos/user2/repo1/agents/tasks/%d", created.Index)
		refused(token, add, http.StatusConflict, "not_a_project")
		assert.NotContains(t, call(token, "GET", tasks+"/git", nil, http.StatusOK).Body.String(), `"project"`)
	})
}
