// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package source

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeBook is a book of fakeLibrary: hits pages whose titles its search answers in this order.
type fakeBook struct {
	name, title, content string
	hits                 []string
	total                int // what its search says, len(hits) when 0
	fail, slow           bool
}

// fakeLibrary is a kiwix-serve under a root location, answering the catalog, searches and pages.
type fakeLibrary struct {
	mu    sync.Mutex
	root  string
	books []*fakeBook
	asked []string
	srv   *httptest.Server
}

func newFakeLibrary(t *testing.T, root string, books ...*fakeBook) *fakeLibrary {
	l := &fakeLibrary{root: root, books: books}
	l.srv = httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(l.srv.Close)
	return l
}

func (l *fakeLibrary) address() string { return l.srv.URL + l.root }

func (l *fakeLibrary) book(content string) *fakeBook {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range l.books {
		if b.content == content {
			return b
		}
	}
	return nil
}

func (l *fakeLibrary) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	l.asked = append(l.asked, r.URL.RequestURI())
	l.mu.Unlock()
	p, ok := strings.CutPrefix(r.URL.Path, l.root)
	switch {
	case !ok:
		http.NotFound(w, r)
	case p == "catalog/v2/entries":
		w.Header().Set("Content-Type", "application/atom+xml")
		fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opds="https://specs.opds.io/opds-1.2">`)
		l.mu.Lock()
		for i, b := range l.books {
			fmt.Fprintf(w, `<entry><id>urn:uuid:%d</id><title>%s</title><name>%s</name><articleCount>%d</articleCount>`+
				`<link rel="http://opds-spec.org/acquisition/open-access" type="application/x-zim" href="https://download.example.com/%s.zim"/>`+
				`<link type="text/html" href="%scontent/%s"/></entry>`, i, html.EscapeString(b.title), b.name, len(b.hits)*100, b.content, l.root, b.content)
		}
		l.mu.Unlock()
		fmt.Fprint(w, `</feed>`)
	case p == "search":
		b := l.book(r.URL.Query().Get("content"))
		switch {
		case b == nil:
			http.Error(w, "No such book", http.StatusNotFound)
			return
		case b.fail:
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		case b.slow:
			<-r.Context().Done()
			return
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		n, _ := strconv.Atoi(r.URL.Query().Get("pageLength"))
		total := b.total
		if total == 0 {
			total = len(b.hits)
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		fmt.Fprintf(w, `<rss version="2.0" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/"><channel><title>Search</title><opensearch:totalResults>%d</opensearch:totalResults>`, total)
		for i := start; i < min(start+n, len(b.hits)); i++ {
			slug := strings.ReplaceAll(b.hits[i], " ", "_")
			fmt.Fprintf(w, `<item><title>%s</title><link>%scontent/%s/A/%s</link><description>...the &lt;b&gt;%s&lt;/b&gt; page...</description><book><title>%s</title></book></item>`,
				html.EscapeString(b.hits[i]), l.root, b.content, slug, html.EscapeString(r.URL.Query().Get("pattern")), html.EscapeString(b.title))
		}
		fmt.Fprint(w, `</channel></rss>`)
	case strings.HasPrefix(p, "content/"):
		content, page, _ := strings.Cut(strings.TrimPrefix(p, "content/"), "/")
		if l.book(content) == nil || page == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprintf(w, `<html><head><title>%s</title></head><body><p>The page %s.</p></body></html>`, html.EscapeString(page), html.EscapeString(page))
	default:
		http.NotFound(w, r)
	}
}

func hitTitles(hits []*Hit) []string {
	titles := make([]string, len(hits))
	for i, h := range hits {
		titles[i] = h.Title
	}
	return titles
}

