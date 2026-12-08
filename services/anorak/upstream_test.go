// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitHub answers GitHub's API for upstream sign-ins: each token sees the repos listed for it, with push where
// marked, a classic token (ghp_) carries the repo scope unless it ends in "noscope", and the app (any JWT) is installed
// with the permissions given per repo.
func fakeGitHub(t *testing.T, repos map[string]map[string]bool, app map[string]map[string]string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if strings.HasPrefix(token, "ey") { // the app's JWT
			switch {
			case r.URL.Path == "/app":
				_ = json.NewEncoder(w).Encode(map[string]string{"slug": "anorak-sender"})
			case strings.HasSuffix(r.URL.Path, "/installation"):
				perms, has := app[strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/"), "/installation")]
				if !has {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "permissions": perms})
			case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(map[string]string{"token": "ghs_installation"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
			return
		}
		seen, ok := repos[token]
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case strings.HasPrefix(token, "ghp_") && !strings.HasSuffix(token, "noscope"):
			w.Header().Set("X-OAuth-Scopes", "repo, read:org")
		case strings.HasPrefix(token, "ghp_"):
			w.Header().Set("X-OAuth-Scopes", "read:org")
		}
		switch {
		case r.URL.Path == "/user":
			_ = json.NewEncoder(w).Encode(map[string]string{"login": "tj"})
		case r.URL.Path == "/user/repos":
			var list []map[string]string
			for name := range seen {
				list = append(list, map[string]string{"full_name": name})
			}
			_ = json.NewEncoder(w).Encode(list)
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			push, has := seen[strings.TrimPrefix(r.URL.Path, "/repos/")]
			if !has {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"permissions": map[string]bool{"push": push}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&githubAPI, srv.URL))
}

// TestRepoUpstreamToken: an imported repo keeps a fine-grained token for its upstream, or the owner's fork, encrypted;
// a token that is classic, can't push or reaches other repos is refused.
func TestRepoUpstreamToken(t *testing.T) {
	f := newAgentsFixture(t)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	_, has, err := GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.False(t, has, "a repo not imported from GitHub has no upstream")
	set := func(token, fork string) error {
		return SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{Token: token, Fork: fork})
	}
	assertAgentErr(t, set("github_pat_x", ""), "no_upstream")

	repo.OriginalServiceType, repo.OriginalURL = api.GithubService, "https://github.com/acme/app.git"
	const good, direct, readOnly, wide, classic, noScope = "github_pat_good1234", "github_pat_direct12", "github_pat_readonly1", "github_pat_wide1234", "ghp_classic12345678", "ghp_noscope"
	fakeGitHub(t, map[string]map[string]bool{
		good:     {"acme/app": true, "tj/app": true},
		direct:   {"acme/app": true},
		readOnly: {"acme/app": false},
		wide:     {"acme/app": true, "acme/other": true},
		classic:  {"acme/app": true, "acme/other": true, "tj/app": true},
		noScope:  {"acme/app": true},
	}, map[string]map[string]string{
		"acme/app": {"contents": "write", "pull_requests": "write"},
		"tj/app":   {"contents": "write"},
		"tj/ro":    {"contents": "read"},
	})

	assertAgentErr(t, set("gho_oauth", ""), "token_refused")
	assertAgentErr(t, set(noScope, ""), "token_refused")
	assertAgentErr(t, set(readOnly, ""), "token_refused")
	assertAgentErr(t, set(wide, ""), "token_refused")
	assertAgentErr(t, set("github_pat_unknown12", ""), "token_refused")
	assertAgentErr(t, set(good, "not a fork"), "invalid")
	assertAgentErr(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{}), "invalid")

	require.NoError(t, set(good, "tj/app"))
	up, _, err := GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "acme", up.Owner)
	assert.Equal(t, "app", up.Name)
	assert.Equal(t, "1234", up.TokenHint)
	assert.Equal(t, "fine_grained", up.Kind)
	assert.Equal(t, "tj", up.TokenLogin)
	assert.Equal(t, "tj/app", up.Fork)
	row, has, err := anorak_model.GetAgentUpstream(f.ctx, repo.ID)
	require.NoError(t, err)
	require.True(t, has)
	assert.NotContains(t, row.TokenEnc, good, "kept encrypted")
	plain, err := secret.DecryptSecret(setting.SecretKey, row.TokenEnc)
	require.NoError(t, err)
	assert.Equal(t, good, plain)

	assertAgentErr(t, set(good, ""), "token_refused") // it reaches the fork too
	require.NoError(t, set(direct, ""), "replaced")
	up, _, err = GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.Empty(t, up.Fork)
	require.NoError(t, set(classic, ""), "a classic token reaches every repo")
	up, _, err = GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "classic", up.Kind)

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	pemKey := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	assertAgentErr(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{AppID: 5, AppKey: "not a key"}), "token_refused")
	assertAgentErr(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{AppID: 5, AppKey: pemKey, Fork: "tj/ro"}), "token_refused")   // can't push there
	assertAgentErr(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{AppID: 5, AppKey: pemKey, Fork: "tj/none"}), "token_refused") // not installed
	assertAgentErr(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{Token: direct, AppID: 5, AppKey: pemKey}), "invalid")
	require.NoError(t, SetRepoUpstreamAuth(f.ctx, repo, UpstreamAuth{AppID: 5, AppKey: pemKey, Fork: "tj/app"}), "pushes to the fork, opens pull requests upstream")
	up, _, err = GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.Equal(t, "app", up.Kind)
	assert.Equal(t, "anorak-sender", up.TokenLogin)
	assert.Equal(t, int64(5), up.AppID)
	row, _, err = anorak_model.GetAgentUpstream(f.ctx, repo.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(77), row.InstallationID)
	assert.Empty(t, row.TokenEnc, "the classic token is gone")
	plain, err = secret.DecryptSecret(setting.SecretKey, row.AppKeyEnc)
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(pemKey), plain)

	require.NoError(t, set(direct, ""), "back to a token")
	row, _, err = anorak_model.GetAgentUpstream(f.ctx, repo.ID)
	require.NoError(t, err)
	assert.Equal(t, "fine_grained", row.Kind)
	assert.Empty(t, row.AppKeyEnc)
	assert.Zero(t, row.AppID)
	assert.Zero(t, row.InstallationID)

	require.NoError(t, RemoveRepoUpstreamAuth(f.ctx, repo))
	up, _, err = GetRepoUpstream(f.ctx, repo)
	require.NoError(t, err)
	assert.Empty(t, up.Kind)

	for _, original := range []string{"https://github.com/acme/app/", "https://GitHub.com/acme/app.git/"} {
		repo.OriginalURL = original
		owner, name, ok := upstreamOf(repo)
		assert.True(t, ok, original)
		assert.Equal(t, "acme/app", owner+"/"+name)
	}
	for _, original := range []string{"http://github.com/acme/app", "https://www.github.com/acme/app", "https://github.com:8443/acme/app", "https://evil.example/acme/app", "https://user:pw@github.com/acme/app", "https://github.com/acme/app/extra", "https://github.com/../x"} {
		repo.OriginalURL = original
		_, _, ok := upstreamOf(repo)
		assert.False(t, ok, original)
	}
}
