// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// site serves pages by path and records what was asked, and with which headers.
type site struct {
	mu      sync.Mutex
	pages   map[string]func(w http.ResponseWriter, r *http.Request)
	asked   []string
	headers map[string]http.Header
	srv     *httptest.Server
}

func newSite(t *testing.T) *site {
	s := &site{pages: map[string]func(w http.ResponseWriter, r *http.Request){}, headers: map[string]http.Header{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.asked = append(s.asked, r.URL.RequestURI())
		s.headers[r.URL.RequestURI()] = r.Header.Clone()
		h := s.pages[r.URL.RequestURI()]
		s.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *site) html(path, body string) {
	s.pages[path] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}
}

func (s *site) text(path, contentType, body string) {
	s.pages[path] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		fmt.Fprint(w, body)
	}
}

func (s *site) header(path, key string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headers[path].Get(key)
}

func (s *site) wasAsked(path string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Contains(s.asked, path)
}

func crawlAll(t *testing.T, w *Website, opts CrawlOptions) ([]*Page, *CrawlResult, error) {
	var pages []*Page
	res, err := w.Crawl(t.Context(), opts, func(p *Page) error {
		pages = append(pages, p)
		return nil
	})
	return pages, res, err
}

func paths(pages []*Page) []string {
	out := make([]string, 0, len(pages))
	for _, p := range pages {
		out = append(out, p.Path)
	}
	return out
}

func TestParseAddressAndLogin(t *testing.T) {
	u, err := ParseAddress(" HTTPS://Wiki.Example.com:443/Docs#top ")
	require.NoError(t, err)
	assert.Equal(t, "https://wiki.example.com/Docs", u.String())
	for _, bad := range []string{"ftp://example.com/", "https://user:pw@example.com/", "https:///docs", "example.com/docs", "https://example.com/" + strings.Repeat("a", MaxAddressLen)} {
		_, err := ParseAddress(bad)
		assert.Error(t, err, bad)
	}
	assert.Equal(t, "/docs/", addressFolder("/docs"))
	assert.Equal(t, "/docs/", addressFolder("/docs/"))
	assert.Equal(t, "/docs/", addressFolder("/docs/index.html"))

	for _, ok := range []Login{
		{Kind: LoginBasic, Username: "tj", Password: "p:w"},
		{Kind: LoginHeader, Header: "Authorization", Value: "Bearer abc"},
		{Kind: LoginHeader, Header: "X-Api-Key", Value: "abc"},
	} {
		assert.NoError(t, ok.Check(), ok)
	}
	for _, bad := range []Login{
		{Kind: "cookie"},
		{Kind: LoginBasic},
		{Kind: LoginBasic, Username: "a:b"},
		{Kind: LoginHeader, Header: "Host", Value: "x"},
		{Kind: LoginHeader, Header: "Cookie", Value: "x"},
		{Kind: LoginHeader, Header: "Proxy-Authorization", Value: "x"},
		{Kind: LoginHeader, Header: "Content-Length", Value: "1"},
		{Kind: LoginHeader, Header: "X-", Value: "x"},
		{Kind: LoginHeader, Header: "X-Key", Value: "a\r\nHost: evil"},
		{Kind: LoginHeader, Header: "X-Key"},
	} {
		assert.Error(t, bad.Check(), bad)
	}
}

