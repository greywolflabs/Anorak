// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
)

func TestPreviewRewrites(t *testing.T) {
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example.com/")()
	defer test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.example.net")()
	defer test.MockVariableValue(&setting.SessionConfig.CookieName, "i_like_anorak")()
	defer test.MockVariableValue(&setting.CookieRememberName, "anorak_incredible")()
	a := &address{label: "k3vq2x7ak3vq2x7ak3vq2x7ak3", appID: "0193", appPort: 5173}

	t.Run("Addresses", func(t *testing.T) {
		assert.Equal(t, "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net", a.origin())
		assert.True(t, a.sameOrigin("https://k3vq2x7ak3vq2x7ak3vq2x7ak3.PREVIEW.example.net:443"))
		for _, o := range []string{"null", "http://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net", "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net:8443", "https://anorak.example.com", "https://other.preview.example.net"} {
			assert.False(t, a.sameOrigin(o), o)
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Host = "k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net"
		assert.True(t, a.ownHost(r))
		r.Host = "k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net:443"
		assert.True(t, a.ownHost(r))
		r.Host = "attacker.example"
		assert.False(t, a.ownHost(r))
		r.Host = "k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net:8443"
		assert.False(t, a.ownHost(r))
		defer test.MockVariableValue(&setting.AppURL, "http://localhost:3000/")()
		assert.Equal(t, "http://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net:3000", a.origin(), "ROOT_URL's port")
	})

	t.Run("Paths", func(t *testing.T) {
		for _, p := range []string{"/", "/a/b?c=d#e", "/%2F"} {
			assert.True(t, ValidPath(p), p)
		}
		for _, p := range []string{"", "a", "//evil.example", `/\evil.example`, "/__anorak/enter", "/a\nb", "/" + strings.Repeat("a", maxPath)} {
			assert.False(t, ValidPath(p), p)
		}
		id, secret, ok := splitPass("0123456789abcdef0123456789abcdef.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
		assert.True(t, ok)
		assert.Len(t, id, 32)
		assert.Len(t, secret, 64)
		_, _, ok = splitPass("zz23456789abcdef0123456789abcdef.0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
		assert.False(t, ok)
	})

	t.Run("Request", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodPost, "/api", nil)
		r.Header.Set("Origin", "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net")
		r.Header.Set("Authorization", "Bearer x")
		r.Header.Set("X-Forwarded-For", "10.0.0.1")
		r.Header.Set("X-Real-IP", "10.0.0.1")
		r.Header.Set("Cookie", "i_like_anorak=s; anorak_incredible=r; anorak_preview_1=p; lang=en; app=1; other=2")
		rewriteRequest(r, a)
		assert.Equal(t, "http://localhost:5173", r.Header.Get("Origin"))
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Empty(t, r.Header.Get("X-Forwarded-For"))
		assert.Empty(t, r.Header.Get("X-Real-IP"))
		assert.Equal(t, "app=1; other=2", r.Header.Get("Cookie"))
		assert.Equal(t, "k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net", r.Header.Get("X-Forwarded-Host"))
		assert.Equal(t, "https", r.Header.Get("X-Forwarded-Proto"))
	})

	t.Run("Response", func(t *testing.T) {
		h := http.Header{}
		h.Set("Location", "http://localhost:5173/next?x=1")
		h.Set("Content-Location", "http://127.0.0.1:9999/other")
		h.Add("Set-Cookie", "i_like_anorak=planted; Path=/")
		h.Add("Set-Cookie", "anorak_preview_x=planted")
		h.Add("Set-Cookie", "app=1; Domain=example.com; Path=/; HttpOnly")
		h.Add("Set-Cookie", "=broken")
		for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Set-Login", "Service-Worker-Allowed", "X-Frame-Options"} {
			h.Set(k, "x")
		}
		h.Add(contentSecurity, "default-src 'self'; frame-ancestors *, script-src 'none'")
		h.Add(contentSecurity, "frame-ancestors 'none'")
		h.Set("Content-Security-Policy-Report-Only", "frame-ancestors 'none'")
		h.Set("Cache-Control", "max-age=3600")
		rewriteResponse(h, a)
		assert.Equal(t, "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net/next?x=1", h.Get("Location"))
		assert.Equal(t, "http://127.0.0.1:9999/other", h.Get("Content-Location"), "another port isn't the app's")
		assert.Equal(t, []string{"app=1; Path=/; HttpOnly"}, h.Values("Set-Cookie"))
		for _, k := range []string{"Clear-Site-Data", "Strict-Transport-Security", "Set-Login", "Service-Worker-Allowed", "X-Frame-Options"} {
			assert.Empty(t, h.Get(k), k)
		}
		assert.Equal(t, []string{"default-src 'self', script-src 'none'", "frame-ancestors https://anorak.example.com"}, h.Values(contentSecurity))
		assert.Equal(t, "frame-ancestors 'none'", h.Get("Content-Security-Policy-Report-Only"))
		assert.Equal(t, "no-store", h.Get("Cache-Control"))
		assert.Equal(t, "same-origin", h.Get("Referrer-Policy"))
	})
}
