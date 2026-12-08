// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs/source"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sourceSite is a website a test changes between crawls.
type sourceSite struct {
	mu    sync.Mutex
	pages map[string]string // path → HTML
	login string            // the X-Key every request needs, when set
	srv   *httptest.Server
}

func newSourceSite(t *testing.T, pages map[string]string) *sourceSite {
	s := &sourceSite{pages: pages}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		body, ok := s.pages[r.URL.Path]
		login := s.login
		s.mu.Unlock()
		if login != "" && r.Header.Get("X-Key") != login {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, body)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *sourceSite) set(path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if body == "" {
		delete(s.pages, path)
	} else {
		s.pages[path] = body
	}
}

func newSourcesFixture(t *testing.T) *docsFixture {
	f := newDocsFixture(t)
	f.openIndex()
	t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxSourcePages, 5000))
	t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxSources, 20))
	t.Cleanup(test.MockVariableValue(&setting.Security.AllowedHostList, "loopback"))
	return f
}

func (f *docsFixture) source(doer *user_model.User, name, address string, login *source.Login) *anorak_model.DocSource {
	s, err := CreateDocSource(f.ctx, doer, DocSourceForm{Name: name, Address: address, Login: login})
	require.NoError(f.t, err)
	return f.crawlSource(s.ID)
}

func (f *docsFixture) crawlSource(id int64) *anorak_model.DocSource {
	require.NoError(f.t, crawlDocSource(f.ctx, id))
	s, err := anorak_model.GetDocSourceByID(f.ctx, id)
	require.NoError(f.t, err)
	return s
}

func (f *docsFixture) searchIn(d Drive, reader DriveReader, in DriveIn, keyword string) *DriveSearchResult {
	res, err := SearchDriveIn(f.ctx, d, reader, in, keyword, 1)
	require.NoError(f.t, err)
	return res
}

func sourceTitles(res *DriveSearchResult) []string {
	var titles []string
	for _, file := range res.Files {
		if file.Page != nil {
			titles = append(titles, file.Source.Name+": "+file.Page.Title)
		} else {
			titles = append(titles, file.Doc.Path().String())
		}
	}
	return titles
}