// TestWebsiteCrawl: under the address only, robots.txt, sitemaps first then links, breadth first, redirects only under
// the address, and only pages with text.
func TestWebsiteCrawl(t *testing.T) {
	s := newSite(t)
	s.text("/robots.txt", "text/plain", "User-agent: *\nDisallow: /docs/\n\nUser-agent: Anorak\nDisallow: /docs/private\nAllow: /docs/private/open$\nSitemap: /maps/index.xml\n")
	s.text("/maps/index.xml", "application/xml", `<sitemapindex><sitemap><loc>/maps/one.xml</loc></sitemap></sitemapindex>`)
	s.text("/maps/one.xml", "application/xml", `<urlset><url><loc>/docs/from-sitemap.md</loc></url><url><loc>https://elsewhere.example/docs/x</loc></url></urlset>`)
	s.html("/docs/", `<html><head><title> Docs  home </title></head><body>
		<a href="a.html">a</a> <a href="/docs/a.html#part">a again</a> <a href="/other/x.html">outside</a>
		<a href="private/secret.html">private</a> <a href="private/open">open</a> <a href="../docs/%2e%2e/x">dots</a>
		<a href="moved">moved</a> <a href="away">away</a> <a href="pic.png">pic</a> <a href="http://user:pw@`+s.srv.Listener.Addr().String()+`/docs/u">userinfo</a>
	</body></html>`)
	s.html("/docs/a.html", `<a href="b.html">b</a><p>page a</p>`)
	s.html("/docs/b.html", `<p>page b</p>`)
	s.html("/docs/private/open", `<p>open</p>`)
	s.html("/docs/private/secret.html", `<p>secret</p>`)
	s.html("/docs/target.html", `<p>target</p>`)
	s.html("/other/x.html", `<p>x</p>`)
	s.text("/docs/from-sitemap.md", "text/plain", "# From the sitemap\n\nhello")
	s.text("/docs/pic.png", "image/png", "\x89PNG")
	s.pages["/docs/moved"] = func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/docs/target.html", http.StatusFound)
	}
	s.pages["/docs/away"] = func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/other/x.html", http.StatusFound) }

	w, err := NewWebsite(s.srv.URL+"/docs/", nil, &http.Client{})
	require.NoError(t, err)
	pages, res, err := crawlAll(t, w, CrawlOptions{Cap: 100})
	require.NoError(t, err)
	assert.True(t, res.Complete)
	assert.False(t, res.Capped)
	assert.Equal(t, []string{"/docs/", "/docs/from-sitemap.md", "/docs/a.html", "/docs/private/open", "/docs/target.html", "/docs/b.html"}, paths(pages),
		"the address, then the sitemap's pages, then links breadth first; a redirect keeps where it landed")
	assert.Equal(t, "Docs home", pages[0].Title)
	assert.Equal(t, "From the sitemap", pages[1].Title)
	assert.Equal(t, "text/markdown", pages[1].MediaType)
	assert.Equal(t, "b.html", pages[5].Title, "no title: the name")
	assert.NotEmpty(t, pages[2].SHA256)
	for _, p := range []string{"/other/x.html", "/docs/private/secret.html", "/docs/%2e%2e/x", "/docs/u"} {
		assert.False(t, s.wasAsked(p), p)
	}
	assert.Equal(t, "Anorak", s.header("/docs/a.html", "User-Agent"))
}

