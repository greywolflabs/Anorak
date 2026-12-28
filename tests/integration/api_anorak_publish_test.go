// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakPublish: /repos/{o}/{r}/publish is for repository admins; a repository that isn't published says so,
// and publishing it asks for a GitHub sign-in first.
func TestAPIAnorakPublish(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	token := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository)
	readOnly := getUserToken(t, "user2", auth_model.AccessTokenScopeReadRepository)
	reader := getUserToken(t, "user4", auth_model.AccessTokenScopeWriteRepository)
	const base = "/api/v1/repos/user2/repo1/publish"

	s := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base).AddTokenAuth(token), http.StatusOK), &api.PublishState{})
	assert.False(t, s.Published)
	MakeRequest(t, NewRequest(t, "GET", base).AddTokenAuth(reader), http.StatusForbidden)
	MakeRequest(t, NewRequestWithJSON(t, "POST", base, api.PublishOption{Owner: "tj", Name: "app"}).AddTokenAuth(readOnly), http.StatusForbidden)

	owners := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", base+"/owners").AddTokenAuth(token), http.StatusOK), &api.PublishOwners{})
	assert.Equal(t, []any{"", []string{}}, []any{owners.SignIn, owners.Owners})
	agentErr := func(req *RequestWrapper, status int) string {
		return DecodeJSON(t, MakeRequest(t, req.AddTokenAuth(token), status), &api.AgentError{}).Error
	}
	assert.Equal(t, "no_sign_in", agentErr(NewRequest(t, "GET", base+"/target?host_owner=tj&host_name=app"), http.StatusConflict))
	assert.Equal(t, "no_sign_in", agentErr(NewRequestWithJSON(t, "POST", base, api.PublishOption{Owner: "tj", Name: "app"}), http.StatusConflict))
	assert.Equal(t, "not_published", agentErr(NewRequestWithJSON(t, "POST", base+"/push", api.PublishPushOption{}), http.StatusNotFound))
	assert.Equal(t, "invalid", agentErr(NewRequestWithJSON(t, "PATCH", base, api.PublishChangeOption{Sync: "sometimes"}), http.StatusUnprocessableEntity))
	assert.Equal(t, "not_published", agentErr(NewRequest(t, "DELETE", base), http.StatusNotFound))
}

// TestAnorakPublishPages: an admin gets the header's Publish button and the settings page; once published, admins get
// On GitHub and the card, readers only the link to the public repository on GitHub.
func TestAnorakPublishPages(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	admin, reader := loginUser(t, "user2"), loginUser(t, "user4")
	page := func(s *TestSession, url string) string {
		return s.MakeRequest(t, NewRequest(t, "GET", url), http.StatusOK).Body.String()
	}

	assert.Contains(t, page(admin, "/user2/repo1"), `data-global-init="initRepoPublishOpen"`)
	assert.NotContains(t, page(reader, "/user2/repo1"), `id="repo-publish-modal"`)
	assert.Contains(t, page(admin, "/user2/repo1/settings/publish"), `data-global-init="initRepoPublishOpen"`)
	owners := DecodeJSON(t, admin.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings/publish/options"), http.StatusOK), &api.PublishOwners{})
	assert.Empty(t, owners.SignIn)
	reader.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings/publish/state"), http.StatusNotFound)

	assert.NoError(t, db.Insert(t.Context(), &anorak_model.Publish{
		RepoID: 1, Host: "github", HostRepoID: 7, Owner: "tj", Name: "app",
		Private: false, PublisherID: 2, State: "paused", Reason: "diverged",
	}))
	header := page(admin, "/user2/repo1")
	assert.Contains(t, header, `href="/user2/repo1/settings/publish" data-global-init="initRepoPublishedButton"`)
	assert.NotContains(t, header, `data-global-init="initRepoPublishOpen"`)
	assert.Contains(t, page(admin, "/user2/repo1/settings/publish"), `data-global-init="initRepoPublishCard"`)
	assert.Contains(t, page(reader, "/user2/repo1"), `href="https://github.com/tj/app"`)
	state := DecodeJSON(t, admin.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings/publish/state"), http.StatusOK), &api.PublishState{})
	assert.Equal(t, []string{"paused", "diverged"}, []string{state.State, state.Reason})
}

// TestAnorakPublishBringIn: GitHub has a commit on master that Anorak doesn't; Bring them in fetches it with the
// presser's sign-in and merges it into Anorak's master as them through Anorak's push path, unless branch protection
// doesn't let them push, which leaves master as it was and says why.
func TestAnorakPublishBringIn(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { testAnorakPublishBringIn(t, "github") }) // the push hooks call the internal API
}

// TestAnorakPublishBringInGitLab: the same on a self-hosted GitLab.
func TestAnorakPublishBringInGitLab(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { testAnorakPublishBringIn(t, "gitlab") })
}

// TestAnorakPublishBringInBitbucket: the same on Bitbucket.
func TestAnorakPublishBringInBitbucket(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) { testAnorakPublishBringIn(t, "bitbucket") })
}

