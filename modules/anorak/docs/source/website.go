// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gitea.dev/modules/anorak/docs/text"
	"gitea.dev/modules/charset"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	UserAgent      = "Anorak"
	MaxBody        = 2 * 1024 * 1024 // a page, after decompression
	MaxPathLen     = 512             // a page's path and query
	RequestTimeout = 30 * time.Second

	maxRobotsBody = 1024 * 1024 // robots.txt and each sitemap
	maxSitemaps   = 20
	maxRedirects  = 5
	queuePerPage  = 10 // queued URLs per crawl, times the page cap
	maxQueue      = 50 * 1000
	titleMax      = 255
)

var errOffAddress = errors.New("redirected outside the address")

// Website crawls the pages under an address: same scheme, host and port, paths under the address's folder. A login
// goes only to URLs under the address, so robots.txt and sitemaps elsewhere on the host are read without it.
type Website struct {
	address *url.URL
	folder  string
	pages   *http.Client // follows redirects only under the address
	origin  *http.Client // for robots.txt and sitemaps: redirects only within the host
}

// NewWebsite builds the adapter on client, whose transport the caller chose (the egress policy's in the server).
func NewWebsite(address string, login *Login, client *http.Client) (*Website, error) {
	u, err := ParseAddress(address)
	if err != nil {
		return nil, err
	}
	if login != nil {
		if err := login.Check(); err != nil {
			return nil, err
		}
	}
	w := &Website{address: u, folder: addressFolder(u.Path)}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	transport := &loginTransport{base: base, under: w.under, login: login}
	w.pages = &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("more than %d redirects", maxRedirects)
		}
		if n := normalize(req.URL); n == nil || !w.under(n) {
			return errOffAddress
		}
		return nil
	}}
	w.origin = &http.Client{Transport: transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if n := normalize(req.URL); len(via) > maxRedirects || n == nil || n.Scheme != u.Scheme || n.Host != u.Host {
			return errOffAddress
		}
		return nil
	}}
	return w, nil
}

// addressFolder is the folder an address's pages are under: the path itself when it ends in a slash or its last part
// has no dot (https://example.com/docs means /docs/), else the folder holding it.
func addressFolder(p string) string {
	if strings.HasSuffix(p, "/") {
		return p
	}
	if last := p[strings.LastIndexByte(p, '/')+1:]; !strings.Contains(last, ".") {
		return p + "/"
	}
	return p[:strings.LastIndexByte(p, '/')+1]
}

