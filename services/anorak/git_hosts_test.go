// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestGitHostSignIn: a person keeps one GitHub sign-in on their account, checked with GitHub and encrypted; what a token
// can't do is said, not refused; a Check that GitHub refuses is kept for the page, an outage changes nothing; a
// token GitHub echoes back never shows.
func TestGitHostSignIn(t *testing.T) {
	f := newAgentsFixture(t)
	const full, public, fine, echo = "ghp_full1234", "ghp_public56", "github_pat_fine789", "ghp_echo0000"
	var revoked, limited atomic.Bool
	var during atomic.Pointer[func()] // runs while GitHub is being asked
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fn := during.Swap(nil); fn != nil {
			(*fn)()
		}
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case limited.Load():
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case revoked.Load() || !strings.HasPrefix(token, "ghp_") && token != fine:
			w.WriteHeader(http.StatusUnauthorized)
			return
		case token == echo:
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message": "bad credentials ` + echo + `"}`))
			return
		case token == full:
			w.Header().Set("X-OAuth-Scopes", "repo, workflow, read:org")
			w.Header().Set("github-authentication-token-expiration", "2030-01-02 03:04:05 UTC")
		case token == public:
			w.Header().Set("X-OAuth-Scopes", "public_repo")
		case token != fine:
			w.Header().Set("X-OAuth-Scopes", "")
		}
		_, _ = w.Write([]byte(`{"login": "tj"}`))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&githubAPI, srv.URL))

	hosts, err := ListGitHosts(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, hosts, 3)
	assert.Equal(t, []any{"github", true, false}, []any{hosts[0].Host, hosts[0].Available, hosts[0].SignedIn})
	assert.Equal(t, []any{"gitlab", true, "bitbucket", true}, []any{hosts[1].Host, hosts[1].Available, hosts[2].Host, hosts[2].Available})
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "https://bitbucket.example.com", "ATATT-x12345678"), "invalid")
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "https://git.example.com", full), "invalid")
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, "nope", "", full), "not_found")
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", "gho_oauth1234"), "token_refused")

	gh := func() *GitHost {
		h, err := GetGitHost(f.ctx, f.user, GitHostGitHub, "")
		require.NoError(t, err)
		return h
	}
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", full))
	h := gh()
	assert.Equal(t, []any{true, "classic", "tj", "1234", []string{}}, []any{h.SignedIn, h.Kind, h.Login, h.TokenHint, h.Missing})
	assert.Equal(t, "2030-01-02T03:04:05Z", h.ExpiresAt.AsTime().UTC().Format("2006-01-02T15:04:05Z"))
	row, has, err := anorak_model.GetGitHostSignIn(f.ctx, f.user.ID, GitHostGitHub, "")
	require.NoError(t, err)
	require.True(t, has)
	assert.NotContains(t, row.TokenEnc, full, "kept encrypted")

	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", public))
	assert.Equal(t, []string{MissingPrivate, MissingWorkflow}, gh().Missing, "said, not refused; replaces the one before")
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", "ghp_noscopes1"))
	assert.Equal(t, []string{MissingPush, MissingWorkflow}, gh().Missing)
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", fine))
	assert.Equal(t, []any{"fine_grained", []string{MissingUnknownPerms}}, []any{gh().Kind, gh().Missing})
	list, err := anorak_model.ListGitHostSignIns(f.ctx, f.user.ID)
	require.NoError(t, err)
	assert.Len(t, list, 1)

	err = SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", echo)
	assertAgentErr(t, err, "upstream_refused")
	assert.NotContains(t, err.Error(), echo, "a token GitHub echoes back is redacted")
	assert.Equal(t, "fine_grained", gh().Kind, "a refused token keeps the sign-in before it")

	limited.Store(true)
	assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""), "rate_limited")
	assert.Empty(t, gh().CheckError, "a rate limit isn't the token's fault")
	limited.Store(false)
	revoked.Store(true)
	assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""), "token_refused")
	assert.Equal(t, []any{true, "GitHub refused the token"}, []any{gh().SignedIn, gh().CheckError}, "kept, with the reason")
	revoked.Store(false)
	require.NoError(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""))
	assert.Empty(t, gh().CheckError)
	resignIn := func() { assert.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitHub, "", full)) }
	during.Store(&resignIn)
	assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""), "changed")
	assert.Equal(t, []any{"classic", 0}, []any{gh().Kind, len(gh().Missing)}, "a check never lands on the token that replaced the one it checked")

	require.NoError(t, RemoveGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""))
	assert.False(t, gh().SignedIn)
	assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitHub, ""), "not_found")
}
