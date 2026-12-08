// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strconv"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/anorak/docs/text"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/cron"
)

// Fetching outside sources: one crawl at a time per instance (a unique queue with one worker), a source never twice at
// once (its crawl lock). The crawler alone writes a source's pages, a batch at a time under the source's lock, where it
// first checks the source is still the one it started on, then publishes what changed. A pass every 10 minutes queues
// due sources, republishes pages the index lags behind on and finishes deleted sources.

const (
	docSourceBatch    = 20
	docSourcePassRows = 200
)

var (
	docsSourcesQueue *queue.WorkerPoolQueue[int64]

	// docSourceClient reaches only what [security] ALLOWED_HOST_LIST and EGRESS_MODE allow, checked at every dial.
	docSourceClient = func() *http.Client {
		return &http.Client{Transport: egress.NewSecurityPolicy("anorak-docs-sources").NewHTTPTransport()}
	}
	docSourceCrawlTime   = time.Hour
	beforeDocSourceBatch = func(int64) {} // tests change the source here

	errDocSourceStale = errors.New("the source was changed or deleted during the crawl")
)

func docsSourcesTempDir() string {
	return filepath.Join(setting.AppDataPath, "tmp", "anorak-docs-sources")
}

func docSourceScope(id int64) docs_indexer.Scope {
	return docs_indexer.Scope{Kind: docs_indexer.ScopeSource, ID: id}
}

var initDocsSources = func(ctx context.Context) error {
	if err := text.SweepTempDir(docsSourcesTempDir()); err != nil { // before the worker starts
		log.Error("%s drive sources: sweep %s: %v", logPrefix, docsSourcesTempDir(), err)
	}
	cfg, err := setting.GetQueueSettings(setting.CfgProvider, "anorak_docs_sources")
	if err != nil {
		return err
	}
	cfg.MaxWorkers, cfg.BatchLength = 1, 1
	q, err := queue.NewWorkerPoolQueueWithContext(ctx, "anorak_docs_sources", cfg, func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := crawlDocSource(ctx, id); err != nil {
				log.Error("%s drive sources: fetch source %d: %v", logPrefix, id, err)
			}
		}
		return nil
	}, true)
	if err != nil {
		return err
	}
	queue.GetManager().AddManagedQueue(q)
	docsSourcesQueue = q
	go graceful.GetManager().RunWithCancel(q)
	return cron.RegisterTask("anorak_docs_sources", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return DocsSourcesPass(ctx) })
}

func pushDocSource(id int64) {
	if docsSourcesQueue == nil {
		return
	}
	if err := docsSourcesQueue.Push(id); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s drive sources: queue source %d: %v", logPrefix, id, err)
	}
}

// docsSourcesIndexOpen catches up once the index is open: deleted sources, and pages a new index doesn't hold.
func docsSourcesIndexOpen(ctx context.Context) {
	if err := finishDeletedDocSources(ctx); err != nil {
		log.Error("%s drive sources: finish deleted sources: %v", logPrefix, err)
	}
	if err := republishDocSourcePages(ctx); err != nil {
		log.Error("%s drive sources: republish pages: %v", logPrefix, err)
	}
}

// DocsSourcesPass finishes deleted sources, republishes pages the index lags behind on and queues due sources.
func DocsSourcesPass(ctx context.Context) error {
	if docsIndex.Load() != nil {
		if err := finishDeletedDocSources(ctx); err != nil {
			return err
		}
		if err := republishDocSourcePages(ctx); err != nil {
			return err
		}
	}
	if !setting.AnorakDocs.OutsideSourcesOn() {
		return nil
	}
	for after := int64(0); ; {
		ids, err := anorak_model.ListDueDocSources(ctx, timeutil.TimeStampNow(), after, docSourcePassRows)
		if err != nil {
			return err
		}
		for _, id := range ids {
			pushDocSource(id)
		}
		if len(ids) < docSourcePassRows {
			return nil
		}
		after = ids[len(ids)-1]
	}
}

