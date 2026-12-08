// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/anorak/docs/text"
)

// A Kiwix library (kiwix-serve) is a live kind: searched through its own full-text search, one call per chosen book,
// and read page by page, with nothing kept but the book list.

const (
	KindKiwix = "kiwix"

	KiwixMaxBooks  = 20          // chosen books a source searches
	KiwixLiveCalls = 4           // calls to libraries at once, per instance
	KiwixMaxAnswer = 1024 * 1024 // an answer of a library, read at most

	kiwixProbe = 20 // hits asked at once while looking for where a book really ends
)

var (
	KiwixCallTimeout = 15 * time.Second // tests shorten it

	kiwixCalls = make(chan struct{}, KiwixLiveCalls)

	// ErrKiwixNotFound is a book or page the library doesn't have (any more).
	ErrKiwixNotFound = errors.New("not in the library (any more)")

	kiwixID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
)

// Book is a book of a library's catalog. Content is the ID its pages and searches go by, which changes when the
// library is updated; Name stays.
type Book struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Articles int64  `json:"articles"`
	Content  string `json:"content"`
}

// Mark is a piece of a library's snippet: Match for the words it marked.
type Mark struct {
	Text  string
	Match bool
}

// Hit is a page a book's search found: Rank is its place in that book's own order, Path the page's path within the
// book, as its links escape it.
type Hit struct {
	Book    *Book
	Rank    int
	Title   string
	Path    string
	URL     string
	Snippet []Mark
}

// LiveResult is a stretch of a library's merged search. Totals are each book's estimate by content ID, which the
// caller hands back with the next stretch of the same search.
type LiveResult struct {
	Total  int
	Hits   []*Hit
	Totals map[string]int
}

// BookError is a book whose call failed: a search fails whole, never answering as if the book had nothing.
type BookError struct {
	Book *Book
	Err  error
}

func (e *BookError) Error() string { return fmt.Sprintf("its book %s: %v", e.Book.Title, e.Err) }

func (e *BookError) Unwrap() error { return e.Err }

// Kiwix is a library at an address, which may have a path (kiwix-serve --urlRootLocation).
type Kiwix struct {
	address *url.URL
	client  *http.Client
}

// NewKiwix builds the adapter on client, whose transport the caller chose (the egress policy's in the server).
func NewKiwix(address string, client *http.Client) (*Kiwix, error) {
	u, err := ParseAddress(address)
	if err != nil {
		return nil, err
	}
	u.RawQuery, u.ForceQuery = "", false
	if !strings.HasSuffix(u.Path, "/") {
		u.Path, u.RawPath = u.Path+"/", ""
	}
	k := &Kiwix{address: u}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	k.client = &http.Client{Transport: &loginTransport{base: base, under: k.under}, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > maxRedirects {
			return fmt.Errorf("more than %d redirects", maxRedirects)
		}
		if n := normalize(req.URL); n == nil || !k.under(n) {
			return errOffAddress
		}
		return nil
	}}
	return k, nil
}