func TestWebsiteConditionalAndKnown(t *testing.T) {
	s := newSite(t)
	s.pages["/docs/"] = func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<a href="a.html">a</a>`)
	}
	s.html("/docs/a.html", "page a")
	s.pages["/docs/broken.html"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }
	s.pages["/docs/new-broken.html"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }

	w, err := NewWebsite(s.srv.URL+"/docs/", nil, &http.Client{})
	require.NoError(t, err)
	first, _, err := crawlAll(t, w, CrawlOptions{Cap: 10})
	require.NoError(t, err)
	require.Len(t, first, 2)
	assert.Equal(t, `"v1"`, first[0].ETag)

	known := map[string]Known{
		"/docs/":             {ETag: `"v1"`},
		"/docs/a.html":       {SHA256: first[1].SHA256},
		"/docs/broken.html":  {SHA256: "old"},
		"/docs/gone.html":    {SHA256: "old"},
		"/docs/far/away.htm": {SHA256: "old"},
	}
	pages, res, err := crawlAll(t, w, CrawlOptions{Cap: 10, Known: known})
	require.NoError(t, err)
	assert.True(t, res.Complete)
	byPath := map[string]*Page{}
	for _, p := range pages {
		byPath[p.Path] = p
	}
	assert.True(t, byPath["/docs/"].Unchanged, "not modified")
	assert.True(t, byPath["/docs/a.html"].Unchanged, "same body, fetched again as no link reached it")
	assert.Nil(t, byPath["/docs/a.html"].Body)
	assert.Equal(t, "answered 500 Internal Server Error", byPath["/docs/broken.html"].Err, "a known page failing keeps its text")
	assert.NotContains(t, byPath, "/docs/gone.html", "gone pages aren't reached")
	assert.NotContains(t, byPath, "/docs/new-broken.html")
}

func TestWebsiteBounds(t *testing.T) {
	s := newSite(t)
	var links strings.Builder
	for i := range 100 {
		fmt.Fprintf(&links, `<a href="p%d.html">p</a>`, i)
		s.html(fmt.Sprintf("/p%d.html", i), "page")
	}
	s.html("/", links.String()+`<a href="big.html">big</a><a href="loop">loop</a><a href="`+strings.Repeat("x", MaxPathLen)+`">long</a>`)
	s.pages["/big.html"] = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, strings.Repeat("a", MaxBody+1))
	}
	for i := range 10 {
		s.pages["/loop"+strings.Repeat("/", i)] = func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, r.URL.Path+"/", http.StatusFound)
		}
	}

	w, err := NewWebsite(s.srv.URL+"/", nil, &http.Client{})
	require.NoError(t, err)
	pages, res, err := crawlAll(t, w, CrawlOptions{Cap: 5})
	require.NoError(t, err)
	assert.Len(t, pages, 5)
	assert.True(t, res.Capped)
	assert.True(t, res.Complete, "stopped at the cap: what's beyond it goes")

	c := &crawl{w: w, robots: &robots{}, seen: map[string]bool{}, limit: queuePerPage * 3}
	for i := range 100 {
		c.add(w.address.JoinPath(fmt.Sprintf("q%d", i)))
	}
	assert.Len(t, c.queue, 30, "queued URLs are bounded by ten times the cap")

	pages, _, err = crawlAll(t, w, CrawlOptions{Cap: 1000, Known: map[string]Known{"/big.html": {SHA256: "old"}}})
	require.NoError(t, err)
	byPath := map[string]*Page{}
	for _, p := range pages {
		byPath[p.Path] = p
	}
	assert.Equal(t, "larger than 2 MiB", byPath["/big.html"].Err)
	assert.NotContains(t, byPath, "/loop", "more than five redirects")
	assert.Len(t, pages, 102)
}

func TestWebsiteAddressFails(t *testing.T) {
	s := newSite(t)
	s.html("/docs/", "hi")
	w, err := NewWebsite(s.srv.URL+"/missing/", nil, &http.Client{})
	require.NoError(t, err)
	_, _, err = crawlAll(t, w, CrawlOptions{Cap: 5})
	assert.ErrorAs(t, err, new(*AddressError))
	_, err = w.Test(t.Context())
	assert.ErrorAs(t, err, new(*AddressError))

	s.pages["/robots.txt"] = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }
	w, err = NewWebsite(s.srv.URL+"/docs/", nil, &http.Client{})
	require.NoError(t, err)
	res, err := w.Test(t.Context())
	require.NoError(t, err)
	assert.Equal(t, TestResult{Status: http.StatusOK, MediaType: "text/html"}, *res)
	_, _, err = crawlAll(t, w, CrawlOptions{Cap: 5})
	assert.ErrorAs(t, err, new(*AddressError), "robots.txt that doesn't answer stops the crawl")

	s.text("/robots.txt", "text/plain", "User-agent: Anorak\nDisallow: /\n")
	_, _, err = crawlAll(t, w, CrawlOptions{Cap: 5})
	assert.ErrorContains(t, err, "robots.txt doesn't allow")

	s.text("/robots.txt", "text/plain", "User-agent: *\nDisallow: /\n\nUser-agent: Anorak\n")
	pages, _, err := crawlAll(t, w, CrawlOptions{Cap: 5})
	require.NoError(t, err, "an empty group of its own allows everything")
	assert.Len(t, pages, 1)
}

// TestWebsiteLogin: the login goes only under the address, never in an error.
func TestWebsiteLogin(t *testing.T) {
	s := newSite(t)
	s.pages["/docs/"] = func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != "tj" || p != "secret-pw" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, "in")
	}
	w, err := NewWebsite(s.srv.URL+"/docs/", &Login{Kind: LoginBasic, Username: "tj", Password: "secret-pw"}, &http.Client{})
	require.NoError(t, err)
	_, err = w.Test(t.Context())
	require.NoError(t, err)

	w, err = NewWebsite(s.srv.URL+"/docs/", &Login{Kind: LoginBasic, Username: "tj", Password: "wrong-pw"}, &http.Client{})
	require.NoError(t, err)
	_, err = w.Test(t.Context())
	assert.ErrorContains(t, err, "check the login")
	assert.NotContains(t, err.Error(), "wrong-pw")

	other := newSite(t)
	other.html("/x", "x")
	tr := &loginTransport{base: http.DefaultTransport, under: w.under, login: &Login{Kind: LoginHeader, Header: "X-Key", Value: "k1"}}
	client := &http.Client{Transport: tr}
	for _, u := range []string{s.srv.URL + "/docs/", s.srv.URL + "/sitemap.xml", other.srv.URL + "/x"} {
		resp, err := client.Get(u)
		require.NoError(t, err)
		resp.Body.Close()
	}
	assert.Equal(t, "k1", s.header("/docs/", "X-Key"))
	assert.Empty(t, s.header("/sitemap.xml", "X-Key"), "never outside the address's folder")
	assert.Empty(t, other.header("/x", "X-Key"), "never to another host")
}
