// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentAddedRepos: a task made with an added repo gets its branch there, made through the hooks as the
// driver; a lease goes only to a host that works in added repos; and the push token updates that branch only while
// every rule of adding the repo still holds, each checked again on the next push.
func TestAnorakAgentAddedRepos(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		_, err := db.GetEngine(ctx).ID(1).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		home := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}) // a collaborator, so access can be taken away
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, home, driver, perm_model.AccessModeWrite))
		billing, err := repo_service.CreateRepository(ctx, owner, owner, repo_service.CreateRepoOptions{Name: "billing", AutoInit: true, Readme: "Default", IsPrivate: true}) // with hooks, which fixtures lack
		require.NoError(t, err)
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: billing.ID, Type: unit_model.TypeAgents}))
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, billing, driver, perm_model.AccessModeWrite))
		conn := connectAnorakEngine(t, home.ID, driver.ID)
		apiToken := getUserToken(t, driver.Name, auth_model.AccessTokenScopeWriteRepository)
		create := &api.CreateAgentTaskOption{Title: "Add refunds", BaseBranch: "master", Engine: "claude", Text: "build it", Mode: "build", Repos: []api.AgentTaskRepoOption{{Repo: "user2/billing"}}}

		off := test.MockVariableValue(&setting.AnorakAgents.AddedRepos, false)
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", create).
			AddTokenAuth(apiToken).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusUnprocessableEntity)
		assert.Contains(t, resp.Body.String(), "switched off", "a server with it switched off")
		off()

		result := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/repos/user2/repo1/agents/tasks", create).
			AddTokenAuth(apiToken).SetHeader("Idempotency-Key", uuid.NewString()), http.StatusCreated), &api.AgentCommandResult{})
		task, _, err := anorak_model.GetAgentTask(ctx, home.ID, result.Index)
		require.NoError(t, err)
		row, has, err := anorak_model.GetAgentTaskRepo(ctx, task.ID, billing.ID)
		require.NoError(t, err)
		require.True(t, has)
		require.Equal(t, anorak_model.TaskRepoReady, row.State)
		branch := fmt.Sprintf("repo1/task/%d-add-refunds", result.Index)
		assert.Equal(t, branch, row.Branch)
		record, err := git_model.GetBranchExisting(ctx, billing.ID, branch)
		require.NoError(t, err)
		assert.Equal(t, driver.ID, record.PusherID, "made through the hooks as the driver")

		session := loginUser(t, driver.Name)
		picker := func(s *TestSession, query string, status int) *api.AgentRepoPicker {
			t.Helper()
			resp := s.MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("/user/agents/repo-picker?home=%d&%s", home.ID, query)), status)
			if status != http.StatusOK {
				return nil
			}
			return DecodeJSON(t, resp, &api.AgentRepoPicker{})
		}
		pick := picker(session, "q=billing", http.StatusOK)
		require.Len(t, pick.Found, 1, "a create may add billing")
		assert.Equal(t, "user2/billing", pick.Found[0].FullName)
		assert.Empty(t, pick.Found[0].WhyNot)
		assert.True(t, pick.Found[0].MorePrivate, "some who read repo1 can't read billing")
		pick = picker(session, fmt.Sprintf("task=%d&pick=%d:", result.Index, billing.ID), http.StatusOK)
		require.Len(t, pick.Picked, 1)
		assert.Equal(t, "in_task", pick.Picked[0].WhyNot)
		picker(loginUser(t, owner.Name), fmt.Sprintf("task=%d", result.Index), http.StatusNotFound) // only the driver adds mid-task
		picker(loginUser(t, "user5"), "q=billing", http.StatusNotFound)                             // reads no code of home

		_, _, _, err = anorak_service.GrantLease(ctx, home, result.Index, conn.RunnerID, conn.ID)
		require.Error(t, err, "no host works in added repos yet")
		runner, _, err := db.GetByID[anorak_model.AgentRunner](ctx, conn.RunnerID)
		require.NoError(t, err)
		runner.Capabilities.Extensions = append(runner.Capabilities.Extensions, agent.ExtensionAddedRepos)
		_, err = db.GetEngine(ctx).ID(runner.ID).Cols("capabilities").Update(runner)
		require.NoError(t, err)
		attempt, _, _, err := anorak_service.GrantLease(ctx, home, result.Index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		token := anorak_model.AgentPushToken(attempt)

		remote := *u
		remote.Path, remote.User = "/user2/billing.git", url.UserPassword("agent", token)
		clone := t.TempDir()
		doGitClone(clone, &remote)(t)
		gitRepo, err := git.OpenRepository(ctx, billing)
		require.NoError(t, err)
		defer gitRepo.Close()
		head := func() string {
			id, err := gitRepo.GetBranchCommitID(ctx, branch)
			require.NoError(t, err)
			return id
		}
		n := 0
		pushes := func(ok bool, why string) {
			t.Helper()
			n++
			doGitCheckoutWriteFileCommit(localGitAddCommitOptions{LocalRepoPath: clone, CheckoutBranch: branch, TreeFilePath: "refunds.txt", TreeFileContent: strconv.Itoa(n)})(t)
			before := head()
			if ok {
				doGitPushTestRepository(clone, "origin", branch)(t)
				assert.NotEqual(t, before, head(), why)
				return
			}
			doGitPushTestRepositoryFail(clone, "origin", branch)(t)
			assert.Equal(t, before, head(), why)
		}
		pushes(true, "the task's branch in its added repo")
		doGitPushTestRepositoryFail(clone, "origin", "HEAD:refs/heads/agent-new")(t)
		doGitPushTestRepositoryFail(clone, "origin", "--force", "HEAD:refs/heads/main")(t)

		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, billing, driver, perm_model.AccessModeRead))
		pushes(false, "Code write taken away")
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, billing, driver, perm_model.AccessModeWrite))
		pushes(true, "given back")

		_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", billing.ID, unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
		pushes(false, "Agents off in billing")
		require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: billing.ID, Type: unit_model.TypeAgents}))

		_, err = db.GetEngine(ctx).ID(home.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: false})
		require.NoError(t, err)
		pushes(false, "home made public, and billing is private")
		_, err = db.GetEngine(ctx).ID(home.ID).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
		require.NoError(t, err)
		pushes(true, "private again")

		req := NewRequest(t, "DELETE", fmt.Sprintf("/api/v1/repos/user2/repo1/agents/tasks/%d/repos/user2/billing", result.Index)).
			AddTokenAuth(apiToken).SetHeader("Idempotency-Key", uuid.NewString())
		MakeRequest(t, req, http.StatusOK)
		pushes(false, "billing removed from the task")
	})
}
