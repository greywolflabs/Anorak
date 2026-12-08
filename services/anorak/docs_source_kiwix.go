// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"hash/fnv"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/globallock"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// Kiwix libraries as outside sources (issue 486, TJ's answer 3a): searched
// live through the library's own search, nothing copied into Anorak's index. The source keeps its chosen books' names
// and the catalog its last refresh read; the books' content IDs, which change when the library is updated, come from
// a catalog read at most 10 minutes ago. Every live answer is checked again against the Drive (link live, owner) once
// it arrives.

const (
	kiwixCatalogTTL = 10 * time.Minute
	kiwixTotalsMax  = 1000 // searches whose books' totals are remembered
	kiwixPagesMax   = 32   // pages read live kept for paging
)

var (
	errDocSourceLivePage = util.NewNotExistErrorf("no such page in that library")
	errKiwixBooksMax     = util.NewInvalidArgumentErrorf("pick at most %d books", source.KiwixMaxBooks)
	errKiwixBooksNone    = util.NewInvalidArgumentErrorf("pick at least one book")
)

// DocSourceLiveError is a library that didn't answer a search or a read: the Drive shows it, agents get it as a
// refusal, never as an empty answer.
type DocSourceLiveError struct {
	Source string
	Err    error
}

func (e *DocSourceLiveError) Error() string { return e.Source + " didn't answer: " + e.Err.Error() }

func (e *DocSourceLiveError) Unwrap() error { return e.Err }

type kiwixCatalogEntry struct {
	gen     int64
	address string
	at      time.Time
	books   []*source.Book
}

type kiwixTotalsEntry struct {
	at     time.Time
	totals map[string]int
}

type kiwixPageEntry struct {
	at   time.Time
	page *DriveLiveText
}

// kiwixCache holds what live calls reuse for a while: catalogs by source, books' totals by search, pages by path.
var kiwixCache = struct {
	sync.Mutex
	catalogs map[int64]*kiwixCatalogEntry
	totals   map[string]*kiwixTotalsEntry
	pages    map[string]*kiwixPageEntry
}{catalogs: map[int64]*kiwixCatalogEntry{}, totals: map[string]*kiwixTotalsEntry{}, pages: map[string]*kiwixPageEntry{}}

func kiwixFor(s *anorak_model.DocSource) (*source.Kiwix, error) {
	return source.NewKiwix(s.Address, docSourceClient())
}

// kiwixCatalog is the library's catalog, read live when fresh or when the one kept is older than kiwixCatalogTTL.
func kiwixCatalog(ctx context.Context, s *anorak_model.DocSource, k *source.Kiwix, fresh bool) ([]*source.Book, error) {
	kiwixCache.Lock()
	e := kiwixCache.catalogs[s.ID]
	kiwixCache.Unlock()
	if !fresh && e != nil && e.gen == s.Gen && e.address == s.Address && time.Since(e.at) < kiwixCatalogTTL {
		return e.books, nil
	}
	books, err := k.Catalog(ctx)
	if err != nil {
		return nil, err
	}
	kiwixCache.Lock()
	defer kiwixCache.Unlock()
	for id, old := range kiwixCache.catalogs {
		if time.Since(old.at) >= kiwixCatalogTTL {
			delete(kiwixCache.catalogs, id)
		}
	}
	kiwixCache.catalogs[s.ID] = &kiwixCatalogEntry{gen: s.Gen, address: s.Address, at: time.Now(), books: books}
	return books, nil
}

// DocSourceBookNames are a library's chosen books, nil for its catalog's first source.KiwixMaxBooks.
func DocSourceBookNames(s *anorak_model.DocSource) []string {
	var names []string
	if s.Books == "" || json.Unmarshal([]byte(s.Books), &names) != nil || len(names) == 0 {
		return nil
	}
	return names
}

// DocSourceCatalog is the library's catalog as its last refresh read it.
func DocSourceCatalog(s *anorak_model.DocSource) []*source.Book {
	var books []*source.Book
	if s.Catalog != "" {
		_ = json.Unmarshal([]byte(s.Catalog), &books)
	}
	return books
}

