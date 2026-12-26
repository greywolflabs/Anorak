// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/optional"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakHiddenJournals fetches acme/app, which holds a pipeline node's task and a pull request's, over HTTP from the
// code repo and the agents store and over SSH: user4 reads its code only and sees neither journal, by ref or by commit
// ID; user5 also reads its Actions and sees the node's. The same goes for reads by ID on the web and the API.
func TestAnorakHiddenJournals(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
		ownerToken := getTokenForLoggedInUser(t, loginUser(t, "user2"), auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository)
		call := func(method, path string, body any, status int) *httptest.ResponseRecorder {
			req := NewRequest(t, method, path)
			if body != nil {
				req = NewRequestWithJSON(t, method, path, body)
			}
			return MakeRequest(t, req.AddTokenAuth(ownerToken), status)
		}
		call("POST", "/api/v1/orgs", map[string]any{"username": "acme"}, http.StatusCreated)
		call("POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "app", "private": true, "auto_init": true}, http.StatusCreated)
		for user, units := range map[string][]string{"user4": {"repo.code"}, "user5": {"repo.code", "repo.actions"}} {
			team := DecodeJSON(t, call("POST", "/api/v1/orgs/acme/teams", map[string]any{"name": "readers-" + user, "permission": "read", "units": units}, http.StatusCreated), &api.Team{})
			call("PUT", fmt.Sprintf("/api/v1/teams/%d/members/%s", team.ID, user), nil, http.StatusNoContent)
			call("PUT", fmt.Sprintf("/api/v1/teams/%d/repos/acme/app", team.ID), nil, http.StatusNoContent)
		}
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "acme", LowerName: "app"})
		for user, actions := range map[int64]bool{4: false, 5: true} {
			perm, err := access_model.GetDoerRepoPermission(ctx, repo, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: user}))
			require.NoError(t, err)
			require.True(t, perm.CanRead(unit_model.TypeCode))
			require.Equal(t, actions, perm.CanRead(unit_model.TypeActions))
			require.False(t, perm.CanRead(unit_model.TypePullRequests))
		}

		const node, pull = 1, 2
		require.NoError(t, db.Insert(ctx,
			&anorak_model.AgentTask{OwnerID: repo.OwnerID, RepoID: repo.ID, Index: node, Title: "node", Status: agent.StatusDone, CreatorID: 2, DriverID: 2, NodeRunID: 1, Unlisted: true},
			&anorak_model.AgentTask{OwnerID: repo.OwnerID, RepoID: repo.ID, Index: pull, Title: "reviews", Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, PullID: 1, Unlisted: true}))
		require.NoError(t, journal.CreateStore(ctx, repo, repo.AgentsStorageRepo(), repo.ID, repo.ObjectFormatName))
		heads := map[string]map[int64]string{"/acme/app.git": {}, "/acme/app.agents.git": {}} // the code repo's journals are those of a repo not moved to its store yet
		for path, at := range map[string]git.RepositoryFacade{"/acme/app.git": repo, "/acme/app.agents.git": repo.AgentsStorageRepo()} {
			for _, index := range []int64{node, pull} {
				head, err := journal.Append(ctx, at, git.Sha1ObjectFormat, "", []agent.Envelope{{
					V: 1, ID: fmt.Sprintf("0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a8%d", index), Task: index, Seq: 1, Time: time.Now(), Kind: agent.KindComment,
					Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
				}}, journal.Meta{Index: index, Phase: agent.PhasePlan, Status: agent.StatusQueued}, &git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: time.Now()})
				require.NoError(t, err)
				heads[path][index] = head
			}
		}

		gitIn := func(dir string, cmd *gitcmd.Command) (string, error) {
			out, stderr, err := cmd.WithDir(dir).RunStdString(ctx)
			return out + stderr, err
		}
		// sees checks what a fetch from remote shows of each journal its path holds
		sees := func(t *testing.T, remote *url.URL, want map[int64]bool) {
			dir := t.TempDir()
			_, err := gitIn(dir, gitcmd.NewCommand("init", "-q"))
			require.NoError(t, err)
			refs, err := gitIn(dir, gitcmd.NewCommand("ls-remote").AddDynamicArguments(remote.String()))
			require.NoError(t, err, refs)
			if remote.Path == "/acme/app.git" {
				assert.Contains(t, refs, "refs/heads/", "the code is fetched")
			}
			for index, visible := range want {
				head := heads[remote.Path][index]
				assert.Equal(t, visible, strings.Contains(refs, head+"\t"+agent.TaskRef(index)), "task %d's ref", index)
				out, err := gitIn(dir, gitcmd.NewCommand("fetch", "-q").AddDynamicArguments(remote.String(), head))
				assert.Equal(t, visible, err == nil, "task %d's journal by ID: %s", index, out)
			}
		}
		for user, want := range map[string]map[int64]bool{"user4": {node: false, pull: false}, "user5": {node: true, pull: false}} {
			token := getTokenForLoggedInUser(t, loginUser(t, user), auth_model.AccessTokenScopeReadRepository)
			for name, path := range map[string]string{"Code": "/acme/app.git", "Store": "/acme/app.agents.git"} {
				remote := *u
				remote.Path, remote.User = path, url.UserPassword(user, token)
				t.Run(user+"HTTP"+name, func(t *testing.T) { sees(t, &remote, want) })
			}
			withKeyFile(t, "key-"+user, func(keyFile string) {
				t.Run("KeyOf"+user, doAPICreateUserKey(NewAPITestContext(t, user, "app", auth_model.AccessTokenScopeWriteUser), "k-"+user, keyFile))
				t.Run(user+"SSH", func(t *testing.T) { sees(t, createSSHUrl("/acme/app.git", u), want) })
			})
		}

		// By ID on the web and the API, the node's journal commit and tree in the code repo, and one a move to the store
		// left there unreferenced, answer user4 as an unknown ID would, while the code's commit answers both.
		store := repo.AgentsStorageRepo()
		moved, err := journal.Append(ctx, store, git.Sha1ObjectFormat, heads["/acme/app.agents.git"][node], []agent.Envelope{{
			V: 1, ID: "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a90", Task: node, Seq: 2, Time: time.Now(), Kind: agent.KindComment,
			Actor: agent.Actor{Type: agent.ActorUser, UserID: 2},
		}}, journal.Meta{Index: node, Phase: agent.PhasePlan, Status: agent.StatusQueued}, &git.Signature{Name: "gunter", Email: "gunter@noreply.example.com", When: time.Now()})
		require.NoError(t, err)
		require.NoError(t, gitcmd.NewCommand("fetch", "-q", "--no-write-fetch-head").AddDynamicArguments(gitrepo.RepoLocalPath(store), agent.TaskRef(node)+":refs/moved").WithRepo(repo).Run(ctx))
		require.NoError(t, gitcmd.NewCommand("update-ref", "-d", "refs/moved").WithRepo(repo).Run(ctx))
		nodeHead := heads["/acme/app.git"][node]
		code, err := git.GetFullCommitID(ctx, repo, repo.DefaultBranch)
		require.NoError(t, err)
		nodeTree, err := git.GetFullCommitID(ctx, repo, nodeHead+"^{tree}")
		require.NoError(t, err)
		for user, status := range map[string]int{"user4": http.StatusNotFound, "user5": http.StatusOK} {
			session := loginUser(t, user)
			token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeReadRepository)
			session.MakeRequest(t, NewRequest(t, "GET", "/acme/app/commit/"+code), http.StatusOK)
			for _, path := range []string{"/acme/app/commit/" + nodeHead, "/acme/app/archive/" + nodeHead + ".zip", "/acme/app/commit/" + moved} {
				session.MakeRequest(t, NewRequest(t, "GET", path), status)
			}
			for _, path := range []string{"/api/v1/repos/acme/app/git/commits/" + nodeHead, "/api/v1/repos/acme/app/git/trees/" + nodeTree} {
				MakeRequest(t, NewRequest(t, "GET", path).AddTokenAuth(token), status)
			}
		}
	})
}