// TestDocsSourceSearch: a crawled source is searched in its owner's Drive and in the repos it is live-linked to;
// unlinking or its owner losing admin takes it out at once; a recrawl follows the site; a new index gets it again.
func TestDocsSourceSearch(t *testing.T) {
	f := newSourcesFixture(t)
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	site := newSourceSite(t, map[string]string{
		"/docs/":       `<title>Home</title><a href="a.html">a</a> <a href="b.html">b</a>`,
		"/docs/a.html": `<title>Runbook</title><p>restart the zebra service</p>`,
		"/docs/b.html": `<title>Notes</title><p>a zebra in the notes</p>`,
	})
	_, _, err := f.put(f.owner, "zebra.md", "the Drive's own zebra")
	require.NoError(t, err)
	f.index()

	wiki := f.source(alice, "Wiki", site.srv.URL+"/docs/", nil)
	assert.Equal(t, anorak_model.DocSourceOK, wiki.State, wiki.Error)
	assert.Equal(t, 3, wiki.Pages)
	assert.NotZero(t, wiki.NextFetchUnix)

	mine, all := PersonalDrive(alice), DriveReader{Sources: true}
	res := f.searchIn(mine, all, DriveIn{}, "zebra")
	assert.ElementsMatch(t, []string{"Wiki: Runbook", "Wiki: Notes"}, sourceTitles(res))
	require.NotEmpty(t, res.Files[0].Snippets)
	assert.Empty(t, f.searchIn(mine, DriveReader{}, DriveIn{}, "zebra").Files, "without Sources (agents) nothing from sources")
	assert.Empty(t, f.searchIn(PersonalDrive(bob), all, DriveIn{}, "zebra").Files, "another person's Drive")

	repo := RepoDrive(f.repo)
	assert.Equal(t, []string{"zebra.md"}, sourceTitles(f.searchIn(repo, all, DriveIn{}, "zebra")), "not linked")
	require.NoError(t, LinkDocSource(f.ctx, alice, f.repo, wiki.ID))
	res = f.searchIn(repo, all, DriveIn{}, "zebra")
	assert.ElementsMatch(t, []string{"zebra.md", "Wiki: Runbook", "Wiki: Notes"}, sourceTitles(res))
	assert.Equal(t, 3, res.Total)
	assert.Equal(t, []string{"zebra.md"}, sourceTitles(f.searchIn(repo, all, DriveIn{Kind: DriveInFiles}, "zebra")))
	assert.ElementsMatch(t, []string{"Wiki: Runbook", "Wiki: Notes"}, sourceTitles(f.searchIn(repo, all, DriveIn{Kind: DriveInSource, SourceID: wiki.ID}, "zebra")))
	assert.Empty(t, f.searchIn(repo, all, DriveIn{Kind: DriveInArtifacts}, "zebra").Files)
	assert.Equal(t, DriveIn{Kind: DriveInSource, SourceID: wiki.ID}, ParseDriveIn("source-"+strconv.FormatInt(wiki.ID, 10)))

	var runbook *anorak_model.DocSourcePage
	for _, file := range res.Files {
		if file.Page != nil && file.Page.Title == "Runbook" {
			runbook = file.Page
		}
	}
	require.NotNil(t, runbook)
	_, page, parts, err := GetDriveSourcePage(f.ctx, repo, wiki.ID, runbook.ID)
	require.NoError(t, err)
	assert.Equal(t, site.srv.URL+"/docs/a.html", page.URL)
	require.Len(t, parts, 1)
	assert.Contains(t, parts[0].Text, "restart the zebra service")

	require.NoError(t, UnlinkDocSource(f.ctx, alice, f.repo, wiki.ID))
	assert.Equal(t, []string{"zebra.md"}, sourceTitles(f.searchIn(repo, all, DriveIn{}, "zebra")), "unlinking hides it at once")
	_, _, _, err = GetDriveSourcePage(f.ctx, repo, wiki.ID, runbook.ID)
	require.ErrorIs(t, err, ErrDocSourceNotExist)
	_, err = SearchDriveIn(f.ctx, repo, all, DriveIn{Kind: DriveInSource, SourceID: wiki.ID}, "zebra", 1)
	require.ErrorIs(t, err, ErrDocSourceNotExist)

	t.Run("a link pauses while its owner isn't an admin", func(t *testing.T) {
		require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: bob.ID, Mode: 3}))
		require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, bob.ID))
		bobs := f.source(bob, "Bob's", site.srv.URL+"/docs/a.html", nil)
		require.NoError(t, LinkDocSource(f.ctx, bob, f.repo, bobs.ID))
		assert.Len(t, f.searchIn(repo, all, DriveIn{Kind: DriveInSource, SourceID: bobs.ID}, "zebra").Files, 1)

		_, err := db.GetEngine(f.ctx).Where("repo_id = ? AND user_id = ?", f.repo.ID, bob.ID).Cols("mode").Update(&repo_model.Collaboration{Mode: 1})
		require.NoError(t, err)
		require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, bob.ID))
		assert.Equal(t, []string{"zebra.md"}, sourceTitles(f.searchIn(repo, all, DriveIn{}, "zebra")))
		linked, err := ListRepoDocSources(f.ctx, f.repo)
		require.NoError(t, err)
		require.Len(t, linked, 1)
		assert.False(t, linked[0].Live)
		assert.ErrorIs(t, LinkDocSource(f.ctx, bob, f.repo, bobs.ID), ErrDocSourcePermission)
		assert.ErrorIs(t, UnlinkDocSource(f.ctx, bob, f.repo, bobs.ID), ErrDocSourcePermission)
		require.NoError(t, UnlinkDocSource(f.ctx, alice, f.repo, bobs.ID), "any admin unlinks it")
	})

	t.Run("a recrawl follows the site", func(t *testing.T) {
		site.set("/docs/b.html", "")
		site.set("/docs/a.html", `<title>Runbook</title><p>restart the okapi service</p>`)
		wiki = f.crawlSource(wiki.ID)
		assert.Equal(t, 2, wiki.Pages)
		assert.Empty(t, f.searchIn(mine, all, DriveIn{}, "zebra").Files, "gone and changed pages left the index")
		assert.Equal(t, []string{"Wiki: Runbook"}, sourceTitles(f.searchIn(mine, all, DriveIn{}, "okapi")))

		require.NoError(t, anorak_model.ResetDocSearch(f.ctx))
		res := f.searchIn(mine, all, DriveIn{}, "okapi")
		assert.Empty(t, res.Files, "a reset index holds nothing current")
		assert.True(t, res.About)
		require.NoError(t, DocsSourcesPass(f.ctx))
		assert.Equal(t, []string{"Wiki: Runbook"}, sourceTitles(f.searchIn(mine, all, DriveIn{}, "okapi")), "republished")
	})

	t.Run("the page cap and the hour limit", func(t *testing.T) {
		_, err := UpdateDocSource(f.ctx, alice, wiki.ID, DocSourceForm{Name: "Wiki", Address: wiki.Address, PageCap: 1})
		require.NoError(t, err)
		wiki = f.crawlSource(wiki.ID)
		assert.Equal(t, anorak_model.DocSourceOK, wiki.State)
		assert.Equal(t, 1, wiki.Pages, "pages beyond the cap go")

		defer test.MockVariableValue(&docSourceCrawlTime, 0)()
		_, err = UpdateDocSource(f.ctx, alice, wiki.ID, DocSourceForm{Name: "Wiki", Address: wiki.Address, PageCap: 10})
		require.NoError(t, err)
		wiki = f.crawlSource(wiki.ID)
		assert.Equal(t, anorak_model.DocSourcePartial, wiki.State)
		assert.Equal(t, "stopped after an hour, kept 0 pages", wiki.Error)
		assert.Equal(t, 1, wiki.Pages, "a partial crawl removes nothing")
	})

	t.Run("a new address empties the source", func(t *testing.T) {
		other := newSourceSite(t, map[string]string{"/": "<p>a capybara</p>"})
		updated, err := UpdateDocSource(f.ctx, alice, wiki.ID, DocSourceForm{Name: "Wiki", Address: other.srv.URL + "/"})
		require.NoError(t, err)
		assert.Equal(t, wiki.Gen+1, updated.Gen)
		assert.Zero(t, updated.Pages)
		assert.Empty(t, f.searchIn(mine, all, DriveIn{}, "okapi").Files)
		f.crawlSource(wiki.ID)
		assert.Len(t, f.searchIn(mine, all, DriveIn{}, "capybara").Files, 1)
	})
}