func (k *Kiwix) under(u *url.URL) bool {
	if u.Scheme != k.address.Scheme || u.Host != k.address.Host || strings.Contains(u.Path, `\`) {
		return false
	}
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return strings.HasPrefix(u.Path, k.address.Path)
}

// ContentURL is the address of a book's page.
func (k *Kiwix) ContentURL(content, path string) string {
	u, err := k.address.Parse("content/" + content + "/" + path)
	if err != nil {
		return k.address.String()
	}
	return u.String()
}

// get reads an answer of the library within KiwixCallTimeout, at most KiwixLiveCalls at once per instance.
func (k *Kiwix) get(ctx context.Context, rel string, query url.Values) (*url.URL, string, []byte, error) {
	u, err := k.address.Parse(rel)
	if err != nil {
		return nil, "", nil, err
	}
	u.RawQuery = query.Encode()
	select {
	case kiwixCalls <- struct{}{}:
	case <-ctx.Done():
		return nil, "", nil, ctx.Err()
	}
	defer func() { <-kiwixCalls }()
	callCtx, cancel := context.WithTimeout(ctx, KiwixCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", nil, err
	}
	resp, err := k.client.Do(req)
	if err != nil {
		return nil, "", nil, k.callErr(ctx, callCtx, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return nil, "", nil, ErrKiwixNotFound
	case resp.StatusCode != http.StatusOK:
		return nil, "", nil, fmt.Errorf("it answered %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, KiwixMaxAnswer+1))
	if err != nil {
		return nil, "", nil, k.callErr(ctx, callCtx, err)
	}
	if len(body) > KiwixMaxAnswer {
		return nil, "", nil, fmt.Errorf("its answer is over %d KiB", KiwixMaxAnswer/1024)
	}
	return normalize(resp.Request.URL), resp.Header.Get("Content-Type"), body, nil
}

// callErr says why a call failed without the address, which a reader of the error may not know.
func (k *Kiwix) callErr(ctx, callCtx context.Context, err error) error {
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case callCtx.Err() != nil:
		return fmt.Errorf("no answer within %s", KiwixCallTimeout)
	case errors.Is(err, errOffAddress):
		return errOffAddress
	}
	if ue, ok := errors.AsType[*url.Error](err); ok {
		err = ue.Err
	}
	return fmt.Errorf("no answer: %v", err)
}

type opdsFeed struct {
	Entries []struct {
		Title    string `xml:"title"`
		Name     string `xml:"name"`
		Articles int64  `xml:"articleCount"`
		Links    []struct {
			Type string `xml:"type,attr"`
			Href string `xml:"href,attr"`
		} `xml:"link"`
	} `xml:"entry"`
}

// Catalog reads the library's books, in its own order.
func (k *Kiwix) Catalog(ctx context.Context) ([]*Book, error) {
	_, _, body, err := k.get(ctx, "catalog/v2/entries", url.Values{"count": {"-1"}})
	if errors.Is(err, ErrKiwixNotFound) {
		return nil, &AddressError{Msg: "the address has no Kiwix catalog (catalog/v2/entries): give the library's own address"}
	} else if err != nil {
		return nil, &AddressError{Msg: err.Error()}
	}
	var feed opdsFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, &AddressError{Msg: "the address answered something other than a Kiwix catalog"}
	}
	books := make([]*Book, 0, len(feed.Entries))
	seen := map[string]bool{}
	for _, e := range feed.Entries {
		content := ""
		for _, l := range e.Links {
			if c := contentOf(l.Href); c != "" && (content == "" || strings.HasPrefix(l.Type, "text/html")) {
				content = c
			}
		}
		name := strings.TrimSpace(e.Name)
		if name == "" {
			name = content
		}
		if content == "" || !kiwixID.MatchString(name) || seen[name] {
			continue
		}
		seen[name] = true
		books = append(books, &Book{Name: name, Title: cutTitle(strings.Join(strings.Fields(e.Title), " ")), Articles: max(e.Articles, 0), Content: content})
	}
	return books, nil
}

// contentOf is the content ID of a link to a book's pages (…/content/<id> or …/content/<id>/<path>), "" for another.
func contentOf(href string) string {
	u, err := url.Parse(href)
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(u.Path, "/content/")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, "/")
	if !kiwixID.MatchString(id) {
		return ""
	}
	return id
}

// Test reads the catalog.
func (k *Kiwix) Test(ctx context.Context) (*TestResult, error) {
	books, err := k.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	return &TestResult{Status: http.StatusOK, MediaType: "application/atom+xml", Books: len(books), Library: true}, nil
}

type searchFeed struct {
	Channel struct {
		Total int `xml:"totalResults"`
		Items []struct {
			Title string `xml:"title"`
			Link  string `xml:"link"`
			Desc  struct {
				Inner string `xml:",innerxml"`
			} `xml:"description"`
		} `xml:"item"`
	} `xml:"channel"`
}

// searchBook reads n of a book's hits from its start-th (from 0) on, with the book's estimate of its total. kiwix-serve
// counts start from 0 too (its answer's startIndex).
func (k *Kiwix) searchBook(ctx context.Context, b *Book, pattern string, start, n int) (int, []*Hit, error) {
	_, _, body, err := k.get(ctx, "search", url.Values{
		"content": {b.Content}, "pattern": {pattern}, "format": {"xml"}, "start": {strconv.Itoa(start)}, "pageLength": {strconv.Itoa(n)},
	})
	if err != nil {
		return 0, nil, err
	}
	var feed searchFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return 0, nil, errors.New("it answered something other than search results")
	}
	hits := make([]*Hit, 0, len(feed.Channel.Items))
	for i, item := range feed.Channel.Items {
		if i >= n {
			break
		}
		p := k.pathOf(strings.TrimSpace(item.Link))
		if p == "" {
			continue
		}
		hits = append(hits, &Hit{
			Book: b, Rank: start + i, Title: cutTitle(strings.Join(strings.Fields(item.Title), " ")), Path: p,
			URL: k.ContentURL(b.Content, p), Snippet: kiwixSnippet(item.Desc.Inner),
		})
	}
	if len(hits) == 0 {
		return feed.Channel.Total, hits, nil
	}
	return max(feed.Channel.Total, start+len(hits)), hits, nil
}

// pathOf is a search hit's page path within its book, escaped as the link has it, "" when it isn't one.
func (k *Kiwix) pathOf(link string) string {
	u, err := url.Parse(link)
	if err != nil {
		return ""
	}
	_, rest, ok := strings.Cut(u.EscapedPath(), "/content/")
	if !ok {
		return ""
	}
	_, p, _ := strings.Cut(rest, "/")
	if !ValidKiwixPath(p) {
		return ""
	}
	return p
}

// ValidKiwixPath reports whether p is a page path within a book that stays within it.
func ValidKiwixPath(p string) bool {
	if p == "" || len(p) > MaxPathLen || strings.ContainsAny(p, "?#\\") || strings.HasPrefix(p, "/") {
		return false
	}
	plain, err := url.PathUnescape(p)
	if err != nil || strings.ContainsAny(plain, "\\\x00") {
		return false
	}
	for seg := range strings.SplitSeq(plain, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

var (
	snippetTag = regexp.MustCompile(`(?is)<(/?)([a-z]+)[^>]*>`)
	spaceRun   = regexp.MustCompile(`\s+`)
)

// kiwixSnippet reads a snippet's text and its <b> marks, escaped in the feed or not.
func kiwixSnippet(inner string) []Mark {
	if strings.Contains(inner, "&lt;") {
		inner = html.UnescapeString(inner)
	}
	var marks []Mark
	match := false
	add := func(s string) {
		if s = spaceRun.ReplaceAllString(html.UnescapeString(s), " "); s == "" {
			return
		}
		if n := len(marks); n > 0 && marks[n-1].Match == match {
			marks[n-1].Text += s
			return
		}
		marks = append(marks, Mark{Text: s, Match: match})
	}
	at := 0
	for _, m := range snippetTag.FindAllStringSubmatchIndex(inner, -1) {
		add(inner[at:m[0]])
		at = m[1]
		if strings.EqualFold(inner[m[4]:m[5]], "b") {
			match = inner[m[2]:m[3]] == ""
		}
	}
	add(inner[at:])
	if len(marks) > 0 {
		marks[0].Text = strings.TrimLeft(marks[0].Text, " ")
		marks[len(marks)-1].Text = strings.TrimRight(marks[len(marks)-1].Text, " ")
	}
	return slices.DeleteFunc(marks, func(m Mark) bool { return m.Text == "" })
}

// Search merges the books' own searches: their hits interleaved round by round, each book's order kept, the
// stretch from the skip-th merged hit on, limit of them. The offsets of the books follow from skip and each book's
// total (totals, an earlier stretch's Totals, kept even when the book now reports another; unknown ones are asked); a
// book that runs out sooner than its total said is asked again with what it has. Any book failing fails the search.
func (k *Kiwix) Search(ctx context.Context, books []*Book, pattern string, skip, limit int, totals map[string]int) (*LiveResult, error) {
	if len(books) > KiwixMaxBooks {
		books = books[:KiwixMaxBooks]
	}
	known := map[string]int{}
	for _, b := range books {
		if t, ok := totals[b.Content]; ok {
			known[b.Content] = t
		}
	}
	type got struct {
		start int
		hits  []*Hit
	}
	fetched := map[string]*got{}
	limits := func() []int {
		l := make([]int, len(books))
		for i, b := range books {
			l[i] = -1
			if t, ok := known[b.Content]; ok {
				l[i] = t
			}
		}
		return l
	}
	covers := func(g *got, from, to int) bool { return g != nil && g.start <= from && to <= g.start+len(g.hits) }
	seen := map[string]int{}     // hits a book surely has: the last rank it answered, plus one
	end := map[string]int{}      // where a book surely runs out
	probe := map[string]int{}    // a book that ran out at this rank, with no hit seen right below it yet
	for range 2*len(books) + 2 { // a book found running out early moves the others once more
		l := limits()
		from, to := roundRobinOffsets(l, skip), roundRobinOffsets(l, skip+limit)
		type call struct {
			book     *Book
			start, n int
			total    int
			hits     []*Hit
			err      error
		}
		var calls []*call
		for i, b := range books {
			if at, ok := probe[b.Content]; ok { // its estimate was too high: find where it really ends
				start := max(seen[b.Content], at-kiwixProbe)
				calls = append(calls, &call{book: b, start: start, n: at - start})
				continue
			}
			_, hasTotal := known[b.Content]
			if to[i] > from[i] && !covers(fetched[b.Content], from[i], to[i]) || !hasTotal {
				calls = append(calls, &call{book: b, start: from[i], n: max(to[i]-from[i], 1)})
			}
		}
		if len(calls) == 0 {
			break
		}
		var wg sync.WaitGroup
		for _, c := range calls {
			wg.Go(func() { c.total, c.hits, c.err = k.searchBook(ctx, c.book, pattern, c.start, c.n) })
		}
		wg.Wait()
		for _, c := range calls {
			if c.err != nil {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return nil, &BookError{Book: c.book, Err: c.err}
			}
			id := c.book.Content
			delete(probe, id)
			if len(c.hits) > 0 {
				seen[id] = max(seen[id], c.start+len(c.hits))
			}
			_, pinned := totals[id] // an earlier stretch's total stays, so its pages keep their allocation
			switch {
			case len(c.hits) == c.n && pinned:
			case len(c.hits) == c.n:
				known[id] = max(c.total, seen[id])
				if e, ok := end[id]; ok {
					known[id] = min(known[id], e)
				}
			case len(c.hits) > 0 || seen[id] >= c.start: // it ran out right here
				end[id] = c.start + len(c.hits)
				known[id] = end[id]
			default: // it ran out somewhere before
				end[id], known[id], probe[id] = c.start, c.start, c.start
			}
			fetched[id] = &got{start: c.start, hits: c.hits}
		}
	}
	l := limits()
	from, to := roundRobinOffsets(l, skip), roundRobinOffsets(l, skip+limit)
	res := &LiveResult{Totals: known}
	for i, b := range books {
		res.Total += max(l[i], 0)
		g := fetched[b.Content]
		if g == nil {
			continue
		}
		for _, h := range g.hits {
			if h.Rank >= from[i] && h.Rank < to[i] {
				res.Hits = append(res.Hits, h)
			}
		}
	}
	order := map[*Book]int{}
	for i, b := range books {
		order[b] = i
	}
	slices.SortStableFunc(res.Hits, func(a, b *Hit) int {
		if a.Rank != b.Rank {
			return a.Rank - b.Rank
		}
		return order[a.Book] - order[b.Book]
	})
	return res, nil
}

// roundRobinOffsets is how many hits of each book the first n merged hits hold, taking one of each book in turn, in
// book order, while it has any: limits are the books' totals, -1 for one not known, which never runs out.
func roundRobinOffsets(limits []int, n int) []int {
	off := make([]int, len(limits))
	if n <= 0 || len(limits) == 0 {
		return off
	}
	upTo := func(level int) int { // merged hits in the first level rounds
		sum := 0
		for _, l := range limits {
			if l < 0 || l > level {
				sum += level
			} else {
				sum += l
			}
			if sum > n {
				return sum
			}
		}
		return sum
	}
	lo, hi := 0, n
	for lo < hi {
		if mid := (lo + hi + 1) / 2; upTo(mid) <= n {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	rest := n - upTo(lo)
	for i, l := range limits {
		off[i] = lo
		if l >= 0 && l < lo {
			off[i] = l
		}
		if (l < 0 || l > lo) && rest > 0 {
			off[i]++
			rest--
		}
	}
	return off
}

// LivePage is a book's page read live.
type LivePage struct {
	URL       string
	Title     string
	MediaType string
	Body      []byte
}

// Read reads a book's page; redirects stay under the address.
func (k *Kiwix) Read(ctx context.Context, content, path string) (*LivePage, error) {
	if !kiwixID.MatchString(content) || !ValidKiwixPath(path) {
		return nil, ErrKiwixNotFound
	}
	final, contentType, body, err := k.get(ctx, "content/"+content+"/"+path, nil)
	if err != nil {
		return nil, err
	}
	if final == nil {
		return nil, errOffAddress
	}
	p := &LivePage{URL: final.String(), MediaType: mediaType(contentType, final), Body: toUTF8(body, contentType)}
	if !text.Has(p.MediaType) {
		return p, nil
	}
	if p.MediaType == "text/html" {
		p.Title, _ = htmlPage(p.Body, final)
	}
	return p, nil
}