func TestKiwixCatalogAndRead(t *testing.T) {
	lib := newFakeLibrary(t, "/lib/",
		&fakeBook{name: "devdocs_en_go", title: "Go Docs", content: "devdocs_en_go_2026-10", hits: []string{"context"}},
		&fakeBook{name: "bad name!", title: "Skipped", content: "bad_2026-10"},
	)
	k, err := NewKiwix(lib.address()[:len(lib.address())-1], http.DefaultClient) // the root location without its slash
	require.NoError(t, err)
	books, err := k.Catalog(t.Context())
	require.NoError(t, err)
	require.Len(t, books, 1)
	assert.Equal(t, Book{Name: "devdocs_en_go", Title: "Go Docs", Articles: 100, Content: "devdocs_en_go_2026-10"}, *books[0])

	lib.mu.Lock()
	lib.books[0].content = "devdocs_en_go_2026-11" // the library was updated
	lib.mu.Unlock()
	books, err = k.Catalog(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "devdocs_en_go_2026-11", books[0].Content)

	res, err := k.Test(t.Context())
	require.NoError(t, err)
	assert.Equal(t, 1, res.Books)
	assert.True(t, res.Library)

	page, err := k.Read(t.Context(), "devdocs_en_go_2026-11", "A/context")
	require.NoError(t, err)
	assert.Equal(t, "A/context", page.Title)
	assert.Equal(t, lib.address()+"content/devdocs_en_go_2026-11/A/context", page.URL)
	assert.Contains(t, string(page.Body), "The page A/context.")
	for _, p := range []string{"../catalog", "A/%2e%2e/x", "A/x?y", "/A/x"} {
		_, err := k.Read(t.Context(), "devdocs_en_go_2026-11", p)
		assert.ErrorIs(t, err, ErrKiwixNotFound, p)
	}
	_, err = k.Read(t.Context(), "devdocs_en_go_2026-10", "A/context")
	assert.ErrorIs(t, err, ErrKiwixNotFound, "an old content ID")
}

func TestKiwixSearch(t *testing.T) {
	lib := newFakeLibrary(t, "/",
		&fakeBook{name: "a", title: "A", content: "a_1", hits: []string{"a0", "a1", "a2", "a3", "a4"}},
		&fakeBook{name: "b", title: "B", content: "b_1", hits: []string{"b0", "b1"}, total: 4}, // says more than it has
		&fakeBook{name: "c", title: "C", content: "c_1"},
	)
	k, err := NewKiwix(lib.address(), http.DefaultClient)
	require.NoError(t, err)
	books, err := k.Catalog(t.Context())
	require.NoError(t, err)

	all := []string{"a0", "b0", "a1", "b1", "a2", "a3", "a4"} // round by round, each book's order kept
	res, err := k.Search(t.Context(), books, "zebra", 0, 3, nil)
	require.NoError(t, err)
	assert.Equal(t, all[:3], hitTitles(res.Hits))
	assert.Equal(t, 9, res.Total, "the books' own estimates")
	assert.Equal(t, "zebra", res.Hits[0].Snippet[1].Text)
	assert.True(t, res.Hits[0].Snippet[1].Match)
	assert.Equal(t, "A/a0", res.Hits[0].Path)
	assert.Equal(t, lib.address()+"content/a_1/A/a0", res.Hits[0].URL)
	for skip := range len(all) {
		for _, totals := range []map[string]int{nil, res.Totals} {
			got, err := k.Search(t.Context(), books, "zebra", skip, 3, totals)
			require.NoError(t, err)
			assert.Equal(t, all[skip:min(skip+3, len(all))], hitTitles(got.Hits), "from %d with totals %v", skip, totals)
		}
	}
	got, err := k.Search(t.Context(), books, "zebra", 7, 3, nil)
	require.NoError(t, err)
	assert.Empty(t, got.Hits, "past the end")

	first, err := k.Search(t.Context(), books, "zebra", 0, 3, nil)
	require.NoError(t, err)
	lib.mu.Lock()
	lib.books[1].hits, lib.books[1].total = []string{"b0", "b1", "b2", "b3"}, 0 // the library changed between pages
	lib.mu.Unlock()
	got, err = k.Search(t.Context(), books, "zebra", 3, 3, first.Totals)
	require.NoError(t, err)
	assert.Equal(t, 4, first.Totals["b_1"], "the first page took B's own estimate")
	assert.Equal(t, []string{"b1", "a2", "b2"}, hitTitles(got.Hits), "a later page keeps the first page's allocation")
	lib.mu.Lock()
	lib.books[1].hits, lib.books[1].total = []string{"b0", "b1"}, 4
	lib.mu.Unlock()

	lib.mu.Lock()
	lib.books[1].fail = true
	lib.mu.Unlock()
	_, err = k.Search(t.Context(), books, "zebra", 0, 3, nil)
	var be *BookError
	require.ErrorAs(t, err, &be)
	assert.Equal(t, "its book B: it answered 500 Internal Server Error", err.Error())

	lib.mu.Lock()
	lib.books[1].fail, lib.books[1].slow = false, true
	lib.mu.Unlock()
	defer test.MockVariableValue(&KiwixCallTimeout, 100*time.Millisecond)()
	_, err = k.Search(t.Context(), books, "zebra", 0, 3, nil)
	assert.EqualError(t, err, "its book B: no answer within 100ms")
}