func finishDeletedDocSources(ctx context.Context) error {
	ids, err := anorak_model.ListDeletedDocSources(ctx, docSourcePassRows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := finishDeletedDocSource(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// finishDeletedDocSource drops a deleted source's index entries, then its row with anything a racing write left.
func finishDeletedDocSource(ctx context.Context, id int64) error {
	idx := docsIndex.Load()
	if idx == nil {
		return ErrDocsSearchNotReady
	}
	return globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(id), func(ctx context.Context) error {
		if err := (*idx).DeleteScope(ctx, docSourceScope(id)); err != nil {
			return err
		}
		return anorak_model.DropDeletedDocSource(ctx, id)
	})
}

// republishDocSourcePages publishes the pages whose done_gen lags: a crash between a batch and its publishing, or a
// new index.
func republishDocSourcePages(ctx context.Context) error {
	for after := int64(0); ; {
		list, err := anorak_model.ListDocSourcePagesBehind(ctx, after, docSourcePassRows)
		if err != nil {
			return err
		}
		bySource := map[int64][]int64{}
		for _, p := range list {
			bySource[p.SourceID], after = append(bySource[p.SourceID], p.ID), p.ID
		}
		for sourceID, ids := range bySource {
			if err := globallock.LockAndDo(ctx, anorak_model.DocSourceLockKey(sourceID), func(ctx context.Context) error {
				return publishDocSourcePages(ctx, sourceID, ids)
			}); err != nil {
				return err
			}
		}
		if len(list) < docSourcePassRows {
			return nil
		}
	}
}

// publishDocSourcePages puts pages into the index and records the generation it holds. The caller holds the source's
// lock, so no write changes the pages meanwhile.
func publishDocSourcePages(ctx context.Context, sourceID int64, ids []int64) error {
	idx := docsIndex.Load()
	if idx == nil {
		return ErrDocsSearchNotReady
	}
	pages, err := anorak_model.GetDocSourcePagesByIDs(ctx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		p := pages[id]
		if p == nil || p.SourceID != sourceID || p.DoneGen == p.Gen {
			continue
		}
		parts, err := anorak_model.GetDocSourceParts(ctx, p.ID)
		if err != nil {
			return err
		}
		entry := &docs_indexer.Entry{Scope: docSourceScope(sourceID), Source: docs_indexer.SourcePage, Key: strconv.FormatInt(p.ID, 10), Gen: p.Gen, Updated: int64(p.FetchedUnix), Title: p.Title}
		for _, part := range parts {
			entry.Parts = append(entry.Parts, docs_indexer.Part{Page: part.Page, Text: part.Text})
		}
		if err := (*idx).Replace(ctx, entry); err != nil {
			return err
		}
		if _, err := anorak_model.FinishDocSourcePage(ctx, p.ID, p.Gen); err != nil {
			return err
		}
	}
	return nil
}

// sourceWork is a fetched page with its text read, waiting for its batch.
type sourceWork struct {
	page  *source.Page
	state anorak_model.DocTextState
	cut   bool
	err   string
	parts []*anorak_model.DocSourcePart
}

// docSourceCrawl is one run of a source.
type docSourceCrawl struct {
	src    *anorak_model.DocSource
	run    int64
	batch  []*sourceWork
	commit string // a git repository's commit the run read
}

// crawlDocSource fetches a source once, a library's catalog for a library: what it reaches is written in batches, and
// a complete crawl removes the pages it didn't reach. A failed address keeps everything; the hour limit, a shutdown or
// a git repository's limits keep everything too (partial).
func crawlDocSource(ctx context.Context, id int64) error {
	locked, release, err := globallock.TryLock(ctx, "anorak_docs_source_crawl_"+strconv.FormatInt(id, 10))
	if err != nil || !locked {
		return err
	}
	defer release()
	if !setting.AnorakDocs.OutsideSourcesOn() {
		return nil
	}
	src, err := anorak_model.GetDocSourceByID(ctx, id)
	if err != nil || src == nil {
		return err
	}
	if src.IsLive() {
		return refreshKiwixSource(ctx, src)
	}
	c := &docSourceCrawl{src: src, run: src.Run + 1}
	if err := c.locked(ctx, func(ctx context.Context, cur *anorak_model.DocSource) error {
		cur.Run, cur.State, cur.Error = c.run, anorak_model.DocSourceFetching, ""
		_, err := anorak_model.UpdateDocSourceCols(ctx, cur, "run", "state", "error")
		return err
	}); errors.Is(err, errDocSourceStale) {
		return nil
	} else if err != nil {
		return err
	}
	var login *source.Login
	if src.HasLogin() {
		if login, err = decryptDocSourceLogin(src); err != nil {
			return c.finish(ctx, anorak_model.DocSourceFailed, err.Error(), false)
		}
	}
	var crawler source.Crawler
	if src.IsGit() {
		crawler, err = source.NewGit(src.Address, src.Branch, src.Folder, login, docsSourcesTempDir())
	} else {
		crawler, err = source.NewWebsite(src.Address, login, docSourceClient())
	}
	if err != nil {
		return c.finish(ctx, anorak_model.DocSourceFailed, err.Error(), false)
	}
	known, err := c.known(ctx)
	if err != nil {
		return err
	}
	commit := src.HeadCommit
	for _, k := range known {
		if k.ETag == "" { // read by older extractors, or failed: the tree is read again
			commit = ""
		}
	}
	crawlCtx, cancel := context.WithTimeout(ctx, docSourceCrawlTime)
	defer cancel()
	opts := source.CrawlOptions{Cap: max(min(src.PageCap, setting.AnorakDocs.MaxSourcePages), 1), Known: known, Commit: commit}
	res, err := crawler.Crawl(crawlCtx, opts, func(p *source.Page) error {
		work, err := readSourcePage(crawlCtx, p)
		if err != nil {
			return err
		}
		if c.batch = append(c.batch, work); len(c.batch) >= docSourceBatch {
			return c.flush(ctx)
		}
		return nil
	})
	if errors.Is(err, errDocSourceStale) {
		return nil
	}
	saveCtx := ctx
	if ctx.Err() != nil { // a shutdown: keep what was fetched, briefly
		var cancelSave context.CancelFunc
		saveCtx, cancelSave = context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancelSave()
	}
	if flushErr := c.flush(saveCtx); errors.Is(flushErr, errDocSourceStale) {
		return nil
	} else if flushErr != nil {
		return flushErr
	}
	c.commit = res.Commit
	addressErr, isAddress := errors.AsType[*source.AddressError](err)
	stopped, isStopped := errors.AsType[*source.StoppedError](err)
	switch {
	case ctx.Err() != nil:
		return c.finish(saveCtx, anorak_model.DocSourcePartial, fmt.Sprintf("stopped by a server shutdown, kept %d pages", res.Pages), false)
	case crawlCtx.Err() != nil:
		return c.finish(saveCtx, anorak_model.DocSourcePartial, fmt.Sprintf("stopped after an hour, kept %d pages", res.Pages), false)
	case isAddress:
		return c.finish(saveCtx, anorak_model.DocSourceFailed, addressErr.Msg, false)
	case isStopped:
		return c.finish(saveCtx, anorak_model.DocSourcePartial, stopped.Msg, false)
	case err != nil:
		_ = c.finish(saveCtx, anorak_model.DocSourceFailed, "the fetch stopped on an error; the server log has it", false)
		return err
	}
	return c.finish(saveCtx, anorak_model.DocSourceOK, "", res.Complete)
}

// locked runs f under the source's lock with the source reloaded, errDocSourceStale when it was deleted, its address
// or login changed, or another crawl took over.
func (c *docSourceCrawl) locked(ctx context.Context, f func(ctx context.Context, cur *anorak_model.DocSource) error) error {
	return globallock.LockAndDo(ctx, c.src.LockKey(), func(ctx context.Context) error {
		cur, err := anorak_model.GetDocSourceByID(ctx, c.src.ID)
		if err != nil {
			return err
		}
		if cur == nil || cur.Gen != c.src.Gen || cur.Run != c.run && cur.Run != c.run-1 {
			return errDocSourceStale
		}
		return f(ctx, cur)
	})
}

// known maps the source's pages for conditional requests; a page whose text was read by older extractors or with
// another limit gets no validators, so it is fetched and read again.
func (c *docSourceCrawl) known(ctx context.Context) (map[string]source.Known, error) {
	known := map[string]source.Known{}
	for after := int64(0); ; {
		list, err := anorak_model.ListDocSourcePagesAfter(ctx, c.src.ID, after, docSourcePassRows)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			k := source.Known{SHA256: p.SHA256}
			if p.Extractor == text.Version && p.MaxText == setting.AnorakDocs.MaxTextSize && p.FetchError == "" {
				k.ETag, k.LastModified = p.ETag, p.LastModified
			} else {
				k.SHA256 = ""
			}
			known[p.Path], after = k, p.ID
		}
		if len(list) < docSourcePassRows {
			return known, nil
		}
	}
}

// readSourcePage reads a fetched page's text with the Drive's extractors. A page that can't be read is a result.
func readSourcePage(ctx context.Context, p *source.Page) (*sourceWork, error) {
	work := &sourceWork{page: p}
	if p.Unchanged || p.Err != "" {
		return work, nil
	}
	if p.Reason != "" {
		work.state, work.err, work.parts = anorak_model.DocTextFailed, p.Reason, []*anorak_model.DocSourcePart{}
		return work, nil
	}
	res, err := text.Extract(ctx, p.MediaType, bytes.NewReader(p.Body), int64(len(p.Body)), text.Options{
		MaxText: setting.AnorakDocs.MaxTextSize, Timeout: setting.AnorakDocs.ExtractTimeout, TempDir: docsSourcesTempDir(), Executable: setting.AppPath,
	})
	failure, isFailure := errors.AsType[*text.Error](err)
	switch {
	case isFailure:
		work.state, work.err = anorak_model.DocTextFailed, failure.Reason
	case errors.Is(err, text.ErrNoExtractor):
		work.state = anorak_model.DocTextNone
	case err != nil:
		return nil, err
	default:
		work.state, work.cut = anorak_model.DocTextNone, res.Cut
		for _, part := range res.Parts {
			work.parts = append(work.parts, &anorak_model.DocSourcePart{Page: part.Page, Text: part.Text})
		}
		if len(work.parts) > 0 {
			work.state = anorak_model.DocTextFound
		}
	}
	if work.parts == nil {
		work.parts = []*anorak_model.DocSourcePart{} // replaces old parts with none
	}
	return work, nil
}

// flush writes the batch under the source's lock and publishes the pages that changed.
func (c *docSourceCrawl) flush(ctx context.Context) error {
	if len(c.batch) == 0 {
		return nil
	}
	batch := c.batch
	c.batch = nil
	beforeDocSourceBatch(c.src.ID)
	return c.locked(ctx, func(ctx context.Context, _ *anorak_model.DocSource) error {
		var changed []int64
		if err := db.WithTx(ctx, func(ctx context.Context) error {
			paths := make([]string, len(batch))
			for i, w := range batch {
				paths[i] = w.page.Path
			}
			existing, err := anorak_model.GetDocSourcePagesByPaths(ctx, c.src.ID, paths)
			if err != nil {
				return err
			}
			now := timeutil.TimeStampNow()
			for _, w := range batch {
				p := w.page
				row := existing[p.Path]
				if row == nil && (p.Err != "" || p.Unchanged) {
					continue // removed meanwhile, or never kept
				}
				if row == nil {
					row = &anorak_model.DocSourcePage{SourceID: c.src.ID, Path: p.Path}
					existing[p.Path] = row
				}
				row.Run, row.FetchedUnix, row.URL = c.run, now, p.URL
				var parts []*anorak_model.DocSourcePart
				switch {
				case p.Err != "":
					row.FetchError = cutDocSourceError(p.Err)
				case p.Unchanged:
					row.FetchError = ""
					if p.ETag != "" || p.LastModified != "" {
						row.ETag, row.LastModified = p.ETag, p.LastModified
					}
				default:
					row.Title, row.MediaType, row.SHA256, row.ETag, row.LastModified, row.FetchError = p.Title, p.MediaType, p.SHA256, p.ETag, p.LastModified, ""
					row.State, row.Error, row.Cut, row.Extractor, row.MaxText = w.state, w.err, w.cut, text.Version, setting.AnorakDocs.MaxTextSize
					row.Gen++
					parts = w.parts
				}
				if err := anorak_model.SaveDocSourcePage(ctx, row, parts); err != nil {
					return err
				}
				if parts != nil {
					changed = append(changed, row.ID)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if err := publishDocSourcePages(ctx, c.src.ID, changed); err != nil && !errors.Is(err, ErrDocsSearchNotReady) {
			log.Error("%s drive sources: publish pages of source %d: %v", logPrefix, c.src.ID, err) // the pass republishes them
		}
		return nil
	})
}

// finish records how the crawl ended; a complete one first removes the pages it didn't reach, with their entries.
func (c *docSourceCrawl) finish(ctx context.Context, state anorak_model.DocSourceState, msg string, complete bool) error {
	if complete {
		for {
			done := false
			if err := c.locked(ctx, func(ctx context.Context, _ *anorak_model.DocSource) error {
				list, err := anorak_model.ListDocSourcePagesNotIn(ctx, c.src.ID, c.run, docSourcePassRows)
				if err != nil {
					return err
				}
				done = len(list) < docSourcePassRows
				ids := make([]int64, len(list))
				keys := make([]string, len(list))
				for i, p := range list {
					ids[i], keys[i] = p.ID, strconv.FormatInt(p.ID, 10)
				}
				if idx := docsIndex.Load(); idx != nil && len(keys) > 0 {
					if err := (*idx).Delete(ctx, docSourceScope(c.src.ID), docs_indexer.SourcePage, keys...); err != nil {
						return err
					}
				}
				return anorak_model.DeleteDocSourcePagesByIDs(ctx, c.src.ID, ids)
			}); errors.Is(err, errDocSourceStale) {
				return nil
			} else if err != nil {
				return err
			}
			if done {
				break
			}
		}
	}
	err := c.locked(ctx, func(ctx context.Context, cur *anorak_model.DocSource) error {
		n, err := anorak_model.CountDocSourcePages(ctx, c.src.ID)
		if err != nil {
			return err
		}
		now := timeutil.TimeStampNow()
		cur.State, cur.Error, cur.Pages, cur.LastFetchedUnix = state, cutDocSourceError(msg), int(n), now
		cur.NextFetchUnix = nextDocSourceFetch(cur.Refresh, now)
		if state == anorak_model.DocSourceOK && c.commit != "" {
			cur.HeadCommit = c.commit
		}
		_, err = anorak_model.UpdateDocSourceCols(ctx, cur, "state", "error", "pages", "last_fetched_unix", "next_fetch_unix", "head_commit")
		return err
	})
	if errors.Is(err, errDocSourceStale) {
		return nil
	}
	return err
}