// chosenKiwixBooks are the books a search covers, in the catalog's order; a chosen book the catalog no longer lists
// fails it.
func chosenKiwixBooks(catalog []*source.Book, names []string) ([]*source.Book, error) {
	if names == nil {
		return catalog[:min(len(catalog), source.KiwixMaxBooks)], nil
	}
	var books []*source.Book
	for _, b := range catalog {
		if slices.Contains(names, b.Name) {
			books = append(books, b)
		}
	}
	if len(books) < len(names) {
		for _, n := range names {
			if !slices.ContainsFunc(books, func(b *source.Book) bool { return b.Name == n }) {
				return nil, &source.BookError{Book: &source.Book{Name: n, Title: n}, Err: errors.New("gone from the library: untick it on the source's page")}
			}
		}
	}
	return books[:min(len(books), source.KiwixMaxBooks)], nil
}

// DocSourceBook is a book of a library's catalog as its source's page offers it.
type DocSourceBook struct {
	*source.Book
	Chosen bool
}

// DocSourceBooks lists the person's library's catalog, as its last refresh read it, with the chosen books ticked.
func DocSourceBooks(ctx context.Context, doer *user_model.User, id int64) ([]*DocSourceBook, int, error) {
	s, err := GetDocSource(ctx, doer, id)
	if err != nil {
		return nil, 0, err
	}
	catalog := DocSourceCatalog(s)
	chosen, _ := chosenKiwixBooks(catalog, DocSourceBookNames(s))
	list := make([]*DocSourceBook, len(catalog))
	for i, b := range catalog {
		list[i] = &DocSourceBook{Book: b, Chosen: slices.ContainsFunc(chosen, func(c *source.Book) bool { return c.Name == b.Name })}
	}
	return list, len(chosen), nil
}

// SetDocSourceBooks picks the books the person's library is searched in: names its catalog lists, at most
// source.KiwixMaxBooks.
func SetDocSourceBooks(ctx context.Context, doer *user_model.User, id int64, names []string) error {
	if _, err := GetDocSource(ctx, doer, id); err != nil {
		return err
	}
	return globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(id), func(ctx context.Context) error {
		s, err := anorak_model.GetDocSource(ctx, doer.ID, id)
		if err != nil {
			return err
		} else if s == nil || !s.IsLive() {
			return ErrDocSourceNotExist
		}
		var picked []string
		for _, b := range DocSourceCatalog(s) {
			if slices.Contains(names, b.Name) {
				picked = append(picked, b.Name)
			}
		}
		switch {
		case len(picked) == 0:
			return errKiwixBooksNone
		case len(picked) > source.KiwixMaxBooks:
			return errKiwixBooksMax
		}
		data, err := json.Marshal(picked)
		if err != nil {
			return err
		}
		s.Books = string(data)
		_, err = anorak_model.UpdateDocSource(ctx, s, "books")
		return err
	})
}

// refreshKiwixSource reads a library's catalog again, as its fetch: ok with the books it lists, or failed keeping the
// last catalog. LastFetchedUnix is when it last answered.
func refreshKiwixSource(ctx context.Context, src *anorak_model.DocSource) error {
	var books []*source.Book
	k, err := kiwixFor(src)
	if err == nil {
		books, err = kiwixCatalog(ctx, src, k, true)
	}
	if ctx.Err() != nil {
		return nil // a shutdown: the next pass tries again
	}
	var data []byte
	if err == nil {
		if data, err = json.Marshal(books); err != nil {
			return err
		}
	}
	err2 := globallock.LockAndDo(ctx, src.LockKey(), func(ctx context.Context) error {
		cur, getErr := anorak_model.GetDocSourceByID(ctx, src.ID)
		if getErr != nil || cur == nil || cur.Gen != src.Gen {
			return getErr
		}
		now := timeutil.TimeStampNow()
		cols := []string{"state", "error", "next_fetch_unix"}
		cur.NextFetchUnix = nextDocSourceFetch(cur.Refresh, now)
		if err != nil {
			cur.State, cur.Error = anorak_model.DocSourceFailed, cutDocSourceError(err.Error())
		} else {
			cur.State, cur.Error, cur.Catalog, cur.Pages, cur.LastFetchedUnix = anorak_model.DocSourceOK, "", string(data), len(books), now
			cols = append(cols, "catalog", "pages", "last_fetched_unix")
		}
		_, updateErr := anorak_model.UpdateDocSourceCols(ctx, cur, cols...)
		return updateErr
	})
	return err2
}

