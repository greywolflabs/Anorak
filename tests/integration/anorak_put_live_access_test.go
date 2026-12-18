// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakPutLiveAccess follows "only admins put changes live" in acme/app-ci, the pipeline repository acme/app links,
// through the web, git over HTTPS and the API: team app-writers (user4) writes both, user5 reads acme/app-ci, user2
// owns acme.
func TestAnorakPutLiveAccess(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		ctx := t.Context()
		owner := loginUser(t, "user2")
		ownerToken := getTokenForLoggedInUser(t, owner, auth_model.AccessTokenScopeWriteOrganization, auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeReadUser)
		writer := loginUser(t, "user4")
		writerToken := getTokenForLoggedInUser(t, writer, auth_model.AccessTokenScopeWriteRepository)
		apiAs := func(token, method, path string, body any, status int) json.Decoder {
			req := NewRequestWithJSON(t, method, path, body).AddTokenAuth(token)
			if body == nil {
				req = NewRequest(t, method, path).AddTokenAuth(token)
			}
			return json.NewDecoder(MakeRequest(t, req, status).Body)
		}

		apiAs(ownerToken, "POST", "/api/v1/orgs", map[string]any{"username": "acme"}, http.StatusCreated)
		apiAs(ownerToken, "POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "app", "private": true, "auto_init": true, "readme": "Default", "default_branch": "main"}, http.StatusCreated)
		var team api.Team
		require.NoError(t, apiAs(ownerToken, "POST", "/api/v1/orgs/acme/teams", map[string]any{"name": "app-writers", "permission": "write", "units": []string{"repo.code", "repo.pulls"}}, http.StatusCreated).Decode(&team))
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/members/user4", team.ID), nil, http.StatusNoContent)
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/acme/app", team.ID), nil, http.StatusNoContent)
		code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "acme", LowerName: "app"})
		user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
		store := linkedPipelineRepo(t, user2, code)
		apiAs(ownerToken, "PUT", fmt.Sprintf("/api/v1/teams/%d/repos/acme/app-ci", team.ID), nil, http.StatusNoContent)
		apiAs(ownerToken, "PUT", "/api/v1/repos/acme/app-ci/collaborators/user5", map[string]any{"permission": "read"}, http.StatusNoContent)
		storeAPI := "/api/v1/repos/acme/app-ci"

		t.Run("Read", func(t *testing.T) {
			loginUser(t, "user5").MakeRequest(t, NewRequest(t, "GET", "/acme/app-ci/src/branch/main/README.md"), http.StatusOK)
			loginUser(t, "user8").MakeRequest(t, NewRequest(t, "GET", "/acme/app-ci"), http.StatusNotFound)
			MakeRequest(t, NewRequest(t, "GET", "/acme/app-ci"), http.StatusNotFound)
			apiAs(getTokenForLoggedInUser(t, loginUser(t, "user5"), auth_model.AccessTokenScopeReadRepository), "GET", storeAPI+"/contents/README.md", nil, http.StatusOK)
		})

		const pipeline = "on: workflow_call\njobs:\n  build:\n    runs-on: x\n    steps:\n      - run: make\n"
		t.Run("ProposeSavesTheDraft", func(t *testing.T) {
			link := "/acme/app-ci/pipelines/propose"
			files := []any{map[string]any{"path": "pipelines/build.yaml", "op": "create", "content": pipeline}}
			var check anorak_service.ProposalCheck
			resp := writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			assert.Equal(t, "drafts/4", check.Branch)
			assert.Equal(t, "drafts/4", check.DraftBranch)
			assert.Empty(t, check.DraftLink)
			writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "new_branch": "feature", "title": "Build"}), http.StatusUnprocessableEntity)
			writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "new_branch": "drafts/4", "title": "Build"}), http.StatusOK)
			resp = writer.MakeRequest(t, NewRequestWithJSON(t, "POST", link, map[string]any{"branch": "main", "files": files, "check": true}), http.StatusOK)
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &check))
			assert.NotEmpty(t, check.DraftLink, "a second draft opens the first")
		})

		t.Run("MergeIsPromote", func(t *testing.T) {
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/4"})
			apiAs(writerToken, "POST", fmt.Sprintf("%s/pulls/%d/merge", storeAPI, pr.Index), map[string]any{"Do": "merge"}, http.StatusMethodNotAllowed)
		})

		clone := t.TempDir()
		remote := func(name, token string) string {
			r := *u
			r.Path, r.User = "/acme/app-ci.git", url.UserPassword(name, token)
			return r.String()
		}
		gitIn := func(args ...string) error {
			_, _, err := gitcmd.NewCommand().AddArguments(gitcmd.ToTrustedCmdArgs(args)...).WithDir(clone).RunStdString(ctx)
			return err
		}
		commit := func(content string) {
			require.NoError(t, os.WriteFile(filepath.Join(clone, "notes.txt"), []byte(content), 0o644))
			require.NoError(t, gitIn("add", "notes.txt"))
			require.NoError(t, gitIn("-c", "user.name=t", "-c", "user.email=t@t.t", "commit", "-m", content))
		}
		t.Run("GitPush", func(t *testing.T) {
			_, _, err := gitcmd.NewCommand("clone").AddDynamicArguments(remote("user4", writerToken), clone).RunStdString(ctx)
			require.NoError(t, err)
			require.NoError(t, gitIn("checkout", "-b", "drafts/4", "origin/drafts/4"))
			commit("one")
			assert.NoError(t, gitIn("push", "origin", "drafts/4"), "their draft")
			assert.Error(t, gitIn("push", "origin", "HEAD:refs/heads/main"), "production")
			assert.Error(t, gitIn("push", "--force", "origin", "HEAD:refs/heads/main"), "production, forced")
			assert.Error(t, gitIn("push", "origin", "HEAD:refs/heads/drafts/5"), "another person's draft")
			assert.Error(t, gitIn("push", "origin", "HEAD:refs/heads/feature"), "a branch of their own naming")
			require.NoError(t, gitIn("tag", "v1"))
			assert.Error(t, gitIn("push", "origin", "v1"), "a tag")
			require.NoError(t, gitIn("commit", "--amend", "-m", "one, again"))
			assert.NoError(t, gitIn("push", "--force", "origin", "drafts/4"), "their draft, forced")
		})

		t.Run("Web", func(t *testing.T) {
			testEditFile(t, writer, "acme", "app-ci", "drafts/4", "README.md", "edited in their draft")
			resp := testEditorActionPostRequest(t, writer, "/acme/app-ci/_edit/drafts/4/README.md", map[string]string{
				"tree_path": "README.md", "content": "elsewhere", "commit_choice": "commit-to-new-branch", "new_branch_name": "elsewhere",
			})
			assert.NotEqual(t, http.StatusOK, resp.Code)
			writer.MakeRequest(t, NewRequestWithValues(t, "POST", "/acme/app-ci/branches/_new/branch/main", map[string]string{"new_branch_name": "made-on-the-web"}), NoExpectedStatus)
			for _, b := range []string{"elsewhere", "made-on-the-web"} {
				exists, err := git_model.IsBranchExist(ctx, store.ID, b)
				require.NoError(t, err)
				assert.False(t, exists, b)
			}
		})

		t.Run("API", func(t *testing.T) {
			file := func(branch, newBranch string) map[string]any {
				return map[string]any{"content": base64.StdEncoding.EncodeToString([]byte("x")), "branch": branch, "new_branch": newBranch}
			}
			apiAs(writerToken, "POST", storeAPI+"/contents/api.txt", file("drafts/4", ""), http.StatusCreated)
			MakeRequest(t, NewRequestWithJSON(t, "POST", storeAPI+"/contents/api2.txt", file("main", "")).AddTokenAuth(writerToken), NoExpectedStatus)
			MakeRequest(t, NewRequestWithJSON(t, "POST", storeAPI+"/contents/api3.txt", file("main", "api-branch")).AddTokenAuth(writerToken), NoExpectedStatus)
			apiAs(writerToken, "POST", storeAPI+"/branches", map[string]any{"new_branch_name": "api-made", "old_branch_name": "main"}, http.StatusForbidden)
			for _, b := range []string{"api-branch", "api-made"} {
				exists, err := git_model.IsBranchExist(ctx, store.ID, b)
				require.NoError(t, err)
				assert.False(t, exists, b)
			}
			apiAs(ownerToken, "GET", storeAPI+"/contents/api2.txt?ref=main", nil, http.StatusNotFound) // nothing landed on production
			MakeRequest(t, NewRequestWithJSON(t, "POST", storeAPI+"/tags", map[string]any{"tag_name": "v2", "target": "main"}).AddTokenAuth(writerToken), NoExpectedStatus)
			unittest.AssertNotExistsBean(t, &repo_model.Release{RepoID: store.ID, LowerTagName: "v2"})

			apiAs(ownerToken, "POST", storeAPI+"/branches", map[string]any{"new_branch_name": "owners", "old_branch_name": "main"}, http.StatusCreated)
			apiAs(writerToken, "DELETE", storeAPI+"/branches/owners", nil, http.StatusForbidden)
			var assignees []api.User
			require.NoError(t, apiAs(ownerToken, "GET", storeAPI+"/assignees", nil, http.StatusOK).Decode(&assignees))
			names := make([]string, 0, len(assignees))
			for _, a := range assignees {
				names = append(names, a.UserName)
			}
			assert.Contains(t, names, "user4", "its writers, though they only save drafts")
		})

		t.Run("Lists", func(t *testing.T) {
			listed := func(id int64) bool {
				doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id})
				ids, _, err := repo_model.SearchRepositoryIDs(ctx, repo_model.SearchRepoOptions{Actor: doer, Private: true, Keyword: "app-ci", ListOptions: db.ListOptionsAll})
				require.NoError(t, err)
				return slices.Contains(ids, store.ID)
			}
			assert.True(t, listed(4), "listed like any repository")
			assert.False(t, listed(8))
		})

		t.Run("Promote", func(t *testing.T) {
			pr := unittest.AssertExistsAndLoadBean(t, &issues_model.PullRequest{BaseRepoID: store.ID, HeadBranch: "drafts/4"})
			apiAs(ownerToken, "POST", fmt.Sprintf("%s/pulls/%d/merge", storeAPI, pr.Index), map[string]any{"Do": "merge"}, http.StatusOK)
			writer.MakeRequest(t, NewRequestWithValues(t, "POST", "/acme/app-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false"}), http.StatusNotFound) // settings are the admins'
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/acme/app/settings/pipelines/promote", map[string]string{"admins_put_live": "false"}), http.StatusNotFound)     // a code repo has no such setting
			page := owner.MakeRequest(t, NewRequest(t, "GET", "/acme/app-ci/settings/pipelines"), http.StatusOK).Body.String()
			assert.Contains(t, page, `name="admins_put_live" value="true"`)
			owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/acme/app-ci/settings/pipelines/promote", map[string]string{"admins_put_live": "false"}), http.StatusOK)
			page = owner.MakeRequest(t, NewRequest(t, "GET", "/acme/app-ci/settings/pipelines"), http.StatusOK).Body.String()
			assert.Contains(t, page, `name="admins_put_live" value="false"`)
			require.NoError(t, gitIn("fetch", "origin"))
			require.NoError(t, gitIn("checkout", "-B", "main", "origin/main"))
			commit("promoted by a writer")
			assert.NoError(t, gitIn("push", "origin", "main"), "everyone who writes puts changes live")
			perm, err := access_model.GetDoerRepoPermission(ctx, store, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
			require.NoError(t, err)
			assert.False(t, perm.IsAdmin(), "its settings stay with admins")
		})

		t.Run("NotConvertedYet", func(t *testing.T) { // a store of an older version is locked to all but its owners until converted
			repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
			apiAs(ownerToken, "PUT", "/api/v1/repos/user2/repo1/collaborators/user4", map[string]any{"permission": "write"}, http.StatusNoContent)
			legacyPipelineStore(t, user2, repo1)
			apiAs(ownerToken, "PUT", "/api/v1/repos/user2/repo1-ci/collaborators/user5", map[string]any{"permission": "admin"}, http.StatusNoContent)
			owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci/src/branch/master/README.md"), http.StatusOK)
			for _, sess := range []*TestSession{emptyTestSession(t), writer, loginUser(t, "user5")} {
				sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1-ci/src/branch/master/README.md"), http.StatusNotFound)
			}
			apiAs(writerToken, "GET", "/api/v1/repos/user2/repo1-ci/contents/README.md", nil, http.StatusNotFound)
			r := *u
			r.Path, r.User = "/user2/repo1-ci.git", url.UserPassword("user4", writerToken)
			_, _, err := gitcmd.NewCommand("clone").AddDynamicArguments(r.String(), t.TempDir()).RunStdString(ctx)
			assert.Error(t, err, "nor over git")
			sshURL := createSSHUrl("/user2/repo1-ci.git", u)
			for user, clone := range map[string]func(*url.URL) func(*testing.T){"user4": doGitCloneFail, "user2": func(u *url.URL) func(*testing.T) { return doGitClone(t.TempDir(), u) }} {
				withKeyFile(t, "key-"+user, func(keyFile string) {
					t.Run("KeyOf"+user, doAPICreateUserKey(NewAPITestContext(t, user, "repo1", auth_model.AccessTokenScopeWriteUser), "k-"+user, keyFile))
					t.Run("SSHAs"+user, clone(sshURL)) // a public repo's SSH reads skip the permission check otherwise
				})
			}
		})

		t.Run("SharedPipelineRepo", func(t *testing.T) {
			apiAs(ownerToken, "POST", "/api/v1/orgs/acme/repos", map[string]any{"name": "pipes", "private": true, "auto_init": true}, http.StatusCreated)
			shared := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{OwnerName: "acme", LowerName: "pipes"})
			require.NoError(t, anorak_model.MarkPipelineRepo(ctx, shared))
			apiAs(ownerToken, "PUT", "/api/v1/repos/acme/pipes/collaborators/user8", map[string]any{"permission": "write"}, http.StatusNoContent)
			perm, err := access_model.GetDoerRepoPermission(ctx, shared, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 8}))
			require.NoError(t, err)
			assert.True(t, perm.CanWrite(unit_model.TypeCode))
			assert.False(t, perm.OnlyOwnDrafts(), "everyone who writes puts changes live unless its admins choose otherwise")
		})
	})
}
