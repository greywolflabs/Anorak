// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// previewOrigin is a preview's address: a name under PREVIEW_DOMAIN, set for the rest of the test.
func previewOrigin(t *testing.T) string {
	if setting.AnorakAgents.PreviewDomain != "preview.test" {
		t.Cleanup(test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.test"))
	}
	return "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.test"
}

// TestAnorakOriginGateWalk sends every route with an unsafe method a request from a preview's page and one another
// site started, each carrying the session cookie, through the server's real routes: the gate refuses them all.
func TestAnorakOriginGateWalk(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	session := loginUser(t, "user2")
	param := regexp.MustCompile(`\{[^/]*\}|\*`)
	walked := 0
	require.NoError(t, testWebRoutes.Walk(func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions || strings.Contains(route, "/api/internal") {
			return nil
		}
		walked++
		path := param.ReplaceAllString(route, "x1")
		session.MakeRequest(t, NewRequest(t, method, path).SetHeader("Origin", previewOrigin(t)), http.StatusForbidden)
		session.MakeRequest(t, NewRequest(t, method, path).SetHeader("Sec-Fetch-Site", "same-site"), http.StatusForbidden)
		return nil
	}))
	assert.Greater(t, walked, 500, "the walk reaches the mounted routes")
}

func TestAnorakOriginGate(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	session := loginUser(t, "user2")
	starred := func() bool {
		has, err := db.GetEngine(t.Context()).Exist(&repo_model.Star{UID: 2, RepoID: 1})
		require.NoError(t, err)
		return has
	}
	require.False(t, starred())
	star := func() *RequestWrapper { return NewRequest(t, http.MethodPost, "/user2/repo1/action/star") }

	t.Run("a preview's page changes nothing", func(t *testing.T) {
		session.MakeRequest(t, star().SetHeader("Origin", previewOrigin(t)).SetHeader("Sec-Fetch-Site", "same-origin"), http.StatusForbidden)
		session.MakeRequest(t, star().SetHeader("Origin", previewOrigin(t)), http.StatusForbidden)
		session.MakeRequest(t, star().SetHeader("Sec-Fetch-Site", "same-site"), http.StatusForbidden)
		session.MakeRequest(t, star().SetHeader("Origin", "null"), http.StatusForbidden)
		assert.False(t, starred())
	})

	t.Run("a token from a preview's page too", func(t *testing.T) {
		token := getTokenForLoggedInUser(t, session, "write:user")
		MakeRequest(t, NewRequest(t, http.MethodPut, "/api/v1/user/starred/user2/repo1").AddTokenAuth(token).SetHeader("Origin", previewOrigin(t)), http.StatusForbidden)
		assert.False(t, starred())
	})

	t.Run("the API takes no session cookie", func(t *testing.T) {
		session.MakeRequest(t, NewRequest(t, http.MethodPut, "/api/v1/user/starred/user2/repo1"), http.StatusUnauthorized)
	})

	t.Run("sockets", func(t *testing.T) {
		upgrade := func(path string) *RequestWrapper {
			return NewRequest(t, http.MethodGet, path).SetHeader("Upgrade", "websocket").SetHeader("Connection", "Upgrade")
		}
		for _, path := range []string{"/-/ws", "/user2/repo1/agents/1/live", "/user2/repo1/agents/terminal"} {
			MakeRequest(t, upgrade(path).SetHeader("Origin", previewOrigin(t)), http.StatusForbidden)
			session.MakeRequest(t, upgrade(path).SetHeader("Sec-Fetch-Site", "same-site"), http.StatusForbidden)
		}
	})

	t.Run("sign-in from elsewhere", func(t *testing.T) {
		signIn := NewRequestWithValues(t, http.MethodPost, "/user/login", map[string]string{"user_name": "user2", "password": userPassword})
		emptyTestSession(t).MakeRequest(t, signIn.SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)
		signIn = NewRequestWithValues(t, http.MethodPost, "/user/login", map[string]string{"user_name": "user2", "password": userPassword})
		MakeRequest(t, signIn.SetHeader("Origin", "https://elsewhere.example"), http.StatusForbidden)
	})

	t.Run("an image or frame elsewhere is served signed out", func(t *testing.T) {
		for _, fetch := range [][2]string{{"no-cors", "image"}, {"navigate", "iframe"}} {
			req := NewRequest(t, http.MethodGet, "/user/settings").SetHeader("Sec-Fetch-Site", "same-site").SetHeader("Sec-Fetch-Mode", fetch[0]).SetHeader("Sec-Fetch-Dest", fetch[1])
			resp := session.MakeRequest(t, req, http.StatusSeeOther)
			assert.Contains(t, resp.Header().Get("Location"), "/user/login", fetch[1])
			assert.Empty(t, resp.Header().Values("Set-Cookie"), "no fresh session replaces the person's")
		}
		req := NewRequest(t, http.MethodGet, "/user/settings").SetHeader("Sec-Fetch-Site", "same-site").SetHeader("Sec-Fetch-Mode", "navigate").SetHeader("Sec-Fetch-Dest", "document")
		session.MakeRequest(t, req, http.StatusOK)
	})

	t.Run("two session cookies", func(t *testing.T) {
		req := NewRequest(t, http.MethodGet, "/user/settings")
		req.Request.Header.Add("Cookie", setting.SessionConfig.CookieName+"=planted")
		session.MakeRequest(t, req, http.StatusBadRequest)
	})

	t.Run("Anorak's own pages and other clients work", func(t *testing.T) {
		session.MakeRequest(t, star().SetHeader("Sec-Fetch-Site", "same-origin").SetHeader("Origin", setting.AppURL[:len(setting.AppURL)-1]), http.StatusOK)
		assert.True(t, starred())
		session.MakeRequest(t, NewRequest(t, http.MethodPost, "/user2/repo1/action/unstar"), http.StatusOK)
		assert.False(t, starred())
	})
}
