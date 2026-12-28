// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeGitLab is a self-hosted GitLab on loopback, which the test lets the migration lists reach.
func fakeGitLab(t *testing.T, handler http.HandlerFunc) string {
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&setting.Migrations.AllowedHostList, "loopback"))
	t.Cleanup(test.MockVariableValue(&setting.Migrations.SkipTLSVerify, true))
	return srv.URL
}

func TestGitLabBaseURL(t *testing.T) {
	for raw, want := range map[string]string{
		"https://Git.Example.com/":           "https://git.example.com",
		"https://git.example.com:443/gl/":    "https://git.example.com/gl",
		"https://git.example.com:8443":       "https://git.example.com:8443",
		"https://git.example.com/api/v4":     "https://git.example.com",
		"https://GitLab.com":                 "",
		"https://www.gitlab.com/":            "",
		"http://git.example.com":             "invalid",
		"git.example.com":                    "invalid",
		"file:///srv/git":                    "invalid",
		"/srv/git":                           "invalid",
		"https://me:pw@git.example.com":      "invalid",
		"https://git.example.com/?x=1":       "invalid",
		"https://git.example.com/#top":       "invalid",
		"https://git.example.com/a/../b":     "invalid",
		"https://git.example.com/" + "a b":   "invalid",
		"ssh://git@git.example.com/group/me": "invalid",
	} {
		got, err := normalizeGitLabBaseURL(raw)
		if want == "invalid" {
			assertAgentErr(t, err, "invalid")
			continue
		}
		require.NoError(t, err, raw)
		assert.Equal(t, want, got, raw)
	}
	t.Run("plain http when the admin allows it", func(t *testing.T) {
		defer test.MockVariableValue(&setting.AnorakAgents.GitHostsAllowHTTP, true)()
		got, err := normalizeGitLabBaseURL("http://Git.Example.com:80/gl/")
		require.NoError(t, err)
		assert.Equal(t, "http://git.example.com/gl", got)
	})
	t.Run("the server's own network", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "")()
		_, err := gitlabBaseURL("https://127.0.0.1:8443", nil)
		assertAgentErr(t, err, "not_allowed")
	})
}