// TestDocsSourceOwner: another person's source ID is no source on every call; the login is sent to the site and
// never kept in plain text; names, limits and egress hold.
func TestDocsSourceOwner(t *testing.T) {
	f := newSourcesFixture(t)
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	site := newSourceSite(t, map[string]string{"/": `<p>secret zebra</p>`})
	site.login = "k-123456"
	key := &source.Login{Kind: source.LoginHeader, Header: "X-Key", Value: "k-123456"}

	_, err := CreateDocSource(f.ctx, alice, DocSourceForm{Name: "Lab", Address: "https://tj:pw@lab.example/"})
	require.Error(t, err, "a login in the address")
	_, err = TestDocSource(f.ctx, alice, 0, DocSourceForm{Name: "Lab", Address: site.srv.URL + "/"})
	require.ErrorIs(t, err, util.ErrInvalidArgument)
	_, err = TestDocSource(f.ctx, alice, 0, DocSourceForm{Name: "Lab", Address: site.srv.URL + "/", Login: key})
	require.NoError(t, err)

	lab := f.source(alice, "Lab", site.srv.URL+"/", key)
	assert.Equal(t, anorak_model.DocSourceOK, lab.State, lab.Error)
	assert.True(t, lab.HasLogin())
	assert.NotContains(t, lab.LoginEnc, "k-123456")
	_, err = TestDocSource(f.ctx, alice, lab.ID, DocSourceForm{Name: "Lab", Address: site.srv.URL + "/"})
	require.NoError(t, err, "the saved login")
	_, err = CreateDocSource(f.ctx, alice, DocSourceForm{Name: "LAB", Address: site.srv.URL + "/"})
	require.ErrorIs(t, err, ErrDocSourceExists)

	theirs := DocSourceForm{Name: "Mine now", Address: site.srv.URL + "/"}
	_, err = GetDocSource(f.ctx, bob, lab.ID)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	_, err = UpdateDocSource(f.ctx, bob, lab.ID, theirs)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	assert.ErrorIs(t, DeleteDocSource(f.ctx, bob, lab.ID), ErrDocSourceNotExist)
	_, err = TestDocSource(f.ctx, bob, lab.ID, theirs)
	assert.ErrorIs(t, err, ErrDocSourceNotExist, "the saved login never serves another person")
	assert.ErrorIs(t, FetchDocSourceNow(f.ctx, bob, lab.ID), ErrDocSourceNotExist)
	_, err = ListDocSourceLinks(f.ctx, bob, lab.ID)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	_, _, err = ListDocSourcePages(f.ctx, bob, lab.ID, "", 1, 20)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	_, err = SearchDriveIn(f.ctx, PersonalDrive(bob), DriveReader{Sources: true}, DriveIn{Kind: DriveInSource, SourceID: lab.ID}, "zebra", 1)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	_, _, _, err = GetDriveSourcePage(f.ctx, PersonalDrive(bob), lab.ID, 1)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)
	require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: bob.ID, Mode: 3}))
	require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, bob.ID))
	assert.ErrorIs(t, LinkDocSource(f.ctx, bob, f.repo, lab.ID), ErrDocSourceNotExist, "an admin links only their own sources")
	pages, n, err := ListDocSourcePages(f.ctx, alice, lab.ID, "", 1, 20)
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	assert.Equal(t, anorak_model.DocTextFound, pages[0].State, "fetched with the login")

	defer test.MockVariableValue(&setting.AnorakDocs.MaxSources, 1)()
	_, err = CreateDocSource(f.ctx, alice, DocSourceForm{Name: "Two", Address: site.srv.URL + "/"})
	assert.ErrorIs(t, err, ErrDocSourceLimit)

	defer test.MockVariableValue(&setting.Security.AllowedHostList, "")()
	lab = f.crawlSource(lab.ID)
	assert.Equal(t, anorak_model.DocSourceFailed, lab.State, "a loopback address needs an allow entry")
	assert.NotContains(t, lab.Error, "k-123456")
	assert.Equal(t, 1, lab.Pages, "a failed crawl removes nothing")
}

