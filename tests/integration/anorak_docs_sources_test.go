// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	repo_service "gitea.dev/services/repository"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakDocsSources: a person adds, tests and fetches a website source in Settings → AI → Sources, links it to a
// repo they administer, and the repo's Drive search finds its pages until another admin unlinks it. Nobody reaches
// another person's source.
func TestAnorakDocsSources(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/docs/":
			fmt.Fprint(w, `<title>Home</title><a href="runbook.html">runbook</a>`)
		case "/docs/runbook.html":
			fmt.Fprint(w, `<title>Runbook</title><p>restart the zebra service</p>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, user4, perm_model.AccessModeAdmin))
	alice, bob := loginUser(t, "user2"), loginUser(t, "user4")
	page := func(sess *TestSession, link string, status int) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), status).Body)
	}

	list := page(alice, "/user/settings/sources", http.StatusOK)
	assert.Equal(t, 1, list.Find(`#settings-nav-menu a.active.item[href="/user/settings/sources"]`).Length())
	form := map[string]string{"kind": "website", "name": "Lab docs", "address": site.URL + "/docs/", "page_cap": "50", "refresh": "manual"}
	tested := maps.Clone(form)
	tested["test"] = "1"
	answer := alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", tested), http.StatusOK).Body.String()
	assert.Contains(t, answer, "The address answered: 200, text/html")
	tested["address"] = site.URL + "/missing/"
	assert.Contains(t, alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", tested), http.StatusOK).Body.String(), "docs-pill-bad")

	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", form), http.StatusOK)
	src := unittest.AssertExistsAndLoadBean(t, &anorak_model.DocSource{OwnerID: 2, LowerName: "lab docs"})
	link := "/user/settings/sources/" + strconv.FormatInt(src.ID, 10)
	alice.MakeRequest(t, NewRequest(t, "POST", link+"/fetch"), http.StatusOK)
	require.Eventually(t, func() bool {
		s, err := anorak_model.GetDocSourceByID(t.Context(), src.ID)
		return err == nil && s.State == anorak_model.DocSourceOK && s.Pages == 2
	}, 10*time.Second, 20*time.Millisecond, "the queue fetches the source")
	var runbook *anorak_model.DocSourcePage
	own := anorak_service.PersonalDrive(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}))
	require.Eventually(t, func() bool {
		res, err := anorak_service.SearchDriveIn(t.Context(), own, anorak_service.DriveReader{Sources: true}, anorak_service.DriveIn{Kind: anorak_service.DriveInSource, SourceID: src.ID}, "zebra", 1)
		if err != nil || len(res.Files) != 1 {
			return false
		}
		runbook = res.Files[0].Page
		return true
	}, 10*time.Second, 20*time.Millisecond, "the pages are indexed")

	view := page(alice, link, http.StatusOK)
	assert.Equal(t, 2, view.Find(".docs-source-pages .item").Length())
	assert.Equal(t, 1, page(alice, link+"?q=runbook", http.StatusOK).Find(".docs-source-pages .item").Length(), "the filter")
	page(alice, link+"/edit", http.StatusOK)
	textLink := fmt.Sprintf("/user/settings/drive/-/sources/%d/%d", src.ID, runbook.ID)
	assert.Contains(t, page(alice, textLink, http.StatusOK).Find(".docs-source-text").Text(), "restart the zebra service")
	assert.Equal(t, 1, page(alice, "/user/settings/drive/-/search?q=zebra", http.StatusOK).Find(`.docs-result-source a[href="`+textLink+`"]`).Length(), "the owner's own Drive searches it")
	page(bob, textLink, http.StatusNotFound)
	page(bob, link, http.StatusNotFound)
	page(bob, link+"/edit", http.StatusNotFound)
	for _, action := range []string{"/edit", "/fetch", "/delete"} {
		bob.MakeRequest(t, NewRequestWithValues(t, "POST", link+action, form), http.StatusNotFound)
	}

	// linking: only the owner links their own source; any admin unlinks
	sourceValue := map[string]string{"source_id": strconv.FormatInt(src.ID, 10)}
	bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/settings/agents/sources/link", sourceValue), http.StatusNotFound)
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/settings/agents/sources/link", sourceValue), http.StatusOK)
	settings := page(bob, "/user2/repo1/settings/agents", http.StatusOK)
	assert.Contains(t, settings.Find(".docs-repo-sources").Text(), "Lab docs")

	in := fmt.Sprintf("/user2/repo1/drive/-/search?q=zebra&in=source-%d", src.ID)
	pageLink := fmt.Sprintf("/user2/repo1/drive/-/sources/%d/%d", src.ID, runbook.ID)
	found := page(bob, in, http.StatusOK)
	assert.Equal(t, 1, found.Find(`.docs-result-source a[href="`+pageLink+`"]`).Length())
	assert.Equal(t, 1, found.Find(".docs-chip.active").Length())
	all := page(bob, "/user2/repo1/drive/-/search?q=zebra", http.StatusOK)
	assert.Equal(t, 1, all.Find(`.docs-result-source a[href="`+pageLink+`"]`).Length(), "All covers the source")
	text := page(bob, pageLink, http.StatusOK)
	assert.Contains(t, text.Find(".docs-source-text").Text(), "restart the zebra service")
	assert.Equal(t, site.URL+"/docs/runbook.html", text.Find(".docs-actions a").AttrOr("href", ""))

	bob.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/settings/agents/sources/unlink", sourceValue), http.StatusOK)
	assert.Equal(t, 0, page(bob, "/user2/repo1/drive/-/search?q=zebra", http.StatusOK).Find(".docs-result-source").Length())
	page(bob, in, http.StatusNotFound)
	page(bob, pageLink, http.StatusNotFound)

	alice.MakeRequest(t, NewRequest(t, "POST", link+"/delete"), http.StatusOK)
	page(alice, link, http.StatusNotFound)
}

