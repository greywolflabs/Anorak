// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentReadToken fetches the instance's other repositories with an attempt's read token, those its turn's
// account can read, and does nothing else: no push, no wiki or agents store, no API, and only while the attempt holds
// its lease.
func TestAnorakAgentReadToken(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		enableAnorakAgents(t, 1)
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1
		driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo, driver, perm_model.AccessModeWrite))
		conn := connectAnorakEngine(t, 1, driver.ID)
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
		require.NoError(t, err)
		run := func(index int64, cmd anorak_service.AgentCommand) *anorak_service.AgentCommandResult {
			cmd.IdempotencyKey = uuid.NewString()
			r, err := anorak_service.RunAgentCommand(ctx, driver, perm, repo, index, cmd)
			require.NoError(t, err)
			return r
		}
		index := run(0, anorak_service.AgentCommand{Op: anorak_service.OpCreate, Title: "Use the library", BaseBranch: "master", Engine: "claude", Text: "plan it"}).Index
		attempt, _, _, err := anorak_service.GrantLease(ctx, repo, index, conn.RunnerID, conn.ID)
		require.NoError(t, err)
		token := anorak_model.AgentReadToken(attempt)
		assert.NotEqual(t, anorak_model.AgentPushToken(attempt), token)
		remote := func(path string) *url.URL {
			r := *u
			r.Path, r.User = path, url.UserPassword("agent", token)
			return &r
		}

		doGitCloneFail(remote("/user2/repo2.git"))(t) // private, and the driver can't read it yet
		repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, repo2, driver, perm_model.AccessModeWrite)) // the driver can, the token only reads
		clone := t.TempDir()
		require.NoError(t, git.Clone(ctx, remote("/user2/repo2.git").String(), clone, git.CloneRepoOptions{}))
		doGitPushTestRepositoryFail(clone, "origin", "HEAD:refs/heads/from-agent")(t)
		doGitCloneFail(remote("/user2/repo2.wiki.git"))(t)
		storeReq := NewRequest(t, "GET", "/user2/repo1.agents.git/info/refs?service=git-upload-pack").AddBasicAuth("agent", token)
		assert.Equal(t, http.StatusForbidden, MakeRequest(t, storeReq, NoExpectedStatus).Code, "nor the agents store")
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/user").AddBasicAuth("agent", token), http.StatusUnauthorized)

		run(index, anorak_service.AgentCommand{Op: anorak_service.OpStop})
		doGitCloneFail(remote("/user2/repo2.git"))(t) // its attempt no longer holds the lease
		require.False(t, repo.IsPrivate)
		publicReq := NewRequest(t, "GET", "/user2/repo1.git/info/refs?service=git-upload-pack").AddBasicAuth("agent", token)
		assert.Equal(t, http.StatusForbidden, MakeRequest(t, publicReq, NoExpectedStatus).Code, "nor a public one, sent with it")
	})
}