// TestDocsSourceDelete: deleting a source, its owner or a linked repo leaves nothing behind, also during a crawl or
// while the index is away.
func TestDocsSourceDelete(t *testing.T) {
	f := newSourcesFixture(t)
	alice, bob := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	site := newSourceSite(t, map[string]string{"/": `<a href="a.html">a</a> zebra`, "/a.html": "zebra two"})
	all := DriveReader{Sources: true}
	left := func(id int64) (sources, pages, parts, links int64) {
		var err error
		sources, err = db.GetEngine(f.ctx).Where("id = ?", id).Count(new(anorak_model.DocSource))
		require.NoError(t, err)
		pages, err = db.GetEngine(f.ctx).Where("source_id = ?", id).Count(new(anorak_model.DocSourcePage))
		require.NoError(t, err)
		parts, err = db.GetEngine(f.ctx).Where("page_id NOT IN (SELECT id FROM anorak_doc_source_page)").Count(new(anorak_model.DocSourcePart))
		require.NoError(t, err)
		links, err = db.GetEngine(f.ctx).Where("source_id = ?", id).Count(new(anorak_model.DocSourceRepo))
		require.NoError(t, err)
		return sources, pages, parts, links
	}
	none := func(id int64) {
		s, p, parts, l := left(id)
		assert.Equal(t, [4]int64{}, [4]int64{s, p, parts, l})
		res, err := (*docsIndex.Load()).Search(f.ctx, &docs_indexer.SearchOptions{Areas: []docs_indexer.Area{{Scope: docSourceScope(id)}}, Keyword: "zebra", Limit: 10})
		require.NoError(t, err)
		assert.Zero(t, res.Total)
	}

	wiki := f.source(alice, "Wiki", site.srv.URL+"/", nil)
	require.NoError(t, LinkDocSource(f.ctx, alice, f.repo, wiki.ID))
	require.Len(t, f.searchIn(RepoDrive(f.repo), all, DriveIn{}, "zebra").Files, 2)
	require.NoError(t, DeleteDocSource(f.ctx, alice, wiki.ID))
	none(wiki.ID)
	_, err := GetDocSource(f.ctx, alice, wiki.ID)
	assert.ErrorIs(t, err, ErrDocSourceNotExist)

	t.Run("during a crawl", func(t *testing.T) {
		s, err := CreateDocSource(f.ctx, alice, DocSourceForm{Name: "Racing", Address: site.srv.URL + "/"})
		require.NoError(t, err)
		defer test.MockVariableValue(&beforeDocSourceBatch, func(id int64) { require.NoError(t, DeleteDocSource(f.ctx, alice, id)) })()
		require.NoError(t, crawlDocSource(f.ctx, s.ID))
		none(s.ID)
	})

	t.Run("while the index is away", func(t *testing.T) {
		s := f.source(alice, "Away", site.srv.URL+"/", nil)
		idx := docsIndex.Load()
		docsIndex.Store(nil)
		require.NoError(t, DeleteDocSource(f.ctx, alice, s.ID))
		docsIndex.Store(idx)
		n, _, _, _ := left(s.ID)
		assert.EqualValues(t, 1, n, "a tombstone waits for the index")
		require.NoError(t, DocsSourcesPass(f.ctx))
		none(s.ID)
	})

	t.Run("account and repo deletion", func(t *testing.T) {
		require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: f.repo.ID, UserID: bob.ID, Mode: 3}))
		require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, bob.ID))
		bobs := f.source(bob, "Bob's", site.srv.URL+"/", nil)
		require.NoError(t, LinkDocSource(f.ctx, bob, f.repo, bobs.ID))
		alices := f.source(alice, "Alice's", site.srv.URL+"/", nil)
		require.NoError(t, LinkDocSource(f.ctx, alice, f.repo, alices.ID))

		require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error { return anorak_model.DeleteDocRowsByOwner(ctx, bob.ID) }))
		require.NoError(t, DocsSourcesPass(f.ctx))
		none(bobs.ID)

		require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error { return anorak_model.DeleteDocRowsByRepo(ctx, f.repo.ID) }))
		_, _, _, links := left(alices.ID)
		assert.Zero(t, links)
		list, err := ListDocSources(f.ctx, alice)
		require.NoError(t, err)
		require.Len(t, list, 1, "the source stays its owner's")
	})
}