// TestAnorakDocsSourcesKiwix: a person adds a Kiwix library, whose test and fetch read its catalog, picks its books,
// links it to a repo, and the repo's Drive search names it under All and searches it live with its chip; a result's
// page is read live; a library that doesn't answer says so.
func TestAnorakDocsSourcesKiwix(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	lib := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/catalog/v2/entries":
			fmt.Fprint(w, `<feed xmlns="http://www.w3.org/2005/Atom"><entry><title>Go Docs</title><name>devdocs_go</name><articleCount>199</articleCount><link type="text/html" href="/content/go_2026-10"/></entry>`+
				`<entry><title>Unix Q&amp;A</title><name>unix</name><articleCount>414242</articleCount><link type="text/html" href="/content/unix_2026-10"/></entry></feed>`)
		case r.URL.Path == "/search" && r.URL.Query().Get("content") == "go_2026-10":
			fmt.Fprint(w, `<rss><channel><totalResults>1</totalResults><item><title>context</title><link>/content/go_2026-10/context/index</link><description>Package &lt;b&gt;context&lt;/b&gt; carries deadlines</description></item></channel></rss>`)
		case r.URL.Path == "/content/go_2026-10/context/index":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<title>context</title><p>Package context defines the Context type.</p>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer lib.Close()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	require.NoError(t, repo_service.AddOrUpdateCollaborator(t.Context(), repo, user4, perm_model.AccessModeAdmin))
	alice, bob := loginUser(t, "user2"), loginUser(t, "user4")
	page := func(sess *TestSession, link string, status int) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), status).Body)
	}

	form := map[string]string{"kind": "kiwix", "name": "TJ wiki", "address": lib.URL, "page_cap": "500", "refresh": "daily"}
	tested := maps.Clone(form)
	tested["test"] = "1"
	assert.Contains(t, alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", tested), http.StatusOK).Body.String(), "The library answered: 2 books")
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", form), http.StatusOK)
	src := unittest.AssertExistsAndLoadBean(t, &anorak_model.DocSource{OwnerID: 2, LowerName: "tj wiki"})
	assert.Equal(t, "kiwix", src.Kind)
	require.Eventually(t, func() bool {
		s, err := anorak_model.GetDocSourceByID(t.Context(), src.ID)
		return err == nil && s.State == anorak_model.DocSourceOK && s.Pages == 2
	}, 10*time.Second, 20*time.Millisecond, "the queue reads the catalog")
	link := "/user/settings/sources/" + strconv.FormatInt(src.ID, 10)
	view := page(alice, link, http.StatusOK)
	assert.Equal(t, 2, view.Find(`.docs-source-books input[name="book"]:checked`).Length(), "every book by default")
	assert.Contains(t, view.Find(".docs-source-books").Text(), "414,242")
	assert.Equal(t, 0, view.Find(".docs-source-pages").Length())
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", link+"/books", map[string]string{"book": "devdocs_go"}), http.StatusOK)
	assert.Equal(t, 1, page(alice, link, http.StatusOK).Find(`.docs-source-books input[name="book"]:checked`).Length())
	assert.Contains(t, page(alice, "/user/settings/sources", http.StatusOK).Find(".docs-sources").Text(), "1 of 2 books")
	bob.MakeRequest(t, NewRequestWithValues(t, "POST", link+"/books", map[string]string{"book": "unix"}), http.StatusNotFound)

	chip := fmt.Sprintf("/user2/repo1/drive/-/search?in=source-%d&q=context", src.ID)
	page(bob, chip, http.StatusNotFound)
	alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/settings/agents/sources/link", map[string]string{"source_id": strconv.FormatInt(src.ID, 10)}), http.StatusOK)
	all := page(bob, "/user2/repo1/drive/-/search?q=context", http.StatusOK)
	assert.Contains(t, all.Find(".docs-livenote").Text(), "Not searched here: TJ wiki")
	assert.Equal(t, chip, all.Find(".docs-livenote a").AttrOr("href", ""))
	assert.Equal(t, 0, all.Find(".docs-result-source").Length(), "never mixed into All")

	found := page(bob, chip, http.StatusOK)
	textLink := fmt.Sprintf("/user2/repo1/drive/-/sources/%d/live?path=devdocs_go%%2Fcontext%%2Findex", src.ID)
	assert.Equal(t, 1, found.Find(`.docs-result-source a[href="`+textLink+`"]`).Length())
	assert.Equal(t, "TJ wiki · Go Docs", found.Find(".docs-result-source .docs-pill-kind").Text())
	assert.Equal(t, "context", found.Find(".docs-result-source mark").Text())
	assert.Equal(t, 0, found.Find(".docs-livenote").Length())
	text := page(bob, textLink, http.StatusOK)
	assert.Contains(t, text.Find(".docs-source-text").Text(), "Package context defines the Context type.")
	assert.Equal(t, lib.URL+"/content/go_2026-10/context/index", text.Find(".docs-actions a").AttrOr("href", ""))
	page(bob, fmt.Sprintf("/user2/repo1/drive/-/sources/%d/live?path=unix%%2Fx", src.ID), http.StatusNotFound)
	page(alice, fmt.Sprintf("/user/settings/drive/-/sources/%d/live?path=devdocs_go%%2Fcontext%%2Findex", src.ID), http.StatusOK)

	lib.Close()
	down := page(bob, strings.Replace(chip, "context", "deadline", 1), http.StatusOK)
	assert.Contains(t, down.Find(".docs-fail").Text(), "TJ wiki didn't answer")
}

