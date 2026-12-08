// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kiwixLibrary is a kiwix-serve a test changes: books by name with their content ID and the titles their search finds.
type kiwixLibrary struct {
	mu       sync.Mutex
	order    []string
	content  map[string]string
	hits     map[string][]string
	fail     map[string]bool
	onSearch func()
	srv      *httptest.Server
}

func newKiwixLibrary(t *testing.T) *kiwixLibrary {
	l := &kiwixLibrary{content: map[string]string{}, hits: map[string][]string{}, fail: map[string]bool{}}
	l.add("devdocs_go", "go_2026-10", "context", "deadline")
	l.add("unix", "unix_2026-10", "timeout")
	for i := range source.KiwixMaxBooks - 1 {
		l.add("filler"+strconv.Itoa(i), "filler"+strconv.Itoa(i)+"_2026-10")
	}
	l.srv = httptest.NewServer(http.HandlerFunc(l.serve))
	t.Cleanup(l.srv.Close)
	return l
}

func (l *kiwixLibrary) add(name, content string, hits ...string) {
	l.order, l.content[name], l.hits[name] = append(l.order, name), content, hits
}

func (l *kiwixLibrary) set(f func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f()
}

func (l *kiwixLibrary) byContent(content string) string {
	for name, c := range l.content {
		if c == content {
			return name
		}
	}
	return ""
}

