// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"strings"
	"testing"

	auth_model "gitea.dev/models/auth"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakDriveDAV: the WebDAV mount signs in with Basic only, as git over HTTP does, refuses writes a browser marks as
// cross-site, and writes through the Drive's store.
func TestAnorakDriveDAV(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	dav := func(method, path, body string, hdr ...string) *RequestWrapper {
		req := NewRequestWithBody(t, method, path, strings.NewReader(body))
		for i := 0; i+1 < len(hdr); i += 2 {
			req.SetHeader(hdr[i], hdr[i+1])
		}
		return req
	}
	doer := func(path string) int64 {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
		doc, err := anorak_service.GetDocByPath(t.Context(), anorak_service.RepoDrive(repo), docs.KindDoc, 0, path)
		require.NoError(t, err)
		revs, err := anorak_service.ListDocRevisions(t.Context(), doc)
		require.NoError(t, err)
		require.Len(t, revs, 1)
		return revs[0].DoerID
	}

	resp := MakeRequest(t, dav("PROPFIND", "/-/drive/", "", "Depth", "1").AddBasicAuth("user2"), 207)
	assert.Contains(t, resp.Body.String(), "/-/drive/user2/")
	opts := MakeRequest(t, dav("OPTIONS", "/", ""), http.StatusOK)
	assert.Equal(t, "1, 2", opts.Header().Get("DAV"))
	MakeRequest(t, dav("PROPFIND", "/-/", "", "Depth", "1"), 207)

	alice, bob := loginUser(t, "user2"), loginUser(t, "user4")
	mountAddress := func(sess *TestSession, link string) string {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body).Find("#docs-mount-drive").AttrOr("value", "")
	}
	assert.Equal(t, setting.AppURL+"-/drive/user2/repo1/", mountAddress(alice, "/user2/repo1/drive"))
	assert.Equal(t, setting.AppURL+"-/drive/My%20Drive/", mountAddress(alice, "/user/settings/drive"))
	assert.Empty(t, mountAddress(emptyTestSession(t), "/user2/repo1/drive"), "signed out")
	resp = alice.MakeRequest(t, dav("PROPFIND", "/-/drive/", "", "Depth", "0"), http.StatusUnauthorized)
	assert.Contains(t, resp.Header().Get("WWW-Authenticate"), "Basic")
	alice.MakeRequest(t, dav("PROPFIND", "/-/drive/", "", "Depth", "0").AddBasicAuth("user2", "wrong"), http.StatusUnauthorized)
	MakeRequest(t, dav("PROPFIND", "/-/drive/", "", "Depth", "0").AddBasicAuth("user24"), http.StatusUnauthorized) // 2FA needs a token
	bob.MakeRequest(t, dav("PUT", "/-/drive/user2/repo1/both.txt", "both").AddBasicAuth("user2"), http.StatusCreated)
	assert.EqualValues(t, 2, doer("both.txt"), "the Basic credential is the one used, not the cookie")

	readToken := getTokenForLoggedInUser(t, alice, auth_model.AccessTokenScopeReadRepository)
	writeToken := getTokenForLoggedInUser(t, alice, auth_model.AccessTokenScopeWriteRepository)
	MakeRequest(t, dav("PUT", "/-/drive/user2/repo1/token.txt", "t").AddBasicAuth("user2", readToken), http.StatusForbidden)
	MakeRequest(t, dav("PUT", "/-/drive/user2/repo1/token.txt", "t", "Sec-Fetch-Site", "cross-site").AddBasicAuth("user2", writeToken), http.StatusForbidden)
	MakeRequest(t, dav("PUT", "/-/drive/user2/repo1/token.txt", "t", "Origin", "https://elsewhere.example").AddBasicAuth("user2", writeToken), http.StatusForbidden)
	MakeRequest(t, dav("PUT", "/-/drive/user2/repo1/token.txt", "<script>alert(1)</script>").AddBasicAuth("user2", writeToken), http.StatusCreated)
	assert.EqualValues(t, 2, doer("token.txt"))
	alice.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/token.txt"), http.StatusOK)

	got := MakeRequest(t, dav("GET", "/-/drive/user2/repo1/token.txt", "").AddBasicAuth("user2", readToken), http.StatusOK)
	assert.Contains(t, got.Header().Get("Content-Disposition"), "attachment")
	assert.Equal(t, "sandbox; default-src 'none'", got.Header().Get("Content-Security-Policy"))
	assert.Equal(t, "application/octet-stream", got.Header().Get("Content-Type"))
	MakeRequest(t, dav("POST", "/-/drive/user2/repo1/token.txt", "x").AddBasicAuth("user2"), http.StatusMethodNotAllowed)

	defer test.MockVariableValue(&setting.AnorakDocs.WebDAV, false)()
	MakeRequest(t, dav("PROPFIND", "/-/drive/", "", "Depth", "1").AddBasicAuth("user2"), http.StatusNotFound)
	assert.Empty(t, mountAddress(alice, "/user2/repo1/drive"))
}