// TestGitLabSignIn: a person signs in to a self-hosted GitLab by its address; the token goes only there, as a header,
// is checked first, and what it can't do is said, not refused; it never shows in an error.
func TestGitLabSignIn(t *testing.T) {
	f := newAgentsFixture(t)
	const full, writeOnly, readOnly, old, echo = "glpat-full1234", "glpat-write567", "glpat-read8901", "glpat-old23456", "glpat-echo0000"
	const repoOnly, away, notJSON, mirror, hop = "glpat-repo2345", "glpat-away6789", "glpat-html0123", "glpat-mirror11", "glpat-hop22222"
	const escaped = "glpat-escape33"
	var elsewhere, base string
	base = fakeGitLab(t, func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("PRIVATE-TOKEN")
		switch {
		case strings.Contains(r.URL.String(), "glpat"):
			w.WriteHeader(http.StatusTeapot) // the token never goes in the address
		case token == echo:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"message": {"token": ["` + echo + ` is odd"]}}`))
		case token == away:
			http.Redirect(w, r, elsewhere+"/api/v4/user", http.StatusFound)
		case token == hop:
			http.Redirect(w, r, base+"/api/v4/user?t="+hop, http.StatusFound)
		case token == mirror:
			_, _ = w.Write([]byte(`{"username": "` + mirror + `"}`))
		case token == escaped:
			_, _ = w.Write([]byte(`{"username": "\u0067` + escaped[1:] + `"}`))
		case token == notJSON:
			_, _ = w.Write([]byte(`<html>` + notJSON + `</html>`))
		case token == repoOnly && r.URL.Path == "/api/v4/user":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error": "insufficient_scope", "error_description": "needs read_user"}`))
		case !strings.HasPrefix(token, "glpat-"):
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/api/v4/user":
			_, _ = w.Write([]byte(`{"username": "tj"}`))
		case r.URL.Path == "/api/v4/personal_access_tokens/self" && token == old:
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/api/v4/personal_access_tokens/self" && token == readOnly+"x":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error": "insufficient_scope"}`))
		case r.URL.Path == "/api/v4/personal_access_tokens/self":
			scopes := map[string]string{full: `["api", "write_repository"]`, writeOnly: `["write_repository", "read_api"]`, readOnly: `["read_api"]`}[token]
			_, _ = w.Write([]byte(`{"scopes": ` + scopes + `, "expires_at": "2030-01-02"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	self := func() *GitHost {
		h, err := GetGitHost(f.ctx, f.user, GitHostGitLab, base)
		require.NoError(t, err)
		return h
	}

	_, err := GetGitHost(f.ctx, f.user, GitHostGitLab, base)
	assertAgentErr(t, err, "not_found")
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base+"/", full))
	h := self()
	assert.Equal(t, []any{true, "personal", "tj", "1234", []string{}, strings.TrimPrefix(base, "https://")}, []any{h.SignedIn, h.Kind, h.Login, h.TokenHint, h.Missing, h.Address})
	assert.Equal(t, "2030-01-02", h.ExpiresAt.AsTime().UTC().Format("2006-01-02"))
	row, _, err := anorak_model.GetGitHostSignIn(f.ctx, f.user.ID, GitHostGitLab, base)
	require.NoError(t, err)
	assert.NotContains(t, row.TokenEnc, full)
	hosts, err := ListGitHosts(f.ctx, f.user)
	require.NoError(t, err)
	require.Len(t, hosts, 4)
	assert.Equal(t, []any{"gitlab", "", false, "gitlab", base, "bitbucket"}, []any{hosts[1].Host, hosts[1].BaseURL, hosts[1].SignedIn, hosts[2].Host, hosts[2].BaseURL, hosts[3].Host}, "gitlab.com, then each self-hosted one")

	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, writeOnly))
	assert.Equal(t, []string{MissingGitLabAPI}, self().Missing, "said, not refused")
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, readOnly))
	assert.Equal(t, []string{MissingGitLabAPI, MissingGitLabWrite}, self().Missing)
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, old))
	assert.Equal(t, []string{MissingGitLabUnknown}, self().Missing, "a GitLab before 15.5 doesn't say")

	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, readOnly+"x"))
	assert.Equal(t, []string{MissingGitLabUnknown}, self().Missing, "a scope that can't read the token itself")

	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a redirect reached another host: %s", r.URL)
	}))
	defer other.Close()
	elsewhere = other.URL
	for token, code := range map[string]string{
		echo: "upstream_failed", repoOnly: "token_refused", away: "upstream_unreachable", hop: "upstream_failed", notJSON: "upstream_failed", mirror: "upstream_failed", escaped: "upstream_failed",
	} {
		err = SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, token)
		assertAgentErr(t, err, code)
		assert.NotContains(t, err.Error(), token, "GitLab's own words never pass through")
	}
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base, "nope-12345"), "token_refused")
	err = SetGitHostSignIn(f.ctx, f.user, GitHostGitLab, base+"/"+full, full)
	assertAgentErr(t, err, "invalid")
	assert.NotContains(t, err.Error(), full, "an address that holds the token goes nowhere")
	assert.Equal(t, "personal", self().Kind, "a refused token keeps the sign-in before it")

	t.Run("a GitLab the lists stop allowing", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "")()
		assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostGitLab, base), "not_allowed")
		require.NoError(t, RemoveGitHostSignIn(f.ctx, f.user, GitHostGitLab, base), "it can still be forgotten")
	})
	_, err = GetGitHost(f.ctx, f.user, GitHostGitLab, base)
	assertAgentErr(t, err, "not_found")

	t.Run("an http GitLab after the admin turns http off", func(t *testing.T) {
		const plain = "http://127.0.0.1:1"
		require.NoError(t, anorak_model.SaveGitHostSignIn(f.ctx, &anorak_model.GitHostSignIn{UserID: f.user.ID, Host: GitHostGitLab, BaseURL: plain, Kind: gitlabPersonal, Login: "tj"}))
		require.NoError(t, RemoveGitHostSignIn(f.ctx, f.user, GitHostGitLab, plain), "it can still be forgotten")
		_, has, err := anorak_model.GetGitHostSignIn(f.ctx, f.user.ID, GitHostGitLab, plain)
		require.NoError(t, err)
		assert.False(t, has)
	})
}