func (l *kiwixLibrary) serve(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch p := r.URL.Path; {
	case p == "/catalog/v2/entries":
		fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom">`)
		for _, name := range l.order {
			if c := l.content[name]; c != "" {
				fmt.Fprintf(w, `<entry><title>%s book</title><name>%s</name><articleCount>%d</articleCount><link type="text/html" href="/content/%s"/></entry>`, name, name, 10+len(l.hits[name]), c)
			}
		}
		fmt.Fprint(w, `</feed>`)
	case p == "/search":
		name := l.byContent(r.URL.Query().Get("content"))
		if name == "" {
			http.Error(w, "No such book", http.StatusNotFound)
			return
		} else if l.fail[name] {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		if l.onSearch != nil {
			l.onSearch()
		}
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		n, _ := strconv.Atoi(r.URL.Query().Get("pageLength"))
		hits := l.hits[name]
		fmt.Fprintf(w, `<rss><channel><totalResults>%d</totalResults>`, len(hits))
		for i := start; i < min(start+n, len(hits)); i++ {
			fmt.Fprintf(w, `<item><title>%s</title><link>/content/%s/A/%s</link><description>the &lt;b&gt;%s&lt;/b&gt; of %s</description></item>`,
				hits[i], l.content[name], hits[i], html.EscapeString(r.URL.Query().Get("pattern")), hits[i])
		}
		fmt.Fprint(w, `</channel></rss>`)
	case strings.HasPrefix(p, "/content/"):
		content, page, _ := strings.Cut(strings.TrimPrefix(p, "/content/"), "/")
		if l.byContent(content) == "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<title>%s</title><p>%s</p>`, html.EscapeString(page), strings.Repeat("the zebra of "+html.EscapeString(content)+" ", 40))
	default:
		http.NotFound(w, r)
	}
}

func liveTitles(res *DriveSearchResult) []string {
	var titles []string
	for _, f := range res.Files {
		titles = append(titles, f.Live.BookTitle+": "+f.Live.Title)
	}
	return titles
}

func (f *docsFixture) library(doer *user_model.User, name, address string) *anorak_model.DocSource {
	s, err := CreateDocSource(f.ctx, doer, DocSourceForm{Kind: source.KindKiwix, Name: name, Address: address})
	require.NoError(f.t, err)
	assert.Zero(f.t, s.PageCap)
	return f.crawlSource(s.ID)
}

// TestDocsSourceKiwix: a library's catalog is read as its fetch, its books picked (at most 20), and it is searched
// live only in its own area: in its owner's Drive and the repos it is live-linked to, checked again after the library
// answered; its pages are read live; a library that doesn't answer, or a book that went, fails the search by name.
func TestDocsSourceKiwix(t *testing.T) {
	f := newSourcesFixture(t)
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	lib := newKiwixLibrary(t)
	clear(kiwixCache.catalogs)

	res, err := TestDocSource(f.ctx, alice, 0, DocSourceForm{Kind: source.KindKiwix, Name: "Lib", Address: lib.srv.URL})
	require.NoError(t, err)
	assert.Equal(t, source.KiwixMaxBooks+1, res.Books)
	_, err = CreateDocSource(f.ctx, alice, DocSourceForm{Kind: source.KindKiwix, Name: "Lib", Address: lib.srv.URL, Login: &source.Login{Kind: source.LoginBasic, Username: "a"}})
	require.ErrorIs(t, err, util.ErrInvalidArgument, "no login for a library")

	s := f.library(alice, "Lib", lib.srv.URL)
	assert.Equal(t, anorak_model.DocSourceOK, s.State, s.Error)
	assert.Equal(t, source.KiwixMaxBooks+1, s.Pages)
	assert.NotZero(t, s.LastFetchedUnix)
	books, chosen, err := DocSourceBooks(f.ctx, alice, s.ID)
	require.NoError(t, err)
	assert.Len(t, books, source.KiwixMaxBooks+1)
	assert.Equal(t, source.KiwixMaxBooks, chosen, "the first 20 by default")
	assert.False(t, books[source.KiwixMaxBooks].Chosen)
	_, _, err = DocSourceBooks(f.ctx, bob, s.ID)
	require.ErrorIs(t, err, ErrDocSourceNotExist)

	all := append([]string{}, lib.order...)
	require.ErrorIs(t, SetDocSourceBooks(f.ctx, alice, s.ID, all), errKiwixBooksMax)
	require.ErrorIs(t, SetDocSourceBooks(f.ctx, alice, s.ID, []string{"nope"}), errKiwixBooksNone)
	require.ErrorIs(t, SetDocSourceBooks(f.ctx, bob, s.ID, []string{"unix"}), ErrDocSourceNotExist)
	require.NoError(t, SetDocSourceBooks(f.ctx, alice, s.ID, []string{"unix", "devdocs_go", "nope"}))
	s, err = GetDocSource(f.ctx, alice, s.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"devdocs_go", "unix"}, DocSourceBookNames(s), "in the catalog's order")

	in, reader := DriveIn{Kind: DriveInSource, SourceID: s.ID}, DriveReader{Sources: true}
	mine := PersonalDrive(alice)
	found := f.searchIn(mine, reader, in, "zebra")
	assert.Equal(t, []string{"devdocs_go book: context", "unix book: timeout", "devdocs_go book: deadline"}, liveTitles(found))
	assert.Equal(t, 3, found.Total)
	assert.True(t, found.About)
	assert.Equal(t, "devdocs_go/A/context", found.Files[0].Live.Path)
	assert.Equal(t, lib.srv.URL+"/content/go_2026-10/A/context", found.Files[0].Live.URL)
	require.Len(t, found.Files[0].Snippets, 1)
	assert.Equal(t, "zebra", found.Files[0].Snippets[0].Parts[1].Text)
	lib.set(func() { lib.hits["unix"] = append(lib.hits["unix"], "signals") })
	assert.Len(t, f.searchIn(mine, reader, in, "zebra").Files, 4, "a new search's first page asks every book afresh")
	lib.set(func() { lib.hits["unix"] = lib.hits["unix"][:1] })
	assert.Empty(t, f.searchIn(mine, reader, DriveIn{}, "zebra").Files, "never mixed into everything")
	_, err = SearchDriveIn(f.ctx, mine, DriveReader{}, in, "zebra", 1)
	require.ErrorIs(t, err, ErrDocSourceNotExist, "without Sources (older runners)")
	_, err = SearchDriveIn(f.ctx, PersonalDrive(bob), reader, in, "zebra", 1)
	require.ErrorIs(t, err, ErrDocSourceNotExist, "another person's library")

	repo := RepoDrive(f.repo)
	_, err = SearchDriveIn(f.ctx, repo, reader, in, "zebra", 1)
	require.ErrorIs(t, err, ErrDocSourceNotExist, "not linked")
	require.NoError(t, LinkDocSource(f.ctx, alice, f.repo, s.ID))
	assert.Len(t, f.searchIn(repo, reader, in, "zebra").Files, 3)
	lib.set(func() { lib.onSearch = func() { _, _ = anorak_model.DeleteDocSourceRepo(f.ctx, s.ID, f.repo.ID) } })
	_, err = SearchDriveIn(f.ctx, repo, reader, in, "zebra", 1)
	require.ErrorIs(t, err, ErrDocSourceNotExist, "unlinked while the library answered")
	lib.set(func() { lib.onSearch = nil })

	page, err := ReadDriveLive(f.ctx, mine, s.ID, "devdocs_go/A/context")
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocTextFound, page.State)
	assert.Equal(t, "A/context", page.Title)
	assert.Equal(t, "devdocs_go book", page.BookTitle)
	assert.Equal(t, liveRevision("go_2026-10"), page.Revision)
	require.NotEmpty(t, page.Parts)
	assert.Contains(t, page.Parts[0].Text, "the zebra of go_2026-10")
	for _, p := range []string{"devdocs_go/../x", "filler3/A/x", "nope/A/x", "devdocs_go/"} {
		_, err := ReadDriveLive(f.ctx, mine, s.ID, p)
		require.ErrorIs(t, err, errDocSourceLivePage, p)
	}
	_, err = ReadDriveLive(f.ctx, repo, s.ID, "devdocs_go/A/context")
	require.ErrorIs(t, err, ErrDocSourceNotExist, "unlinked")

	t.Run("the library updated a book", func(t *testing.T) {
		lib.set(func() { lib.content["devdocs_go"] = "go_2026-11" })
		found := f.searchIn(mine, reader, in, "zebra")
		assert.Equal(t, lib.srv.URL+"/content/go_2026-11/A/context", found.Files[0].Live.URL, "a stale content ID reads the catalog again")
		page, err := ReadDriveLive(f.ctx, mine, s.ID, "devdocs_go/A/context")
		require.NoError(t, err)
		assert.Equal(t, liveRevision("go_2026-11"), page.Revision)
	})

	t.Run("failures name the library", func(t *testing.T) {
		lib.set(func() { lib.fail["unix"] = true })
		_, err := SearchDriveIn(f.ctx, mine, reader, in, "zebra", 1)
		assert.EqualError(t, err, "Lib didn't answer: its book unix book: it answered 500 Internal Server Error")
		lib.set(func() { lib.fail["unix"], lib.content["unix"] = false, "" })
		clear(kiwixCache.catalogs)
		_, err = SearchDriveIn(f.ctx, mine, reader, in, "zebra", 1)
		assert.EqualError(t, err, "Lib didn't answer: its book unix: gone from the library: untick it on the source's page")

		lib.srv.Close()
		clear(kiwixCache.catalogs)
		_, err = SearchDriveIn(f.ctx, mine, reader, in, "zebra", 1)
		var live *DocSourceLiveError
		require.ErrorAs(t, err, &live)
		assert.Equal(t, "Lib", live.Source)
		_, err = ReadDriveLive(f.ctx, mine, s.ID, "devdocs_go/A/other")
		require.ErrorAs(t, err, &live)

		failed := f.crawlSource(s.ID)
		assert.Equal(t, anorak_model.DocSourceFailed, failed.State)
		assert.Contains(t, failed.Error, "no answer")
		assert.Equal(t, s.Pages, failed.Pages, "the last catalog stays")
		assert.Equal(t, s.LastFetchedUnix, failed.LastFetchedUnix, "when it last answered")
	})
}

