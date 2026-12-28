// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakGitHosts: Settings → Git hosts lists GitHub, GitLab and Bitbucket, and the same is at /api/v1/user/git-hosts,
// where each can be signed in to and a token the host can't take is refused before anything is kept; a self-hosted
// GitLab is added by its address and is its own entry.
func TestAnorakGitHosts(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	session := loginUser(t, "user2")

	doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/git-hosts"), http.StatusOK).Body)
	assert.Equal(t, 3, doc.Find(".item[id^=git-host-]").Length())
	assert.Equal(t, 1, doc.Find("#git-host-github input[name=token]").Length(), "GitHub can be signed in to")
	assert.Equal(t, 1, doc.Find("#git-host-gitlab input[name=token]").Length(), "GitLab can be signed in to")
	assert.Equal(t, 1, doc.Find("#git-host-bitbucket input[name=token]").Length(), "Bitbucket can be signed in to")
	assert.Equal(t, 1, doc.Find(`#git-host-bitbucket a[href="https://id.atlassian.com/manage-profile/security/api-tokens"]`).Length())
	assert.Equal(t, 1, doc.Find(`.settings-nav a[href$="/user/settings/git-hosts"].active`).Length())

	token := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeWriteUser)
	hosts := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/git-hosts").AddTokenAuth(token), http.StatusOK), []api.GitHost{})
	require.Len(t, hosts, 3)
	assert.Equal(t, []any{"github", true, false}, []any{hosts[0].Host, hosts[0].Available, hosts[0].SignedIn})
	assert.Equal(t, []any{"gitlab", true, "gitlab.com", "bitbucket", true}, []any{hosts[1].Host, hosts[1].Available, hosts[1].Address, hosts[2].Host, hosts[2].Available})

	signIn := func(host, tok string, status int) api.AgentError {
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/git-hosts", api.GitHostSignInOption{Host: host, Token: tok}).AddTokenAuth(token), status)
		return DecodeJSON(t, resp, api.AgentError{})
	}
	assert.Equal(t, "not_found", signIn("nope", "x", http.StatusNotFound).Error)
	assert.Equal(t, "token_refused", signIn("github", "not a token", http.StatusUnprocessableEntity).Error, "refused before GitHub is asked")
	MakeRequest(t, NewRequest(t, "POST", "/api/v1/user/git-hosts/github/check").AddTokenAuth(token), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/git-hosts/github").AddTokenAuth(token), http.StatusNoContent)

	readOnly := getTokenForLoggedInUser(t, session, auth_model.AccessTokenScopeReadUser)
	MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/git-hosts").AddTokenAuth(readOnly), http.StatusOK)
	MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/git-hosts/github").AddTokenAuth(readOnly), http.StatusForbidden)

	t.Run("a self-hosted GitLab", func(t *testing.T) {
		const glKey = "glpat-selfhosted1"
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("PRIVATE-TOKEN") != glKey:
				w.WriteHeader(http.StatusUnauthorized)
			case r.URL.Path == "/api/v4/user":
				_, _ = w.Write([]byte(`{"username": "user2-gl"}`))
			default:
				_, _ = w.Write([]byte(`{"scopes": ["api", "write_repository"]}`))
			}
		}))
		defer srv.Close()
		defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "loopback")()
		defer test.MockVariableValue(&setting.Migrations.SkipTLSVerify, true)()
		base := srv.URL

		doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/git-hosts?gitlab="+url.QueryEscape(base+"/")), http.StatusOK).Body)
		form := doc.Find(`.item[id^=git-host-gitlab-] form[action$="/git-hosts/gitlab"]`)
		require.Equal(t, 1, form.Length(), "Add shows the address's sign-in")
		assert.Equal(t, base, form.Find("input[name=base_url]").AttrOr("value", ""))
		assert.True(t, strings.HasPrefix(doc.Find(`.item[id^=git-host-gitlab-] a[href*="personal_access_tokens"]`).AttrOr("href", ""), base+"/-/user_settings/"), "its new-token page is on that GitLab")
		doc = NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/git-hosts?gitlab="+url.QueryEscape("http://"+strings.TrimPrefix(base, "https://"))), http.StatusOK).Body)
		assert.Zero(t, doc.Find(`.item[id^=git-host-gitlab-]`).Length(), "plain http isn't taken")
		assert.Contains(t, doc.Find("#git-host-add-gitlab .tw-text-red").Text(), "https://")

		refused := session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/git-hosts/gitlab", map[string]string{"base_url": base, "token": "nope-12345"}), http.StatusOK)
		assert.Contains(t, refused.Body.String(), "?gitlab="+url.QueryEscape(base), "a refused first sign-in keeps the address")
		refused = session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/git-hosts/gitlab", map[string]string{"base_url": "https://glpat-inaddress@git.example.com", "token": glKey}), http.StatusOK)
		assert.NotContains(t, refused.Body.String(), "inaddress", "an address Anorak refuses never goes in the page's")
		refused = session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/git-hosts/gitlab", map[string]string{"base_url": base + "/glpat-inpath1234", "token": "glpat-inpath1234"}), http.StatusOK)
		assert.NotContains(t, refused.Body.String(), "inpath", "nor one that holds the token")
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/git-hosts/gitlab", map[string]string{"base_url": base, "token": glKey}), http.StatusOK)
		doc = NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/git-hosts"), http.StatusOK).Body)
		assert.Contains(t, doc.Find(`.item[id^=git-host-gitlab-]`).Text(), "user2-gl", "kept, as its own entry")

		hosts := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/git-hosts").AddTokenAuth(token), http.StatusOK), []api.GitHost{})
		require.Len(t, hosts, 4)
		assert.Equal(t, []any{"gitlab", base, true, "user2-gl"}, []any{hosts[2].Host, hosts[2].BaseURL, hosts[2].SignedIn, hosts[2].Login})
		q := "?base_url=" + url.QueryEscape(base)
		h := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/user/git-hosts/gitlab/check"+q).AddTokenAuth(token), http.StatusOK), api.GitHost{})
		assert.Equal(t, base, h.BaseURL)
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/git-hosts", api.GitHostSignInOption{Host: "github", BaseURL: base, Token: "ghp_x1234567"}).AddTokenAuth(token), http.StatusUnprocessableEntity)
		assert.Equal(t, "invalid", DecodeJSON(t, resp, api.AgentError{}).Error, "only GitLab takes an address")
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/git-hosts/gitlab"+q).AddTokenAuth(token), http.StatusNoContent)
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/git-hosts/gitlab"+q).AddTokenAuth(token), http.StatusNotFound)
	})

	t.Run("Bitbucket", func(t *testing.T) {
		bbKey := "ATATT" + strings.Repeat("b", 24)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Header.Get("Authorization") != "Bearer "+bbKey:
				w.WriteHeader(http.StatusUnauthorized)
			case r.URL.Path == "/2.0/user":
				_, _ = w.Write([]byte(`{"username": "user2-bb"}`))
			default:
				_, _ = w.Write([]byte(`{"values": []}`))
			}
		}))
		defer srv.Close()
		defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "loopback")()
		defer test.MockVariableValue(&setting.Migrations.SkipTLSVerify, true)()
		defer anorak_service.MockBitbucketAPI(srv.URL + "/2.0")()

		assert.Equal(t, "token_refused", signIn("bitbucket", "ATATT-nope-12345", http.StatusUnprocessableEntity).Error)
		resp := MakeRequest(t, NewRequestWithJSON(t, "POST", "/api/v1/user/git-hosts", api.GitHostSignInOption{Host: "bitbucket", BaseURL: "https://bitbucket.example.com", Token: bbKey}).AddTokenAuth(token), http.StatusUnprocessableEntity)
		assert.Equal(t, "invalid", DecodeJSON(t, resp, api.AgentError{}).Error, "only GitLab takes an address")
		session.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/git-hosts/bitbucket", map[string]string{"token": bbKey}), http.StatusOK)
		doc := NewHTMLParser(t, session.MakeRequest(t, NewRequest(t, "GET", "/user/settings/git-hosts"), http.StatusOK).Body)
		assert.Contains(t, doc.Find("#git-host-bitbucket").Text(), "user2-bb")
		h := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", "/api/v1/user/git-hosts/bitbucket/check").AddTokenAuth(token), http.StatusOK), api.GitHost{})
		assert.Equal(t, []any{true, "api_token", "user2-bb", []string{"bitbucket_unknown"}}, []any{h.SignedIn, h.Kind, h.Login, h.Missing})
		MakeRequest(t, NewRequest(t, "DELETE", "/api/v1/user/git-hosts/bitbucket").AddTokenAuth(token), http.StatusNoContent)
	})
}
