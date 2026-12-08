// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakAgentsStoreHTTP fetches a repo's agents store over smart HTTP: its code readers do, also anonymously on a
// public repo, and nothing else is served.
func TestAnorakAgentsStoreHTTP(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
		public := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})  // user2/repo1
		private := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2
		var conversation string
		for _, repo := range []*repo_model.Repository{public, private} {
			require.NoError(t, journal.CreateStore(ctx, repo, repo.AgentsStorageRepo(), repo.ID, repo.ObjectFormatName))
			var err error
			conversation, err = journal.Append(ctx, repo.AgentsStorageRepo(), git.Sha1ObjectFormat, "", []agent.Envelope{{
				V: 1, ID: "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8b", Task: 1, Seq: 1, Time: time.Now(), Kind: agent.KindComment,
				Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
			}}, journal.Meta{Index: 1, Phase: agent.PhasePlan, Status: agent.StatusQueued}, &git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: time.Now()})
			require.NoError(t, err)
		}
		session := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteRepository)
		status := func(method, path, token string) int {
			req := NewRequestWithBody(t, method, path, strings.NewReader(""))
			if token != "" {
				req.AddBasicAuth("user2", token)
			}
			return MakeRequest(t, req, NoExpectedStatus).Code
		}
		fetchRefs := func(store string) string { return "/user2/" + store + ".agents.git/info/refs?service=git-upload-pack" }

		// a fetch of the private store with a token, through git
		remote := *u
		remote.Path, remote.User = "/user2/repo2.agents.git", url.UserPassword("user2", token)
		local := gitrepo.RepositoryUnmanaged(t.TempDir())
		require.NoError(t, git.InitRepository(ctx, local, "sha1"))
		_, _, fetchErr := gitcmd.NewCommand("fetch", "--quiet").AddDynamicArguments(remote.String(), "refs/anorak/tasks/*:refs/anorak/tasks/*").WithRepo(local).RunStdString(ctx)
		require.NoError(t, fetchErr)
		head, err := journal.Head(ctx, local, 1)
		require.NoError(t, err)
		assert.Equal(t, conversation, head)

		resp := MakeRequest(t, NewRequest(t, "GET", fetchRefs("repo1")), http.StatusOK)
		assert.Contains(t, resp.Body.String(), "refs/anorak/tasks/1", "anonymous visitors read a public repo's")
		assert.Equal(t, http.StatusUnauthorized, status("GET", fetchRefs("repo2"), ""))
		userToken := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeReadUser)
		assert.Equal(t, http.StatusForbidden, status("GET", fetchRefs("repo1"), userToken), "a token's scope counts on a public repo too")
		stranger := getTokenForLoggedInUser(t, loginUser(t, "user4"), auth_model.AccessTokenScopeReadRepository)
		assert.Equal(t, http.StatusNotFound, MakeRequest(t, NewRequest(t, "GET", fetchRefs("repo2")).AddBasicAuth("user4", stranger), NoExpectedStatus).Code)

		for _, path := range []string{"/user2/repo2.agents.git/info/refs?service=git-receive-pack", "/user2/repo2.agents.git/info/refs", "/user2/repo2.agents.git/HEAD"} {
			assert.Equal(t, http.StatusForbidden, status("GET", path, token), path)
		}
		assert.Equal(t, http.StatusForbidden, status("POST", "/user2/repo2.agents.git/git-upload-archive", token))
		assert.Equal(t, http.StatusForbidden, status("POST", "/user2/repo2.agents.git/git-receive-pack", token))

		// a store that isn't the repo's own is never served, and none is made
		require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(public.AgentsStorageRepo())))
		assert.Equal(t, http.StatusNotFound, status("GET", fetchRefs("repo1"), ""))
		assert.NoDirExists(t, gitrepo.RepoLocalPath(public.AgentsStorageRepo()))
		strangerCode := gitrepo.RepositoryUnmanaged(t.TempDir())
		require.NoError(t, git.InitRepository(ctx, strangerCode, "sha1"))
		require.NoError(t, journal.CreateStore(ctx, gitrepo.RepositoryManaged("stranger", gitrepo.RepoLocalPath(strangerCode)), public.AgentsStorageRepo(), 999, "sha1"))
		assert.Equal(t, http.StatusNotFound, status("GET", fetchRefs("repo1"), ""))

		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
		assert.Equal(t, http.StatusNotFound, status("GET", fetchRefs("repo2"), token), "nothing while agents are off")
		assert.Equal(t, http.StatusNotFound, status("GET", fetchRefs("repo2"), ""), "also to visitors who aren't signed in")
		_, err = db.GetEngine(ctx).ID(private.ID).Cols("is_archived").Update(&repo_model.Repository{IsArchived: true})
		require.NoError(t, err)
		assert.Equal(t, http.StatusNotFound, status("POST", "/user2/repo2.agents.git/git-receive-pack", token), "and before an archived repo's refusal")

		// a repo named so before *.agents was reserved keeps its URL
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		legacy, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "legacy"}, true)
		require.NoError(t, err)
		_, err = db.GetEngine(ctx).ID(legacy.ID).Cols("name", "lower_name").Update(&repo_model.Repository{Name: "legacy.agents", LowerName: "legacy.agents"})
		require.NoError(t, err)
		require.NoError(t, os.Rename(gitrepo.RepoLocalPath(gitrepo.CodeRepoByName("user2", "legacy")), gitrepo.RepoLocalPath(gitrepo.CodeRepoByName("user2", "legacy.agents"))))
		assert.Equal(t, http.StatusOK, status("GET", "/user2/legacy.agents.git/info/refs?service=git-receive-pack", token))
	})
}