// liveBooks are the books a library's search covers, with their current content IDs.
func liveBooks(ctx context.Context, s *anorak_model.DocSource, k *source.Kiwix, fresh bool) ([]*source.Book, error) {
	catalog, err := kiwixCatalog(ctx, s, k, fresh)
	if err != nil {
		return nil, err
	}
	return chosenKiwixBooks(catalog, DocSourceBookNames(s))
}

func kiwixTotalsKey(s *anorak_model.DocSource, keyword string) string {
	return strconv.FormatInt(s.ID, 10) + "/" + strconv.FormatInt(s.Gen, 10) + "/" + keyword
}

func kiwixTotals(key string) map[string]int {
	kiwixCache.Lock()
	defer kiwixCache.Unlock()
	if e := kiwixCache.totals[key]; e != nil && time.Since(e.at) < kiwixCatalogTTL {
		return e.totals
	}
	return nil
}

func keepKiwixTotals(key string, totals map[string]int) {
	kiwixCache.Lock()
	defer kiwixCache.Unlock()
	if len(kiwixCache.totals) >= kiwixTotalsMax {
		clear(kiwixCache.totals)
	}
	kiwixCache.totals[key] = &kiwixTotalsEntry{at: time.Now(), totals: totals}
}

// liveErr is a library's failure as the Drive and agents get it; a context ending is passed on.
func liveErr(ctx context.Context, s *anorak_model.DocSource, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if ae, ok := errors.AsType[*source.AddressError](err); ok {
		err = errors.New(ae.Msg)
	}
	return &DocSourceLiveError{Source: s.Name, Err: err}
}

// searchDriveLive is a search of one library the Drive covers: limit merged hits from the skip-th on. A book whose
// content ID went stale meanwhile reads the catalog again once.
func searchDriveLive(ctx context.Context, d Drive, s *anorak_model.DocSource, keyword string, skip, limit int) (*DriveSearchResult, error) {
	k, err := kiwixFor(s)
	if err != nil {
		return nil, liveErr(ctx, s, err)
	}
	key := kiwixTotalsKey(s, keyword)
	var totals map[string]int
	if skip > 0 { // a search's first page asks every book afresh; later pages page through the totals it got
		totals = kiwixTotals(key)
	}
	var res *source.LiveResult
	for fresh := range 2 {
		books, err := liveBooks(ctx, s, k, fresh == 1)
		if err == nil {
			res, err = k.Search(ctx, books, keyword, skip, limit, totals)
		}
		if fresh == 0 && errors.Is(err, source.ErrKiwixNotFound) {
			continue
		} else if err != nil {
			return nil, liveErr(ctx, s, err)
		}
		break
	}
	keepKiwixTotals(key, res.Totals)
	if _, err := driveSource(ctx, d, s.ID); err != nil { // unlinked, paused or deleted while the library answered
		return nil, err
	}
	result := &DriveSearchResult{Hits: len(res.Hits), Total: res.Total, About: true, Files: make([]*DriveSearchFile, 0, len(res.Hits))}
	for i, h := range res.Hits {
		file := &DriveSearchFile{Hit: skip + i, Source: s, Live: &DriveLivePage{BookTitle: h.Book.Title, Title: h.Title, Path: h.Book.Name + "/" + h.Path, URL: h.URL}}
		if file.Live.Title == "" {
			file.Live.Title = file.Live.Path
		}
		if len(h.Snippet) > 0 {
			parts := make([]docs_indexer.SnippetPart, len(h.Snippet))
			for j, m := range h.Snippet {
				parts[j] = docs_indexer.SnippetPart{Text: m.Text, Match: m.Match}
			}
			file.Snippets = []DriveSnippet{{Parts: parts}}
		}
		result.Files = append(result.Files, file)
	}
	return result, nil
}

// DriveLivePage is a library's page a live search found. Path is its book's name and its path within the book.
type DriveLivePage struct {
	BookTitle string
	Title     string
	Path      string
	URL       string
}