// TestAnorakDocsSourcesGit: a person adds a private repository of this server as a git source, cloned through the git
// proxy with a token; the test names its branch and commit, the fetch reads its Markdown, and the page links to the
// file at that commit. Without the token the repository doesn't answer.
func TestAnorakDocsSourcesGit(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, u *url.URL) {
		prepareAnorakDocs(t)
		require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
		alice := loginUser(t, "user2")
		token := getTokenForLoggedInUser(t, alice, auth_model.AccessTokenScopeReadRepository)
		const head = "1032bbf17fbc0d9c95bb5418dabe8f8c99278700"
		form := map[string]string{"kind": "git", "name": "Repo two", "address": u.String() + "user2/repo2.git", "page_cap": "50", "refresh": "manual"}
		tested := maps.Clone(form)
		tested["test"] = "1"
		assert.Contains(t, alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", tested), http.StatusOK).Body.String(), "docs-pill-bad", "private without the token")
		tested["token"], form["token"] = token, token
		assert.Contains(t, alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", tested), http.StatusOK).Body.String(), "The repository answered: branch master at 1032bbf17f")

		alice.MakeRequest(t, NewRequestWithValues(t, "POST", "/user/settings/sources", form), http.StatusOK)
		src := unittest.AssertExistsAndLoadBean(t, &anorak_model.DocSource{OwnerID: 2, LowerName: "repo two"})
		assert.Equal(t, "git", src.Kind)
		assert.Equal(t, "token", src.LoginKind)
		require.Eventually(t, func() bool {
			s, err := anorak_model.GetDocSourceByID(t.Context(), src.ID)
			return err == nil && s.State == anorak_model.DocSourceOK && s.Pages == 1 && s.HeadCommit == head
		}, 20*time.Second, 50*time.Millisecond, "the queue reads Home.md, the repository's one text file")
		own := anorak_service.PersonalDrive(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}))
		var home *anorak_model.DocSourcePage
		require.Eventually(t, func() bool {
			res, err := anorak_service.SearchDriveIn(t.Context(), own, anorak_service.DriveReader{Sources: true}, anorak_service.DriveIn{Kind: anorak_service.DriveInSource, SourceID: src.ID}, "home page", 1)
			if err != nil || len(res.Files) != 1 {
				return false
			}
			home = res.Files[0].Page
			return true
		}, 10*time.Second, 20*time.Millisecond, "the page is indexed")
		assert.Equal(t, "Home page", home.Title)
		assert.Equal(t, u.String()+"user2/repo2/src/commit/"+head+"/Home.md", home.URL)

		link := "/user/settings/sources/" + strconv.FormatInt(src.ID, 10)
		view := NewHTMLParser(t, alice.MakeRequest(t, NewRequest(t, "GET", link), http.StatusOK).Body)
		assert.Contains(t, view.Find(".docs-source-facts").Text(), "1032bbf17f")
		assert.Equal(t, 1, view.Find(".docs-source-pages .item").Length())
		edit := NewHTMLParser(t, alice.MakeRequest(t, NewRequest(t, "GET", link+"/edit"), http.StatusOK).Body)
		assert.Equal(t, 1, edit.Find(`select[name="kind"] option`).Length(), "a source keeps its kind")
		assert.Equal(t, 1, edit.Find(`input[name="token_remove"]`).Length())
		assert.Contains(t, NewHTMLParser(t, alice.MakeRequest(t, NewRequest(t, "GET", "/user/settings/sources"), http.StatusOK).Body).Find(".docs-sources").Text(), "Git repo")
	})
}