func testAnorakPublishBringIn(t *testing.T, kind string) {
	ctx := t.Context()
	dir := t.TempDir()
	newServer := httptest.NewServer
	if kind != "github" {
		newServer = httptest.NewTLSServer
	}
	const wsUUID, repoUUID = "{00000000-0000-4000-8000-00000000000a}", "{10000000-0000-4000-8000-000000000007}"
	var srv *httptest.Server
	srv = newServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repositories/7":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 7, "name": "app", "private": true, "default_branch": "master",
				"owner": map[string]string{"login": "tj"}, "permissions": map[string]bool{"push": true},
			})
		case "/2.0/repositories/" + wsUUID + "/" + repoUUID:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"uuid": repoUUID, "full_name": "tj/app", "is_private": true, "mainbranch": map[string]string{"name": "master"},
				"workspace": map[string]string{"uuid": wsUUID},
			})
		case "/2.0/user/workspaces/tj/permissions/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"values": []any{map[string]any{"permission": "write", "repository": map[string]string{"uuid": repoUUID}}}})
		case "/api/v4/projects/7":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 7, "path": "app", "visibility": "private", "default_branch": "master", "web_url": srv.URL + "/tj/app",
				"namespace": map[string]string{"full_path": "tj"}, "permissions": map[string]any{"project_access": map[string]int{"access_level": 40}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "loopback")()
	defer test.MockVariableValue(&setting.Migrations.SkipTLSVerify, true)()
	defer anorak_service.MockGitHub(srv.URL, "file://"+dir+"/")()
	defer anorak_service.MockGitLabGit(dir)()
	defer anorak_service.MockBitbucket(srv.URL, dir)()
	baseURL, hostName, hostRepoID, hostRepoKey := "", "GitHub", int64(7), ""
	switch kind {
	case "gitlab":
		baseURL, hostName = srv.URL, "GitLab"
	case "bitbucket":
		hostName, hostRepoID, hostRepoKey = "Bitbucket", anorak_service.BitbucketRepoID(repoUUID), wsUUID+"/"+repoUUID
	}
	enc, err := secret.EncryptSecret(setting.SecretKey, "ghp_bringin1234")
	require.NoError(t, err)
	require.NoError(t, anorak_model.SaveGitHostSignIn(ctx, &anorak_model.GitHostSignIn{UserID: 2, Host: kind, BaseURL: baseURL, Kind: "classic", TokenEnc: enc, TokenHint: "1234", Login: "tj"}))

	gitIn := func(gitDir, stdin string, args ...string) string {
		t.Helper()
		out, _, err := gitcmd.NewCommand(gitcmd.ToTrustedCmdArgs(args)...).WithDir(gitDir).WithStdinBytes([]byte(stdin)).RunStdString(ctx)
		require.NoError(t, err, args)
		return strings.TrimSpace(out)
	}
	// addFile makes a commit on parent in gitDir with one more file, without moving any ref
	addFile := func(gitDir, parent, file string) string {
		blob := gitIn(gitDir, file+"\n", "hash-object", "-w", "--stdin")
		tree := gitIn(gitDir, gitIn(gitDir, "", "ls-tree", parent)+"\n100644 blob "+blob+"\t"+file+"\n", "mktree")
		return gitIn(gitDir, "", "commit-tree", tree, "-p", parent, "-m", "add "+file)
	}
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	local := gitrepo.RepoLocalPath(repo)
	base := gitIn(local, "", "rev-parse", "refs/heads/master")
	hostRepo := filepath.Join(dir, "tj", "app.git")
	gitIn(dir, "", "init", "--bare", "--quiet", hostRepo)
	gitIn(local, "", "push", "--quiet", "file://"+hostRepo, base+":refs/heads/master")
	foreign := addFile(hostRepo, base, "github.txt")
	gitIn(hostRepo, "", "update-ref", "refs/heads/master", foreign)
	mine := addFile(local, base, "anorak.txt")
	gitIn(local, "", "update-ref", "refs/heads/master", mine)
	detail := `{"branches":[{"name":"master","ours":"` + mine + `","theirs":"` + foreign + `"}]}`
	require.NoError(t, db.Insert(ctx, &anorak_model.Publish{
		RepoID: 1, Host: kind, BaseURL: baseURL, HostRepoID: hostRepoID, HostRepoKey: hostRepoKey, Owner: "tj", Name: "app", Private: true, Sync: "default",
		PublisherID: 2, State: "paused", Reason: "diverged", Detail: detail,
	}))

	admin := loginUser(t, "user2")
	bringIn := func() *api.PublishState {
		t.Helper()
		req := NewRequestWithValues(t, "POST", "/user2/repo1/settings/publish/bring-in", map[string]string{"branch": "master", "theirs": foreign})
		return DecodeJSON(t, admin.MakeRequest(t, req, http.StatusOK), &api.PublishState{})
	}
	protected := &git_model.ProtectedBranch{RepoID: 1, RuleName: "master"}
	require.NoError(t, db.Insert(ctx, protected))
	s := bringIn()
	require.Len(t, s.Branches, 1)
	assert.Equal(t, []string{"paused", "protected"}, []string{s.State, s.Branches[0].NotMerged})
	assert.Equal(t, mine, gitIn(local, "", "rev-parse", "refs/heads/master"))
	_, err = db.DeleteByID[git_model.ProtectedBranch](ctx, protected.ID)
	require.NoError(t, err)

	s = bringIn()
	require.NotEqual(t, "paused", s.State, "pushing carries on: %+v", s.Branches)
	merged := gitIn(local, "", "rev-parse", "refs/heads/master")
	assert.Equal(t, mine+" "+foreign, gitIn(local, "", "log", "-1", "--format=%P", merged))
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	assert.Equal(t, user2.GetEmail(), gitIn(local, "", "log", "-1", "--format=%ae", merged))
	assert.Contains(t, gitIn(local, "", "log", "-1", "--format=%s", merged), "Merge "+hostName+"'s master into master")
}
