// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreviewHelper(t *testing.T) {
	defer test.MockVariableValue(&setting.AppURL, "https://anorak.example.com/")()
	defer test.MockVariableValue(&setting.AnorakAgents.PreviewDomain, "preview.example.net")()
	a := &address{label: "k3vq2x7ak3vq2x7ak3vq2x7ak3", appID: "0193", appPort: 5173}
	const helper = "https://k3vq2x7ak3vq2x7ak3vq2x7ak3.preview.example.net/__anorak/helper.js"

	t.Run("Place", func(t *testing.T) {
		long := "<!--" + strings.Repeat("x", maxPageHead) + "-->"
		for _, page := range []string{ // | is where the helper goes
			"<!doctype html><html lang=en><head>|<title>A</title></head><body>b</body></html>",
			"\ufeff\n<!-- built --><!DOCTYPE html>\n<HTML>\n<HEAD data-a='>'>|<script>1</script>",
			"<!doctype html>|<title>A</title><h1>b</h1>",
			"<!doctype html><html>|<body>b",
			"<!doctype html>|text",
			"<!doctype html><html>|<header>",
			"<!-- a --!><!--><!---><!doctype html>|<p>b",
			"|<!--!><!doctype html>",
			"|</p>",
			"|<",
			"|<div a=",
			"|",
			"|" + long + "<head>",
			"<!doctype html>|" + long + "<head><p>b",
			"|\xff\xfe<\x00h\x00",
		} {
			before, after, _ := strings.Cut(page, "|")
			want := before + "<TAG>" + after
			if strings.HasPrefix(after, "\xff\xfe") {
				want = after // UTF-16
			}
			for _, body := range []io.Reader{strings.NewReader(before + after), iotest.OneByteReader(strings.NewReader(before + after))} {
				got, err := io.ReadAll(withHelper(body, "<TAG>"))
				require.NoError(t, err)
				assert.Equal(t, want, string(got), "%.80q", page)
			}
		}

		// what the app sent so far goes out while it still writes the rest, and a failure isn't the page's end
		r, w := io.Pipe()
		go func() { _, _ = io.WriteString(w, "<!doctype html>Loading") }()
		want := "<!doctype html><TAG>Loading"
		got := make([]byte, len(want))
		page := withHelper(r, "<TAG>")
		_, err := io.ReadFull(page, got)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
		_ = w.CloseWithError(io.ErrClosedPipe)
		_, err = io.ReadAll(page)
		assert.ErrorIs(t, err, io.ErrClosedPipe)
		rest, err := io.ReadAll(withHelper(io.MultiReader(strings.NewReader("<!doctype html><!-- a"), iotest.ErrReader(io.ErrUnexpectedEOF)), "<TAG>"))
		assert.ErrorIs(t, err, io.ErrUnexpectedEOF)
		assert.Equal(t, "<!doctype html><TAG><!-- a", string(rest))
	})

	t.Run("Answers", func(t *testing.T) {
		answer := func(change func(res *http.Response)) (h http.Header, length int64, body string) {
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Sec-Fetch-Mode", "navigate")
			res := &http.Response{
				StatusCode: http.StatusOK, Request: r, ContentLength: 4, Body: io.NopCloser(strings.NewReader("<p>a")),
				Header: http.Header{"Content-Type": {"text/html; charset=utf-8"}, "Content-Length": {"4"}},
			}
			change(res)
			addHelper(res, a)
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			require.NoError(t, err)
			return res.Header, res.ContentLength, string(b)
		}
		for name, change := range map[string]func(res *http.Response){
			"a page":       func(*http.Response) {},
			"an app's 404": func(res *http.Response) { res.StatusCode = http.StatusNotFound },
			"over plain HTTP": func(res *http.Response) {
				res.Request.Header = http.Header{"Upgrade-Insecure-Requests": {"1"}}
			},
		} {
			h, length, body := answer(change)
			assert.Regexp(t, `^<script src="/__anorak/helper\.js" data-anorak="https://anorak\.example\.com" nonce="[0-9a-f]{32}"></script><p>a$`, body, name)
			assert.Empty(t, h.Get("Content-Length"), name)
			assert.EqualValues(t, -1, length, name)
		}
		for name, change := range map[string]func(res *http.Response){
			"a fetch":        func(res *http.Response) { res.Request.Header.Set("Sec-Fetch-Mode", "cors") },
			"a plain fetch":  func(res *http.Response) { res.Request.Header.Del("Sec-Fetch-Mode") },
			"JSON":           func(res *http.Response) { res.Header.Set("Content-Type", "application/json") },
			"XHTML":          func(res *http.Response) { res.Header.Set("Content-Type", "application/xhtml+xml") },
			"no type":        func(res *http.Response) { res.Header.Del("Content-Type") },
			"UTF-16":         func(res *http.Response) { res.Header.Set("Content-Type", "text/html; charset=UTF-16LE") },
			"compressed":     func(res *http.Response) { res.Header.Set("Content-Encoding", "br") },
			"HEAD":           func(res *http.Response) { res.Request.Method = http.MethodHead },
			"part of a page": func(res *http.Response) { res.StatusCode = http.StatusPartialContent },
		} {
			h, _, body := answer(change)
			assert.Equal(t, "<p>a", body, name)
			assert.Equal(t, "4", h.Get("Content-Length"), name)
		}

		page := httptest.NewRequest(http.MethodGet, "/", nil)
		page.Header.Set("Accept-Encoding", "gzip, br")
		rewriteRequest(page, a)
		assert.Equal(t, "gzip, br", page.Header.Get("Accept-Encoding"))
		page.Header.Set("Sec-Fetch-Mode", "navigate")
		rewriteRequest(page, a)
		assert.Equal(t, "identity", page.Header.Get("Accept-Encoding"), "the helper goes into a page")
	})

	t.Run("Policy", func(t *testing.T) {
		for policy, want := range map[string]string{
			"img-src 'self'":    "img-src 'self'",
			"script-src 'self'": "script-src 'self' " + helper,
			"default-src 'self' 'unsafe-inline'; img-src *":    "default-src 'self' 'unsafe-inline'; img-src *; script-src-elem 'self' 'unsafe-inline' " + helper,
			"default-src 'none'":                               "default-src 'none'; script-src-elem " + helper,
			"default-src 'self'; SCRIPT-SRC":                   "default-src 'self'; SCRIPT-SRC " + helper,
			"script-src 'none'; script-src-elem 'self'":        "script-src 'none'; script-src-elem 'self' " + helper,
			"script-src 'nonce-a' 'strict-dynamic' https:":     "script-src 'nonce-a' 'strict-dynamic' https: 'nonce-n'",
			"script-src 'self', default-src 'self', img-src *": "script-src 'self' " + helper + ", default-src 'self'; script-src-elem 'self' " + helper + ", img-src *",
		} {
			got := eachPolicy(policy, func(ds []string) []string { return allowHelper(ds, helper, "n") })
			assert.Equal(t, want, got, policy)
		}
	})
}
