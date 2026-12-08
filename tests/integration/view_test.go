// Copyright 2020 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/web"
	"gitea.dev/routers"
	"gitea.dev/services/context"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
)

func TestView(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	t.Run("RenderFileSVGIsInImgTag", testRenderFileSVGIsInImgTag)
	t.Run("CommitListActions", testCommitListActions)
	t.Run("SecurityHeadersDefaults", testSecurityHeadersDefaults)
	t.Run("SiteManifest", testSiteManifest)
	t.Run("ServiceWorker", testServiceWorker)
	t.Run("CurrentURL", testViewPageCurrentURL)
}

func testRenderFileSVGIsInImgTag(t *testing.T) {
	session := loginUser(t, "user2")

	req := NewRequest(t, "GET", "/user2/repo2/src/branch/master/line.svg")
	resp := session.MakeRequest(t, req, http.StatusOK)

	doc := NewHTMLParser(t, resp.Body)
	src, exists := doc.doc.Find(".file-view img").Attr("src")
	assert.True(t, exists, "The SVG image should be in an <img> tag so that scripts in the SVG are not run")
	assert.Equal(t, "/user2/repo2/raw/branch/master/line.svg", src)
}

func testCommitListActions(t *testing.T) {
	session := loginUser(t, "user2")

	t.Run("WikiRevisionList", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "GET", "/user2/repo1/wiki/Home?action=_revision")
		resp := session.MakeRequest(t, req, http.StatusOK)
		htmlDoc := NewHTMLParser(t, resp.Body)
		AssertHTMLElement(t, htmlDoc, ".commit-list .copy-commit-id", true)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-single-diff`, false)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-commit-path`, false)
	})

	t.Run("RepoCommitList", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "GET", "/user2/repo1/commits/branch/master")
		resp := session.MakeRequest(t, req, http.StatusOK)
		htmlDoc := NewHTMLParser(t, resp.Body)

		AssertHTMLElement(t, htmlDoc, `.commit-list .copy-commit-id`, true)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-single-diff`, false)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-commit-path`, true)
	})

	t.Run("RepoFileHistory", func(t *testing.T) {
		defer tests.PrintCurrentTest(t)()

		req := NewRequest(t, "GET", "/user2/repo1/commits/branch/master/README.md")
		resp := session.MakeRequest(t, req, http.StatusOK)
		htmlDoc := NewHTMLParser(t, resp.Body)

		AssertHTMLElement(t, htmlDoc, `.commit-list .copy-commit-id`, true)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-single-diff`, true)
		AssertHTMLElement(t, htmlDoc, `.commit-list .view-commit-path`, true)
	})
}

func testSecurityHeadersDefaults(t *testing.T) {
	assertSecurityHeaders := func(t *testing.T, uri string) {
		req := NewRequest(t, "GET", uri)
		resp := MakeRequest(t, req, http.StatusOK)
		assert.Equal(t, "nosniff", resp.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "SAMEORIGIN", resp.Header().Get("X-Frame-Options"))
	}
	assertSecurityHeaders(t, "/")
	assertSecurityHeaders(t, "/api/v1/version")
	assertSecurityHeaders(t, "/assets/img/favicon.png")
}

func testSiteManifest(t *testing.T) {
	req := NewRequest(t, "GET", "/")
	resp := MakeRequest(t, req, http.StatusOK)
	page := resp.Body.String()
	assert.Contains(t, page, `<link rel="manifest" href="/assets/site-manifest.json">`)
	assert.Contains(t, page, `<link rel="apple-touch-icon" href="/assets/img/apple-touch-icon.png">`)
	assert.Contains(t, page, `<meta name="apple-mobile-web-app-title" content="`+setting.AppName+`">`)
	assert.Contains(t, page, `<meta name="theme-color" content="#f6f7fa" media="(prefers-color-scheme: light)">`) // the default theme is auto
	assert.Contains(t, page, `<meta name="theme-color" content="#101117" media="(prefers-color-scheme: dark)">`)

	req = NewRequest(t, "GET", "/assets/site-manifest.json")
	resp = MakeRequest(t, req, http.StatusOK)
	assert.Equal(t, "application/manifest+json", resp.Header().Get("Content-Type"))

	assetBase := strings.TrimSuffix(setting.AppURL, "/")
	expectedJSON := fmt.Sprintf(`{
		"id": "/",
		"scope": "/",
		"name": %q,
		"short_name": %q,
		"start_url": %q,
		"display": "standalone",
		"background_color": "#ffffff",
		"theme_color": "#f6f7fa",
		"icons": [
			{"src": %q, "type": "image/png",     "sizes": "192x192"},
			{"src": %q, "type": "image/png",     "sizes": "512x512"},
			{"src": %q, "type": "image/png",     "sizes": "512x512", "purpose": "maskable"},
			{"src": %q, "type": "image/svg+xml", "sizes": "any"}
		]
	}`,
		setting.AppName,
		setting.AppName,
		setting.AppURL,
		assetBase+"/assets/img/logo-192.png",
		assetBase+"/assets/img/logo.png",
		assetBase+"/assets/img/logo-maskable.png",
		assetBase+"/assets/img/logo.svg",
	)
	assert.JSONEq(t, expectedJSON, resp.Body.String())

	t.Run("SubPath", func(t *testing.T) {
		defer test.MockVariableValue(&setting.AppURL, strings.TrimSuffix(setting.AppURL, "/")+"/subpath/")()
		defer test.MockVariableValue(&setting.AppSubURL, "/subpath")()
		defer test.MockVariableValue(&setting.StaticURLPrefix, "/subpath")()
		// the test router stays at the root, so only the generated URLs carry the sub-path
		resp := MakeRequest(t, NewRequest(t, "GET", "/assets/site-manifest.json"), http.StatusOK)
		var manifest struct {
			ID       string `json:"id"`
			Scope    string `json:"scope"`
			StartURL string `json:"start_url"`
			Icons    []struct {
				Src string `json:"src"`
			} `json:"icons"`
		}
		DecodeJSON(t, resp, &manifest)
		assert.Equal(t, "/subpath/", manifest.ID)
		assert.Equal(t, "/subpath/", manifest.Scope)
		assert.Equal(t, setting.AppURL, manifest.StartURL) // inside the scope, so the installed app keeps to its sub-path
		for _, icon := range manifest.Icons {
			assert.True(t, strings.HasPrefix(icon.Src, setting.AppURL+"assets/img/"), icon.Src)
		}
		assert.Len(t, manifest.Icons, 4)
	})
}

func testServiceWorker(t *testing.T) {
	t.Run("OfflinePage", func(t *testing.T) {
		defer test.MockVariableValue(&setting.Service.RequireSignInViewStrict, true)()
		defer test.MockVariableValue(&testWebRoutes, routers.NormalRoutes())()
		MakeRequest(t, NewRequest(t, "GET", "/-/offline"), http.StatusOK) // the worker fetches it signed out

		session := loginUser(t, "user2") // the browser keeps the page, so a signed-in request must get nothing personal
		resp := session.MakeRequest(t, NewRequest(t, "GET", "/-/offline"), http.StatusOK)
		page := resp.Body.String()
		assert.Contains(t, page, "You&#39;re offline")
		assert.NotContains(t, page, "user2")
		assert.NotContains(t, page, "<script")
		assert.NotContains(t, page, `rel="stylesheet"`)
	})
	t.Run("SwitchedOff", func(t *testing.T) {
		defer test.MockVariableValue(&setting.UI.ServiceWorker, false)()
		resp := MakeRequest(t, NewRequest(t, "GET", "/serviceworker.js"), http.StatusOK)
		assert.Equal(t, "text/javascript; charset=utf-8", resp.Header().Get("Content-Type"))
		assert.Equal(t, "no-cache", resp.Header().Get("Cache-Control"))
		assert.True(t, strings.HasPrefix(resp.Body.String(), `self.ANORAK_SW = {"version":"`))
		assert.Contains(t, resp.Body.String(), `"scope":"/"};`)
		assert.Contains(t, resp.Body.String(), "self.registration.unregister()")
	})
}

func testViewPageCurrentURL(t *testing.T) {
	defer test.MockVariableValue(&setting.AppSubURL, "/subpath")()
	var currentURL string
	web.RouteMock(web.MockAfterMiddlewares, func(ctx *context.Context) {
		// Some custom template users need this template variable to construct links in their templates
		currentURL, _ = ctx.Data["CurrentURL"].(string)
	})
	defer web.RouteMockReset()
	MakeRequest(t, NewRequest(t, "GET", "/any-page?k=v"), http.StatusNotFound)
	assert.Equal(t, "/subpath/any-page?k=v", currentURL)
}
