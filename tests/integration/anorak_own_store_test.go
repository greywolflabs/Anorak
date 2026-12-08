// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/url"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakOwnStore makes a repository's own pipeline store and follows it through the lists and the repository's
// rename, visibility, transfer, archive and delete.
func TestAnorakOwnStore(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { // making a store commits its README through the hooks
		ctx := t.Context()
		writer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		reader := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // user2/repo1, public
		require.NoError(t, repo_service.AddOrUpdateCollaborator(ctx, code, writer, perm_model.AccessModeWrite))

		_, _, err := anorak_service.EnsureOwnStore(ctx, reader, code)
		require.ErrorIs(t, err, anorak_service.ErrNoStoreRights)

		// two at once make one store, which anyone who can change the code sets off
		stores := make([]*repo_model.Repository, 2)
		var wg sync.WaitGroup
		for i := range stores {
			wg.Go(func() {
				s, _, err := anorak_service.EnsureOwnStore(ctx, writer, code)
				assert.NoError(t, err)
				stores[i] = s
			})
		}
		wg.Wait()
		require.NotNil(t, stores[0])
		require.NotNil(t, stores[1])
		assert.Equal(t, stores[0].ID, stores[1].ID)
		unittest.AssertCount(t, &anorak_model.PipelineRepo{CreatedFor: code.ID}, 1)
		store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: stores[0].ID})
		assert.Equal(t, "repo1-ci", store.Name)
		assert.Equal(t, code.OwnerID, store.OwnerID)
		assert.False(t, store.IsPrivate)
		require.NoError(t, store.LoadUnits(ctx))
		var units []unit_model.Type
		for _, u := range store.Units {
			units = append(units, u.Type)
		}
		assert.ElementsMatch(t, []unit_model.Type{unit_model.TypeCode, unit_model.TypePullRequests}, units)
		linked, err := anorak_model.IsCILinked(ctx, code.ID, store.ID)
		require.NoError(t, err)
		assert.True(t, linked, "the own store counts as linked")
		writerPerm, err := access_model.GetDoerRepoPermission(ctx, store, writer)
		require.NoError(t, err)
		assert.True(t, writerPerm.CanWrite(unit_model.TypeCode), "the writer gets the access they have on the code")
		assert.False(t, writerPerm.IsAdmin(), "and never more")
		unittest.AssertNotExistsBean(t, &repo_model.Collaboration{RepoID: store.ID, UserID: writer.ID}) // from the code repo, not a row of its own

		// tucked out of every list, still at its own address
		sess := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, sess, auth_model.AccessTokenScopeReadRepository, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeReadUser)
		for _, page := range []string{"/explore/repos?q=repo1", "/user2?tab=repositories&q=repo1", "/repo/search?q=repo1"} {
			assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", page), http.StatusOK).Body.String(), "repo1-ci", page)
		}
		for _, list := range []string{"/api/v1/repos/search?q=repo1", "/api/v1/user/repos", "/api/v1/users/user2/repos"} {
			assert.NotContains(t, MakeRequest(t, NewRequest(t, "GET", list).AddTokenAuth(token), http.StatusOK).Body.String(), "repo1-ci", list)
		}
		assert.Contains(t, loginUser(t, "user1").MakeRequest(t, NewRequest(t, "GET", "/-/admin/repos?q=repo1-ci"), http.StatusOK).Body.String(), "store of user2/repo1")
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci"), http.StatusOK).Body.String(), `This is the pipeline store of <a href="/user2/repo1">user2/repo1</a>`)
		MakeRequest(t, NewRequest(t, "GET", "/api/v1/repos/user2/repo1-ci").AddTokenAuth(token), http.StatusOK)
		resp := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci/pipelines?ref_type=branch&ref=master"), http.StatusFound)
		assert.Equal(t, "/user2/repo1/pipelines?ref_type=branch&ref=master", resp.Header().Get("Location"), "its own Pipelines tab is the code repo's")
		assert.NotContains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci/settings/pipelines"), http.StatusOK).Body.String(), `name="pipeline_repo"`)
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1-ci/settings/pipelines/repo", map[string]string{}), http.StatusBadRequest)
		unittest.AssertExistsAndLoadBean(t, &anorak_model.PipelineRepo{RepoID: store.ID})

		// stores never count against a limit
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		limited := *user2
		limited.MaxRepoCreation = user2.NumRepos
		assert.False(t, limited.CanCreateRepoIn(&limited))
		assert.True(t, repo_model.CanCreateRepoIn(ctx, &limited, &limited))

		// visibility follows both ways, and a store is never more visible than its repository
		require.NoError(t, repo_service.MakeRepoPrivate(ctx, code, true))
		assert.True(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID}).IsPrivate)
		public := false
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1-ci", &api.EditRepoOption{Private: &public}).AddTokenAuth(token), http.StatusUnprocessableEntity)
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1-ci/settings", map[string]string{"action": "visibility", "private": "false"}), http.StatusBadRequest)
		MakeRequest(t, NewRequestWithJSON(t, "PATCH", "/api/v1/repos/user2/repo1", &api.EditRepoOption{Private: &public}).AddTokenAuth(token), http.StatusOK)
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID}).IsPrivate)

		// renamed with its repository while it has its given name and the new one is free
		code = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: code.ID})
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, user2, code, "app"))
		assert.Equal(t, "app-ci", unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID}).Name)
		_, err = repo_service.CreateRepository(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "web-ci"})
		require.NoError(t, err)
		require.NoError(t, repo_service.ChangeRepositoryName(ctx, user2, code, "web"))
		assert.Equal(t, "app-ci", unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID}).Name, "web-ci is taken")

		// transferred with its repository, under a free name there
		org3 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 3})
		_, err = repo_service.CreateRepository(ctx, user2, org3, repo_service.CreateRepoOptions{Name: "app-ci"})
		require.NoError(t, err)
		require.NoError(t, repo_service.StartRepositoryTransfer(ctx, user2, org3, code, nil))
		store = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID})
		assert.Equal(t, org3.ID, store.OwnerID)
		assert.Equal(t, "web-ci-2", store.Name)
		own, err := anorak_model.OwnStoreOf(ctx, code.ID)
		require.NoError(t, err)
		require.NotNil(t, own)
		assert.Equal(t, store.ID, own.ID)
		linked, err = anorak_model.IsCILinked(ctx, code.ID, store.ID)
		require.NoError(t, err)
		assert.True(t, linked)

		// archived: the builder goes read-only, the store is left alone
		code = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: code.ID})
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		require.NoError(t, createOrReplaceFileInBranch(admin, store, "build.yaml", store.DefaultBranch, "on: push\njobs:\n  b:\n    runs-on: ubuntu-latest\n    steps:\n      - run: true\n"))
		require.NoError(t, repo_model.SetArchiveRepoState(ctx, code, true))
		adminSess := loginUser(t, "user1")
		node := adminSess.MakeRequest(t, NewRequest(t, "GET", "/org3/web/pipelines/build.yaml/b?ref_type=branch&ref="+store.DefaultBranch), http.StatusOK).Body.String()
		assert.Contains(t, node, "&#34;read_only&#34;:&#34;archived&#34;")
		assert.False(t, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: store.ID}).IsArchived)
		require.NoError(t, repo_model.SetArchiveRepoState(ctx, code, false))

		// deleted with its repository, the dialog says so
		assert.Contains(t, adminSess.MakeRequest(t, NewRequest(t, "GET", "/org3/web/settings"), http.StatusOK).Body.String(), `Its pipeline store <a href="/org3/web-ci-2">org3/web-ci-2</a> is deleted with it.`)
		assert.Contains(t, adminSess.MakeRequest(t, NewRequest(t, "GET", "/org3/web-ci-2/settings"), http.StatusOK).Body.String(), "deleting it removes that repository's pipelines")
		require.NoError(t, repo_service.DeleteRepository(ctx, user2, code, true))
		unittest.AssertNotExistsBean(t, &repo_model.Repository{ID: store.ID})

		// a store other repositories use stays, as an ordinary pipeline repository
		code = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 16}) // user2/repo16
		store, _, err = anorak_service.EnsureOwnStore(ctx, user2, code)
		require.NoError(t, err)
		_, err = anorak_model.AddCILink(ctx, 2, store.ID, user2.ID)
		require.NoError(t, err)
		assert.Contains(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo16/settings"), http.StatusOK).Body.String(), "stays, as a shared pipeline repository")
		require.NoError(t, repo_service.DeleteRepository(ctx, user2, code, true))
		kept := unittest.AssertExistsAndLoadBean(t, &anorak_model.PipelineRepo{RepoID: store.ID})
		assert.Zero(t, kept.CreatedFor)
		assert.Contains(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/repos").AddTokenAuth(token), http.StatusOK).Body.String(), store.Name, "listed again")

		// a store deleted by hand leaves room for a fresh one
		code = unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2
		first, _, err := anorak_service.EnsureOwnStore(ctx, user2, code)
		require.NoError(t, err)
		require.NoError(t, repo_service.DeleteRepository(ctx, user2, first, true))
		unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: code.ID})
		_, err = repo_service.CreateRepository(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "repo2-ci"})
		require.NoError(t, err)
		_, _, err = anorak_service.EnsureOwnStoreNamed(ctx, user2, code, "repo2-ci")
		require.ErrorIs(t, err, anorak_service.ErrStoreNameTaken, "the name an agent's turn was given, taken meanwhile")
		fresh, created, err := anorak_service.EnsureOwnStore(ctx, user2, code)
		require.NoError(t, err)
		assert.True(t, created)
		assert.NotEqual(t, first.ID, fresh.ID)
		assert.Equal(t, "repo2-ci-2", fresh.Name)
	})
}