func TestRoundRobinOffsets(t *testing.T) {
	for _, c := range []struct {
		limits []int
		n      int
		want   []int
	}{
		{[]int{-1, -1, -1}, 0, []int{0, 0, 0}},
		{[]int{-1, -1, -1}, 4, []int{2, 1, 1}},
		{[]int{5, 2, 0}, 7, []int{5, 2, 0}},
		{[]int{5, 2, 0}, 5, []int{3, 2, 0}},
		{[]int{5, 2, 0}, 100, []int{5, 2, 0}},
		{[]int{1, -1}, 1000000, []int{1, 999999}},
	} {
		assert.Equal(t, c.want, roundRobinOffsets(c.limits, c.n), "%v %d", c.limits, c.n)
	}
}

func TestKiwixBounds(t *testing.T) {
	var now, most atomic.Int32
	big := strings.Repeat("x", KiwixMaxAnswer+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/big":
			fmt.Fprint(w, big)
		case "/away":
			http.Redirect(w, r, "http://example.com/", http.StatusFound)
		default:
			n := now.Add(1)
			for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
			}
			time.Sleep(100 * time.Millisecond)
			now.Add(-1)
			fmt.Fprint(w, `<rss><channel><totalResults>0</totalResults></channel></rss>`)
		}
	}))
	defer srv.Close()
	k, err := NewKiwix(srv.URL, http.DefaultClient)
	require.NoError(t, err)

	_, _, _, err = k.get(t.Context(), "big", nil)
	assert.EqualError(t, err, "its answer is over 1024 KiB")
	_, _, _, err = k.get(t.Context(), "away", nil)
	assert.ErrorIs(t, err, errOffAddress)

	var books []*Book
	for i := range KiwixMaxBooks + 5 {
		books = append(books, &Book{Name: "b" + strconv.Itoa(i), Title: "B", Content: "b" + strconv.Itoa(i)})
	}
	_, err = k.Search(t.Context(), books, "zebra", 0, 20, nil)
	require.NoError(t, err)
	assert.EqualValues(t, KiwixLiveCalls, most.Load(), "at most this many calls at once")
}

func TestKiwixSnippet(t *testing.T) {
	assert.Equal(t, []Mark{{Text: "Package "}, {Text: "context", Match: true}, {Text: " defines & more"}}, kiwixSnippet("Package <b>context</b>\n defines &amp; more"))
	assert.Equal(t, []Mark{{Text: "a "}, {Text: "b", Match: true}, {Text: " <c>"}}, kiwixSnippet("a &lt;b&gt;b&lt;/b&gt; &amp;lt;c&amp;gt;"))
	assert.Empty(t, kiwixSnippet(""))
}