// TestAgentLeaseDriveKiwix: a runner that asks for sources searches a linked library live with its source, pages on
// with after, reads its pages with source and path, and gets a refusal naming it when it doesn't answer; a search of
// everything names it as not searched; an older runner gets none of it.
func TestAgentLeaseDriveKiwix(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch),
		new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	defer test.MockVariableValue(&setting.AnorakDocs.MaxSourcePages, 5000)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxSources, 20)()
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	d := &docsFixture{t: t, ctx: f.ctx, repo: f.repo, owner: DocWriter{Doer: f.user}}
	d.openIndex()
	lib := newKiwixLibrary(t)
	clear(kiwixCache.catalogs)
	s := d.library(f.user, "Lib", lib.srv.URL)
	require.NoError(t, SetDocSourceBooks(f.ctx, f.user, s.ID, []string{"devdocs_go", "unix"}))
	require.NoError(t, LinkDocSource(f.ctx, f.user, f.repo, s.ID))

	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, []agent.DriveSourceRef{{ID: s.ID, Name: "Lib", Kind: "kiwix"}}, lease.DocsSourceList)

	res, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", s.ID, "", "zebra", 0, true, true, false)
	require.NoError(t, err)
	require.Len(t, res.Files, 3)
	assert.Equal(t, agent.DriveSearchFile{
		Kind: agent.HitPage, Path: "devdocs_go/A/context", Source: s.ID, SourceName: "Lib", Title: "context", Book: "devdocs_go book", URL: lib.srv.URL + "/content/go_2026-10/A/context",
		MediaType: "text/html", Snippets: []agent.DriveSearchSnippet{{Text: "the **zebra** of context"}},
	}, res.Files[0])
	assert.True(t, res.About)
	defer test.MockVariableValue(&driveAnswerMax, 450)() // one file an answer
	first, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", s.ID, "", "zebra", 0, true, true, false)
	require.NoError(t, err)
	require.Len(t, first.Files, 1)
	second, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", s.ID, "", "zebra", first.Next, true, true, false)
	require.NoError(t, err)
	assert.Equal(t, "unix/A/timeout", second.Files[0].Path, "after goes on in the merged order")

	everything, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "zebra", 0, true, true, false)
	require.NoError(t, err)
	assert.Empty(t, everything.Files)
	assert.Equal(t, []agent.DriveSourceRef{{ID: s.ID, Name: "Lib", Kind: "kiwix"}}, everything.NotSearched)
	older, err := AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, "", "zebra", 0, true, false, false)
	require.NoError(t, err)
	assert.Empty(t, older.NotSearched, "an older runner hears of no sources")
	_, err = AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", s.ID, "", "zebra", 0, true, false, false)
	require.ErrorIs(t, err, errSourceInvalid)

	var b strings.Builder
	answers := 0
	for next := ""; ; answers++ {
		got, err := AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, s.ID, 0, true, false, "devdocs_go/A/context", "", next)
		require.NoError(t, err)
		assert.Equal(t, liveRevision("go_2026-10"), got.Revision)
		assert.Equal(t, "Lib", got.SourceName)
		for _, p := range got.Parts {
			b.WriteString(p.Text)
		}
		if next = got.Next; next == "" {
			break
		}
	}
	assert.Positive(t, answers, "read on with next")
	assert.Equal(t, 40, strings.Count(b.String(), "the zebra of go_2026-10"))
	_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, s.ID, 0, true, false, "devdocs_go/A/../../catalog", "", "")
	require.ErrorIs(t, err, errNoSuchSourcePage)
	_, err = AgentLeaseDriveText(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, s.ID, 0, false, false, "devdocs_go/A/context", "", "")
	require.ErrorIs(t, err, errSourceInvalid)

	_, err = AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, s.ID, true, "", "")
	var refusal *AgentError
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, http.StatusUnprocessableEntity, refusal.Status)
	assert.Contains(t, refusal.Msg, "searched live")
	assert.Contains(t, refusal.Msg, "Its books: devdocs_go book, unix book")
	top, err := AgentLeaseDriveList(f.ctx, runner, lease.Attempt, lease.Gen, "", 0, 0, true, "", "")
	require.NoError(t, err)
	require.Len(t, top.Sources, 1)
	assert.True(t, top.Sources[0].Live)
	assert.Equal(t, 2, top.Sources[0].Books)

	lib.set(func() { lib.fail["unix"] = true })
	_, err = AgentLeaseDriveSearch(f.ctx, runner, lease.Attempt, lease.Gen, "", s.ID, "", "zebra", 0, true, true, false)
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, http.StatusBadGateway, refusal.Status)
	assert.Equal(t, agent.DriveSourceUnavailable, refusal.Code)
	assert.Equal(t, "Lib didn't answer: its book unix book: it answered 500 Internal Server Error", refusal.Msg)
}