// DriveLiveText is a library's page read live, its text as the Drive's extractors read it. Revision stands for the
// book's content ID, so a cursor from before a library update starts over.
type DriveLiveText struct {
	Source    *anorak_model.DocSource
	BookTitle string
	Path      string
	URL       string
	Title     string
	MediaType string
	State     anorak_model.DocTextState
	Reason    string
	Cut       bool
	Revision  int64
	Parts     []snippetText
	Read      time.Time
}

func liveRevision(content string) int64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(content))
	return max(int64(h.Sum64()&math.MaxInt64), 1)
}

// ReadDriveLive reads a page of a library the Drive covers (callers check CanReadDocs for a repo's): path is a book's
// name and the page's path within it, as a live search gave it. Pages are kept briefly for paging, never stored.
func ReadDriveLive(ctx context.Context, d Drive, sourceID int64, path string) (*DriveLiveText, error) {
	s, err := driveSource(ctx, d, sourceID)
	if err != nil {
		return nil, err
	} else if !s.IsLive() {
		return nil, ErrDocSourceNotExist
	}
	name, p, _ := strings.Cut(path, "/")
	if !source.ValidKiwixPath(p) {
		return nil, errDocSourceLivePage
	}
	k, err := kiwixFor(s)
	if err != nil {
		return nil, liveErr(ctx, s, err)
	}
	var page *DriveLiveText
	for fresh := range 2 {
		books, err := liveBooks(ctx, s, k, fresh == 1)
		if err != nil {
			return nil, liveErr(ctx, s, err)
		}
		i := slices.IndexFunc(books, func(b *source.Book) bool { return b.Name == name })
		if i < 0 {
			return nil, errDocSourceLivePage
		}
		if page, err = readLivePage(ctx, s, k, books[i], p); fresh == 0 && errors.Is(err, source.ErrKiwixNotFound) {
			continue
		} else if errors.Is(err, source.ErrKiwixNotFound) {
			return nil, errDocSourceLivePage
		} else if err != nil {
			return nil, liveErr(ctx, s, err)
		}
		break
	}
	if _, err := driveSource(ctx, d, s.ID); err != nil { // unlinked, paused or deleted while the library answered
		return nil, err
	}
	answer := *page
	answer.Source = s
	return &answer, nil
}

func readLivePage(ctx context.Context, s *anorak_model.DocSource, k *source.Kiwix, b *source.Book, p string) (*DriveLiveText, error) {
	key := strconv.FormatInt(s.ID, 10) + "/" + strconv.FormatInt(s.Gen, 10) + "/" + b.Content + "/" + p
	kiwixCache.Lock()
	e := kiwixCache.pages[key]
	kiwixCache.Unlock()
	if e != nil && time.Since(e.at) < kiwixCatalogTTL {
		return e.page, nil
	}
	lp, err := k.Read(ctx, b.Content, p)
	if err != nil {
		return nil, err
	}
	work, err := readSourcePage(ctx, &source.Page{MediaType: lp.MediaType, Body: lp.Body})
	if err != nil {
		return nil, err
	}
	page := &DriveLiveText{
		BookTitle: b.Title, Path: b.Name + "/" + p, URL: lp.URL, Title: lp.Title, MediaType: lp.MediaType, State: work.state,
		Reason: work.err, Cut: work.cut, Revision: liveRevision(b.Content), Read: time.Now(),
	}
	if page.State == "" {
		page.State = anorak_model.DocTextNone
	}
	for i, part := range work.parts {
		page.Parts = append(page.Parts, snippetText{Part: i, Page: part.Page, Text: part.Text})
	}
	kiwixCache.Lock()
	defer kiwixCache.Unlock()
	if len(kiwixCache.pages) >= kiwixPagesMax {
		for oldKey, old := range kiwixCache.pages {
			if time.Since(old.at) >= kiwixCatalogTTL || len(kiwixCache.pages) >= kiwixPagesMax {
				delete(kiwixCache.pages, oldKey)
			}
		}
	}
	kiwixCache.pages[key] = &kiwixPageEntry{at: time.Now(), page: page}
	return page, nil
}
