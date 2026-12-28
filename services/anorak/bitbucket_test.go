// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBitbucket is Bitbucket's API on loopback, which the test lets the migration lists reach.
func fakeBitbucket(t *testing.T, handler http.HandlerFunc) {
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	t.Cleanup(test.MockVariableValue(&setting.Migrations.AllowedHostList, "loopback"))
	t.Cleanup(test.MockVariableValue(&setting.Migrations.SkipTLSVerify, true))
	t.Cleanup(MockBitbucketAPI(srv.URL + "/2.0"))
}

// TestBitbucketSignIn: a person signs in to Bitbucket with an API token, which goes only as a bearer header, is checked
// first, and what it can't do is said, not refused; Bitbucket's own words and the token never show in an error.
func TestBitbucketSignIn(t *testing.T) {
	f := newAgentsFixture(t)
	key := func(s string) string { return "ATATT" + s + strings.Repeat("x", 20) }
	full, noWorkspaces, noUser, echo, escaped := key("full"), key("nows"), key("nouser"), key("echo"), key("esc")
	away, notJSON, nick, encoded, hidden := key("away"), key("html"), key("nick"), key("b64"), key("hide")
	access := "ATCTT" + strings.Repeat("y", 20)
	var elsewhere string
	fakeBitbucket(t, func(w http.ResponseWriter, r *http.Request) {
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch {
		case strings.Contains(r.URL.String(), "ATATT"):
			w.WriteHeader(http.StatusTeapot) // the token never goes in the address
		case token == echo:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type": "error", "error": {"message": "` + echo + ` is odd"}}`))
		case token == escaped:
			_, _ = w.Write([]byte(`{"username": "A` + escaped[1:] + `"}`))
		case token == encoded:
			_, _ = w.Write([]byte(`{"username": "` + base64.RawURLEncoding.EncodeToString([]byte(encoded)) + `"}`))
		case token == hidden:
			_, _ = w.Write([]byte(`{"username": "tj", "links": {"x": "\u0041` + hidden[1:] + `"}}`))
		case token == away:
			http.Redirect(w, r, elsewhere+"/2.0/user", http.StatusFound)
		case token == notJSON:
			_, _ = w.Write([]byte(`<html>hello</html>`))
		case token == noUser && r.URL.Path == "/2.0/user":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"type": "error", "error": {"message": "Your credentials lack one or more required privilege scopes."}}`))
		case !strings.HasPrefix(token, "ATATT"):
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/2.0/user" && token == nick:
			_, _ = w.Write([]byte(`{"nickname": "TJ Pearson", "account_id": "557058:x"}`))
		case r.URL.Path == "/2.0/user":
			_, _ = w.Write([]byte(`{"username": "tj", "nickname": "TJ"}`))
		case r.URL.Path == "/2.0/user/workspaces" && token == noWorkspaces:
			w.WriteHeader(http.StatusForbidden)
		case r.URL.Path == "/2.0/user/workspaces":
			_, _ = w.Write([]byte(`{"values": [{"workspace": {"slug": "tj"}}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	bb := func() *GitHost {
		h, err := GetGitHost(f.ctx, f.user, GitHostBitbucket, "")
		require.NoError(t, err)
		return h
	}

	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", full))
	h := bb()
	assert.Equal(t, []any{true, "api_token", "tj", "xxxx", []string{MissingBitbucketUnknown}, "bitbucket.org"}, []any{h.SignedIn, h.Kind, h.Login, h.TokenHint, h.Missing, h.Address})
	assert.Equal(t, "https://id.atlassian.com/manage-profile/security/api-tokens", h.TokenLink())
	row, _, err := anorak_model.GetGitHostSignIn(f.ctx, f.user.ID, GitHostBitbucket, "")
	require.NoError(t, err)
	assert.NotContains(t, row.TokenEnc, full, "kept encrypted")

	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", noWorkspaces))
	assert.Equal(t, []string{MissingBitbucketWorkspaces, MissingBitbucketUnknown}, bb().Missing, "said, not refused")
	require.NoError(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", nick))
	assert.Equal(t, "TJ Pearson", bb().Login, "without a username the nickname names it")

	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("a redirect reached another host: %s", r.URL)
	}))
	defer other.Close()
	elsewhere = other.URL
	for token, code := range map[string]string{
		echo: "upstream_failed", escaped: "upstream_failed", encoded: "upstream_failed", hidden: "upstream_failed", away: "upstream_failed", notJSON: "upstream_failed", noUser: "token_refused", access: "token_refused",
	} {
		err = SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", token)
		assertAgentErr(t, err, code)
		assert.NotContains(t, err.Error(), token, "the token never shows")
		assert.NotContains(t, err.Error(), "odd", "Bitbucket's own words never pass through")
	}
	assert.Contains(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", access).Error(), "API token from your Atlassian account")
	assertAgentErr(t, SetGitHostSignIn(f.ctx, f.user, GitHostBitbucket, "", "short"), "token_refused")
	assert.Equal(t, "TJ Pearson", bb().Login, "a refused token keeps the sign-in before it")

	t.Run("Bitbucket the lists stop allowing", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Migrations.AllowedHostList, "")()
		assertAgentErr(t, CheckGitHostSignIn(f.ctx, f.user, GitHostBitbucket, ""), "not_allowed")
	})
	require.NoError(t, RemoveGitHostSignIn(f.ctx, f.user, GitHostBitbucket, ""))
	assert.False(t, bb().SignedIn)
}

func TestBitbucketRefusal(t *testing.T) {
	assert.Equal(t, "a repository with that name is already there", bitbucketRefusal([]byte(`{"type":"error","error":{"message":"Repository with this Slug and Owner already exists."}}`), 400))
	assert.Equal(t, "Bitbucket answered 400", bitbucketRefusal([]byte(`{"type":"error","error":{"message":"something else entirely"}}`), 400))
	assert.Equal(t, "Bitbucket answered 400", bitbucketRefusal([]byte(`not json`), 400))
}

func TestBitbucketNextPage(t *testing.T) {
	defer MockBitbucketAPI("https://api.bitbucket.org/2.0")()
	next, ok := bitbucketNextPage("https://api.bitbucket.org/2.0/user/workspaces?page=2&pagelen=100")
	assert.True(t, ok)
	assert.Equal(t, "/user/workspaces?page=2&pagelen=100", next)
	for _, bad := range []string{
		"https://api.bitbucket.org/2.0.evil.example/x", "https://api.bitbucket.org.evil.example/2.0/x", "http://api.bitbucket.org/2.0/x",
		"https://me:pw@api.bitbucket.org/2.0/x", "https://api.bitbucket.org:8443/2.0/x", "https://api.bitbucket.org/2.0/x#y",
		"https://api.bitbucket.org/1.0/x", "https://api.bitbucket.org/2.0/../1.0/x", "/2.0/x", "https://evil.example/?u=https://api.bitbucket.org/2.0/",
	} {
		_, ok := bitbucketNextPage(bad)
		assert.False(t, ok, bad)
	}
	token := "ATATT" + strings.Repeat("k", 20)
	var encoded strings.Builder
	for _, c := range []byte(token) {
		fmt.Fprintf(&encoded, "%%%02X", c)
	}
	assert.False(t, bitbucketLinkEchoes("https://api.bitbucket.org/2.0/user/workspaces?page=2", token))
	assert.True(t, bitbucketLinkEchoes("https://api.bitbucket.org/2.0/user/workspaces?page=2&t="+encoded.String(), token), "the token percent-encoded")
	assert.True(t, bitbucketLinkEchoes("https://api.bitbucket.org/2.0/x?page=%zz", token), "a link that doesn't decode")
	twice := strings.ReplaceAll(encoded.String(), "%", "%25")
	assert.True(t, bitbucketLinkEchoes("https://api.bitbucket.org/2.0/user/workspaces?t="+twice, token), "encoded twice")
	assert.True(t, bitbucketLinkEchoes("https://api.bitbucket.org/2.0/x?t=%"+strings.Repeat("25", 8)+"41", token), "still encoded past the bound")
}

// TestBitbucketListCutShort: a list longer than Anorak reads leaves push access unknown, not refused.
func TestBitbucketListCutShort(t *testing.T) {
	pages := 0
	fakeBitbucket(t, func(w http.ResponseWriter, r *http.Request) {
		pages++
		_, _ = w.Write([]byte(`{"values": [], "next": "` + bitbucketAPI + `/user/workspaces/acme/permissions/repositories?page=` + strconv.Itoa(pages+1) + `"}`))
	})
	h := &bitbucketHost{c: bitbucketClient{token: "ATATT" + strings.Repeat("z", 20)}}
	can, unknown, err := h.canPush(t.Context(), "acme", "{10000000-0000-4000-8000-000000000001}")
	require.NoError(t, err)
	assert.Equal(t, []any{true, true, bitbucketPages}, []any{can, unknown, pages})
}