// under reports whether a normalized URL is the address or a page under its folder. Dot segments and backslashes are
// refused, as a server may resolve them out of the folder.
func (w *Website) under(u *url.URL) bool {
	if u.Scheme != w.address.Scheme || u.Host != w.address.Host || strings.Contains(u.Path, `\`) {
		return false
	}
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return u.Path == w.address.Path || strings.HasPrefix(u.Path, w.folder)
}

type loginTransport struct {
	base  http.RoundTripper
	under func(*url.URL) bool
	login *Login
}

func (t *loginTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", UserAgent)
	if n := normalize(req.URL); t.login != nil && n != nil && t.under(n) {
		switch t.login.Kind {
		case LoginBasic:
			req.SetBasicAuth(t.login.Username, t.login.Password)
		case LoginHeader:
			req.Header.Set(strings.TrimSpace(t.login.Header), t.login.Value)
		}
	}
	return t.base.RoundTrip(req)
}

// fetched is one answer, its body read up to its cap.
type fetched struct {
	url      *url.URL // after redirects
	status   int
	header   http.Header
	body     []byte
	tooLarge bool
}

// get fetches u, reading the body of a 200 answer up to maxBody when it is a page with text, or of any type with anyType.
func (w *Website) get(ctx context.Context, client *http.Client, u *url.URL, known *Known, maxBody int, anyType bool) (*fetched, error) {
	ctx, cancel := context.WithTimeout(ctx, RequestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	if known != nil {
		if known.ETag != "" {
			req.Header.Set("If-None-Match", known.ETag)
		}
		if known.LastModified != "" {
			req.Header.Set("If-Modified-Since", known.LastModified)
		}
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, redactErr(err)
	}
	defer resp.Body.Close()
	f := &fetched{url: normalize(resp.Request.URL), status: resp.StatusCode, header: resp.Header}
	if f.url == nil {
		return nil, errOffAddress
	}
	if resp.StatusCode == http.StatusOK && (anyType || text.Has(mediaType(resp.Header.Get("Content-Type"), f.url))) {
		if f.body, err = io.ReadAll(io.LimitReader(resp.Body, int64(maxBody)+1)); err != nil {
			return nil, redactErr(err)
		}
		if len(f.body) > maxBody {
			f.body, f.tooLarge = f.body[:maxBody], true
		}
	}
	return f, nil
}

// redactErr keeps a request's error free of anything a URL carried in its user part.
func redactErr(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		if u, perr := url.Parse(ue.URL); perr == nil {
			return fmt.Errorf("%s %s: %w", ue.Op, u.Redacted(), ue.Err)
		}
		return ue.Err
	}
	return err
}

// Test fetches the address.
func (w *Website) Test(ctx context.Context) (*TestResult, error) {
	f, err := w.get(ctx, w.pages, w.address, nil, MaxBody, false)
	if err != nil {
		return nil, &AddressError{Msg: fmt.Sprintf("%s didn't answer: %v", w.address.Redacted(), err)}
	}
	if err := statusError(w.address, f.status); err != nil {
		return nil, err
	}
	mt, _, _ := mime.ParseMediaType(f.header.Get("Content-Type"))
	return &TestResult{Status: f.status, MediaType: mt}, nil
}

func statusError(u *url.URL, status int) error {
	switch {
	case status >= 200 && status < 300 || status == http.StatusNotModified:
		return nil
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return &AddressError{Msg: fmt.Sprintf("%s answered %d %s: check the login", u.Redacted(), status, http.StatusText(status))}
	}
	return &AddressError{Msg: fmt.Sprintf("%s answered %d %s", u.Redacted(), status, http.StatusText(status))}
}

// robots reads robots.txt: none (4xx) allows everything, while a server error or no answer fails the crawl (RFC 9309).
func (w *Website) robots(ctx context.Context) (*robots, error) {
	u := *w.address
	u.Path, u.RawPath, u.RawQuery = "/robots.txt", "", ""
	f, err := w.get(ctx, w.origin, &u, nil, maxRobotsBody, true)
	if errors.Is(err, errOffAddress) {
		return &robots{}, nil
	} else if err != nil {
		return nil, &AddressError{Msg: fmt.Sprintf("%s didn't answer: %v", u.Redacted(), err)}
	}
	switch {
	case f.status == http.StatusOK:
		return parseRobots(f.body), nil
	case f.status >= 400 && f.status < 500:
		return &robots{}, nil
	case f.status >= 500:
		return nil, &AddressError{Msg: fmt.Sprintf("%s answered %d %s", u.Redacted(), f.status, http.StatusText(f.status))}
	}
	return &robots{}, nil
}

// crawl is one run's frontier: every URL queued once, at most limit of them.
type crawl struct {
	w      *Website
	robots *robots
	queue  []*url.URL
	seen   map[string]bool
	limit  int
}

func (c *crawl) add(u *url.URL) {
	n := normalize(u)
	if n == nil || !c.w.under(n) || len(c.seen) >= c.limit {
		return
	}
	p := n.RequestURI()
	if len(p) > MaxPathLen || c.seen[p] || !c.robots.allowed(p) {
		return
	}
	c.seen[p] = true
	c.queue = append(c.queue, n)
}

// Crawl fetches the address, the pages its sitemaps list and those its pages link to, breadth first, one request at a
// time, then the known pages nothing linked to. The address failing is an *AddressError; a context error returns
// what was reached so far with it.
func (w *Website) Crawl(ctx context.Context, opts CrawlOptions, yield func(*Page) error) (*CrawlResult, error) {
	res := &CrawlResult{}
	if opts.Cap <= 0 {
		return res, errors.New("no page cap")
	}
	rb, err := w.robots(ctx)
	if err != nil {
		return res, err
	}
	c := &crawl{w: w, robots: rb, seen: map[string]bool{}, limit: min(queuePerPage*opts.Cap, maxQueue)}
	c.add(w.address)
	if len(c.queue) == 0 {
		return res, &AddressError{Msg: fmt.Sprintf("robots.txt doesn't allow %s to read %s", UserAgent, w.address.Redacted())}
	}
	w.sitemaps(ctx, c)
	if err := ctx.Err(); err != nil {
		return res, err
	}
	yielded := map[string]bool{}
	seededKnown, first := false, true
	for {
		if len(c.queue) == 0 {
			if seededKnown {
				break
			}
			seededKnown = true
			paths := make([]string, 0, len(opts.Known))
			for p := range opts.Known {
				paths = append(paths, p)
			}
			slices.Sort(paths)
			for _, p := range paths {
				if u, err := w.address.Parse(p); err == nil {
					c.add(u)
				}
			}
			continue
		}
		u := c.queue[0]
		c.queue = c.queue[1:]
		p := u.RequestURI()
		known, isKnown := opts.Known[p]
		var kp *Known
		if isKnown {
			kp = &known
		}
		f, err := w.get(ctx, w.pages, u, kp, MaxBody, false)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return res, ctxErr
		}
		if first {
			first = false
			if err != nil {
				return res, &AddressError{Msg: fmt.Sprintf("%s didn't answer: %v", w.address.Redacted(), err)}
			} else if err := statusError(w.address, f.status); err != nil {
				return res, err
			}
		}
		page := w.page(u, f, err, kp)
		if page == nil || yielded[page.Path] {
			continue
		}
		if page.Path != p {
			if known, ok := opts.Known[page.Path]; ok && page.SHA256 == known.SHA256 && page.Err == "" {
				page.Unchanged = true
			}
			c.seen[page.Path] = true
		}
		yielded[page.Path] = true
		if page.MediaType == "text/html" && len(page.Body) > 0 {
			title, links := htmlPage(page.Body, f.url)
			for _, l := range links {
				c.add(l)
			}
			if page.Title == "" {
				page.Title = title
			}
		}
		if page.Unchanged {
			page.Body, page.Title, page.MediaType = nil, "", ""
		} else if page.Err == "" && page.Title == "" {
			page.Title = fallbackTitle(page)
		}
		if err := yield(page); err != nil {
			return res, err
		}
		if res.Pages++; res.Pages >= opts.Cap {
			res.Capped, res.Complete = true, true
			return res, nil
		}
	}
	res.Complete = true
	return res, nil
}

// page is what a fetch gives the server, nil for one it doesn't keep: gone, not text, or failed before it was known.
func (w *Website) page(u *url.URL, f *fetched, err error, known *Known) *Page {
	failed := func(reason string) *Page {
		if known == nil {
			return nil
		}
		return &Page{Path: u.RequestURI(), URL: u.String(), Err: reason}
	}
	switch {
	case errors.Is(err, errOffAddress):
		return failed(errOffAddress.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return failed("didn't answer in time")
	case err != nil:
		return failed("couldn't be fetched")
	case f.status == http.StatusNotModified && known != nil:
		return &Page{Path: u.RequestURI(), URL: u.String(), Unchanged: true}
	case f.status == http.StatusNotFound || f.status == http.StatusGone:
		return nil
	case f.status != http.StatusOK:
		return failed(fmt.Sprintf("answered %d %s", f.status, http.StatusText(f.status)))
	}
	mt := mediaType(f.header.Get("Content-Type"), f.url)
	if !text.Has(mt) {
		return nil
	}
	if f.tooLarge {
		return failed(fmt.Sprintf("larger than %d MiB", MaxBody/1024/1024))
	}
	body := toUTF8(f.body, f.header.Get("Content-Type"))
	sum := sha256.Sum256(body)
	page := &Page{
		Path: f.url.RequestURI(), URL: f.url.String(), MediaType: mt, Body: body, SHA256: hex.EncodeToString(sum[:]),
		ETag: f.header.Get("ETag"), LastModified: f.header.Get("Last-Modified"),
	}
	if len(page.ETag) > 255 {
		page.ETag = ""
	}
	if len(page.LastModified) > 64 {
		page.LastModified = ""
	}
	if known != nil && known.SHA256 == page.SHA256 && page.Path == u.RequestURI() {
		page.Unchanged = true
	}
	if mt == "text/markdown" {
		page.Title = markdownTitle(body)
	}
	return page
}

// sitemaps queues the pages listed by the sitemaps robots.txt names on the address's host and by sitemap.xml in the
// address's folder; an index is followed one level deep.
func (w *Website) sitemaps(ctx context.Context, c *crawl) {
	var list []*url.URL
	seen := map[string]bool{}
	addSitemap := func(raw string) {
		u, err := w.address.Parse(raw)
		if n := normalize(u); err == nil && n != nil && n.Scheme == w.address.Scheme && n.Host == w.address.Host && !seen[n.String()] && len(seen) < maxSitemaps {
			seen[n.String()] = true
			list = append(list, n)
		}
	}
	for _, s := range c.robots.sitemaps {
		addSitemap(s)
	}
	addSitemap(w.folder + "sitemap.xml")
	for depth := 0; depth < 2 && len(list) > 0; depth++ {
		next := list
		list = nil
		for _, s := range next {
			if ctx.Err() != nil {
				return
			}
			f, err := w.get(ctx, w.origin, s, nil, maxRobotsBody, true)
			if err != nil || f.status != http.StatusOK {
				continue
			}
			pages, sitemaps := parseSitemap(f.body, c.limit)
			for _, p := range pages {
				if u, err := s.Parse(p); err == nil {
					c.add(u)
				}
			}
			if depth == 0 {
				for _, next := range sitemaps {
					if u, err := s.Parse(next); err == nil {
						addSitemap(u.String())
					}
				}
			}
		}
	}
}

// mediaType is a page's type from its Content-Type, Markdown also by its name when the server says text or bytes.
func mediaType(contentType string, u *url.URL) string {
	mt, _, _ := mime.ParseMediaType(contentType)
	switch mt {
	case "text/x-markdown":
		return "text/markdown"
	case "application/xhtml+xml":
		return "text/html"
	case "", "text/plain", "application/octet-stream":
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".md", ".markdown":
			return "text/markdown"
		case ".txt":
			return "text/plain"
		}
	}
	return mt
}

// toUTF8 decodes a text in another charset its Content-Type names; the extractors read UTF-8.
func toUTF8(body []byte, contentType string) []byte {
	_, params, _ := mime.ParseMediaType(contentType)
	label := strings.ToLower(params["charset"])
	if label == "" || label == "utf-8" || label == "utf8" || label == "us-ascii" {
		return body
	}
	if enc, _ := charset.Lookup(label); enc != nil {
		if out, err := enc.NewDecoder().Bytes(body); err == nil {
			return out
		}
	}
	return body
}

// htmlPage reads a page's title and the links it follows, resolved against its address or its <base>.
func htmlPage(body []byte, base *url.URL) (string, []*url.URL) {
	z := html.NewTokenizer(bytes.NewReader(body))
	var title strings.Builder
	var hrefs []string
	inTitle, titleDone := false, false
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			links := make([]*url.URL, 0, len(hrefs))
			for _, h := range hrefs {
				if u, err := base.Parse(strings.TrimSpace(h)); err == nil {
					links = append(links, u)
				}
			}
			return cutTitle(strings.Join(strings.Fields(title.String()), " ")), links
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			a := atom.Lookup(name)
			if a == atom.Title && !titleDone {
				inTitle = true
			}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				if string(k) != "href" {
					continue
				}
				switch a {
				case atom.A, atom.Area:
					hrefs = append(hrefs, string(v))
				case atom.Base:
					if u, err := base.Parse(strings.TrimSpace(string(v))); err == nil {
						base = u
					}
				}
			}
		case html.EndTagToken:
			if name, _ := z.TagName(); atom.Lookup(name) == atom.Title && inTitle {
				inTitle, titleDone = false, true
			}
		case html.TextToken:
			if inTitle && title.Len() < 4*titleMax {
				title.Write(z.Text())
			}
		}
	}
}

func markdownTitle(body []byte) string {
	for line := range strings.SplitSeq(string(body[:min(len(body), 64*1024)]), "\n") {
		if t, ok := strings.CutPrefix(strings.TrimSpace(line), "# "); ok {
			return cutTitle(strings.TrimSpace(t))
		}
	}
	return ""
}

func fallbackTitle(p *Page) string {
	u, err := url.Parse(p.URL)
	if err != nil {
		return cutTitle(p.Path)
	}
	if name := path.Base(u.Path); name != "/" && name != "." {
		if unescaped, err := url.PathUnescape(name); err == nil {
			name = unescaped
		}
		return cutTitle(name)
	}
	return cutTitle(u.Host)
}

func cutTitle(s string) string {
	s = strings.ToValidUTF8(s, "")
	if len(s) <= titleMax {
		return s
	}
	cut := titleMax
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
