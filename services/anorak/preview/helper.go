// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package preview

import (
	"bufio"
	"bytes"
	"errors"
	"html/template"
	"io"
	"mime"
	"net/http"
	"path"
	"strings"

	"gitea.dev/modules/log"
	"gitea.dev/modules/public"
)

// The helper (docs/anorak/agents.md, "The proxy"): a script the proxy adds to the app's pages, which tells the task
// page where the app is and draws its picture.

const (
	helperPath   = "/__anorak/helper.js"
	helperSource = "web_src/js/preview-helper.ts"
	maxPageHead  = 64 * 1024 // how far into a page its <head> is looked for
)

// serveHelper answers the helper itself, never the app's.
func serveHelper(w http.ResponseWriter, r *http.Request, a *address) {
	on, err := SwitchedOn(r.Context(), a.repoID)
	file := public.AssetFile(helperSource) // "" without a build
	if err != nil || !on || file == "" || !safeMethod(r.Method) {
		http.NotFound(w, r)
		return
	}
	f, err := http.FS(public.AssetFS()).Open(path.Join("assets", file))
	if err != nil {
		log.Error("preview: opening the helper %s failed: %v", file, err)
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/javascript; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", `"`+path.Base(file)+`"`) // the name carries the build's hash
	http.ServeContent(w, r, "", info.ModTime(), f)
}

// pageLoad reports whether a request loads a page into a frame or a tab, not something a page fetches. Browsers send no
// fetch metadata over plain HTTP, but say Upgrade-Insecure-Requests on page loads only.
func pageLoad(r *http.Request) bool {
	if mode := r.Header.Get("Sec-Fetch-Mode"); mode != "" {
		return mode == "navigate"
	}
	return r.Header.Get("Upgrade-Insecure-Requests") == "1"
}

// addHelper adds the helper to an app's answer when it is a page, as it streams, and lets the app's own policy load it.
func addHelper(res *http.Response, a *address) {
	h := res.Header
	mediaType, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mediaType != "text/html" || strings.HasPrefix(strings.ToLower(params["charset"]), "utf-16") ||
		!pageLoad(res.Request) || res.Request.Method == http.MethodHead || res.ContentLength == 0 || h.Get("Content-Encoding") != "" {
		return
	}
	switch res.StatusCode {
	case http.StatusSwitchingProtocols, http.StatusNoContent, http.StatusPartialContent, http.StatusNotModified:
		return
	}
	nonce := randomHex(16)
	policies := h.Values(contentSecurity)
	h.Del(contentSecurity)
	for _, p := range policies {
		h.Add(contentSecurity, eachPolicy(p, func(ds []string) []string { return allowHelper(ds, a.origin()+helperPath, nonce) }))
	}
	h.Del("Content-Length")
	res.ContentLength = -1
	tag := `<script src="` + helperPath + `" data-anorak="` + template.HTMLEscapeString(anorakOrigin()) + `" nonce="` + nonce + `"></script>`
	res.Body = &helpedPage{body: res.Body, tag: tag}
}

// helpedPage is an app's page with the helper in it, read only once the browser is sent it.
type helpedPage struct {
	body io.ReadCloser
	tag  string
	r    io.Reader
}

func (p *helpedPage) Read(b []byte) (int, error) {
	if p.r == nil {
		p.r = withHelper(p.body, p.tag)
	}
	return p.r.Read(b)
}

func (p *helpedPage) Close() error { return p.body.Close() }

// withHelper puts the tag at the start of a page's head: after the doctype, or the page would be drawn as an old one. It
// waits for no more of the page than says where that is.
func withHelper(body io.Reader, tag string) io.Reader {
	head := &pageHead{page: bufio.NewReaderSize(body, maxPageHead)}
	at := head.start()
	if at < 0 {
		tag, at = "", 0
	}
	before := make([]byte, at)
	_, _ = io.ReadFull(head.page, before) // all of it is in the buffer
	readers := []io.Reader{bytes.NewReader(before), strings.NewReader(tag)}
	if head.err != nil { // what the buffer holds is the last of the page
		return io.MultiReader(append(readers, io.LimitReader(head.page, int64(head.page.Buffered())), failedReader{head.err})...)
	}
	return io.MultiReader(append(readers, head.page)...)
}

type failedReader struct{ err error }

func (r failedReader) Read([]byte) (int, error) { return 0, r.err }

// pageHead looks ahead into a page, a byte at a time, as far as its buffer goes.
type pageHead struct {
	page *bufio.Reader
	err  error // reading the page ended, with io.EOF or a failure
}

// at is the page's byte i, or 0 past what can be looked at.
func (p *pageHead) at(i int) byte {
	b, err := p.page.Peek(i + 1)
	if i < len(b) {
		return b[i]
	}
	if err != nil && !errors.Is(err, bufio.ErrBufferFull) && p.err == nil {
		p.err = err
	}
	return 0
}

// has reports whether the page goes on with s at i, whatever its case.
func (p *pageHead) has(i int, s string) bool {
	for k := range len(s) {
		c := p.at(i + k)
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != s[k] {
			return false
		}
	}
	return true
}

// after is where the page goes on after the next s from i, or -1.
func (p *pageHead) after(i int, s string) int {
	for ; p.at(i) != 0; i++ {
		if p.has(i, s) {
			return i + len(s)
		}
	}
	return -1
}

// afterComment is where the page goes on after the comment at i, or -1. Browsers end one at --!> and right at <!--> too.
func (p *pageHead) afterComment(i int) int {
	for k := i + 2; p.at(k) != 0; k++ {
		if p.has(k, "-->") {
			return k + 3
		}
		if k >= i+4 && p.has(k, "--!>") {
			return k + 4
		}
	}
	return -1
}

// afterTag is where the page goes on after the start tag name at i, or -1 when another tag is there.
func (p *pageHead) afterTag(i int, name string) int {
	if !p.has(i, "<"+name) || !strings.ContainsRune(" \t\r\n\f/>", rune(p.at(i+1+len(name)))) {
		return -1
	}
	var quote byte
	for i += 1 + len(name); ; i++ {
		switch c := p.at(i); {
		case c == 0:
			return -1
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '>':
			return i + 1
		}
	}
}

// start is where the page's head starts, after the doctype and what may stand before the head, or -1 for UTF-16.
func (p *pageHead) start() int {
	i := 0
	if p.has(0, "\xfe\xff") || p.has(0, "\xff\xfe") {
		return -1
	}
	if p.has(0, "\xef\xbb\xbf") {
		i = 3
	}
	for {
		next := -1
		switch c := p.at(i); {
		case strings.IndexByte(" \t\r\n\f", c) >= 0:
			next = i + 1
		case c != '<':
		case p.has(i, "<!--"):
			next = p.afterComment(i)
		case p.has(i, "<!"):
			next = p.after(i, ">")
		default:
			if next = p.afterTag(i, "head"); next >= 0 {
				return next
			}
			next = p.afterTag(i, "html")
		}
		if next < 0 {
			return i
		}
		i = next
	}
}

// allowHelper adds the helper to the directive of a policy that decides over scripts, if one does: by its address, as a
// nonce would switch off the app's 'unsafe-inline', or by the nonce where 'strict-dynamic' already does and makes
// addresses count for nothing. What default-src allows scripts gets a directive of its own, so nothing else changes.
func allowHelper(directives []string, address, nonce string) []string {
	at := -1
	for _, name := range []string{"script-src-elem", "script-src", "default-src"} {
		if at = directiveIndex(directives, name); at >= 0 {
			break
		}
	}
	if at < 0 {
		return directives
	}
	fields := strings.Fields(directives[at])
	allowed, source := fields[:1:1], address
	for _, f := range fields[1:] {
		if strings.EqualFold(f, "'strict-dynamic'") {
			source = "'nonce-" + nonce + "'"
		}
		if !strings.EqualFold(f, "'none'") { // 'none' counts only alone
			allowed = append(allowed, f)
		}
	}
	if strings.EqualFold(allowed[0], "default-src") {
		return append(directives, strings.Join(append([]string{"script-src-elem"}, append(allowed[1:], source)...), " "))
	}
	directives[at] = strings.Join(append(allowed, source), " ")
	return directives
}

func directiveIndex(directives []string, name string) int {
	for i, d := range directives {
		if n, _, _ := strings.Cut(d, " "); strings.EqualFold(n, name) {
			return i // the first of a name counts
		}
	}
	return -1
}

// eachPolicy changes the directives of each policy of a header, dropping a policy left with none.
func eachPolicy(header string, change func([]string) []string) string {
	var policies []string
	for policy := range strings.SplitSeq(header, ",") {
		var directives []string
		for d := range strings.SplitSeq(policy, ";") {
			if d = strings.Join(strings.Fields(d), " "); d != "" {
				directives = append(directives, d)
			}
		}
		if directives = change(directives); len(directives) > 0 {
			policies = append(policies, strings.Join(directives, "; "))
		}
	}
	return strings.Join(policies, ", ")
}
