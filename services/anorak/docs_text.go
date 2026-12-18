// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/anorak/docs/text"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/services/cron"

	"golang.org/x/sync/singleflight"
)

// Drive search (issue 482, docs/anorak/design.md "Docs and artifacts"),
// tasks' artifacts too: every change to a Drive file bumps its anorak_doc_search row in its transaction and pushes its ID; the worker reads
// the latest revision's text once, publishes the file to the index and records the generation it published, unless a
// newer change came in meanwhile. A pass at start and every 10 minutes pushes whatever lags behind.

const (
	docsIndexEpochKey = "anorak_docs_index_epoch"
	docsSearchBatch   = 200
	DocsSearchPage    = 20
	docsSnippetWidth  = 200
	docsSnippetsMax   = 3
)

var (
	docsIndex       atomic.Pointer[docs_indexer.Indexer] // nil until it is open
	docsSearchQueue *queue.WorkerPoolQueue[int64]

	ErrDocsSearchNotReady = errors.New("drive search is getting ready")
	errDocTextLater       = errors.New("the text is read in the background")

	beforeFinishDocSearch = func(int64) {} // tests change the doc here

	docTextFlight  singleflight.Group       // a revision's text is read once at a time in this process, by the worker or an agent
	docTextNow     = make(chan struct{}, 2) // agents' reads of text not read yet, at once
	docTextReading = func(int64) {}         // tests count reads here
)

func docsTextTempDir() string { return filepath.Join(setting.AppDataPath, "tmp", "anorak-docs-text") }

// initDocsSearch opens the index in the background, so the Drive works while it opens, and starts the worker once it
// is open. A broken index leaves search off with an error in the log; deleting its folder rebuilds it.
var initDocsSearch = func(ctx context.Context) error {
	if err := initHistorySearch(ctx); err != nil {
		return err
	}
	docsSearchQueue = queue.CreateUniqueQueue(ctx, "anorak_docs_search", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := indexDocSearch(ctx, id); err != nil {
				log.Error("%s drive search: index doc %d: %v", logPrefix, id, err) // the pass retries it
			}
		}
		return nil
	})
	if docsSearchQueue == nil {
		return errors.New("unable to create the anorak_docs_search queue")
	}
	anorak_model.DocsRemoved = func() {
		go func() {
			ctx := graceful.GetManager().ShutdownContext()
			pushDocsSearchBehind(ctx)
			if err := finishDeletedDocSources(ctx); err != nil {
				log.Error("%s drive sources: finish deleted sources: %v", logPrefix, err) // the pass retries them
			}
		}()
	}
	go func() {
		defer func() {
			if err := recover(); err != nil {
				log.Error("%s drive search: open the index at %s: %v; delete that folder to rebuild it", logPrefix, setting.AnorakDocs.IndexerPath, err)
			}
		}()
		if err := text.SweepTempDir(docsTextTempDir()); err != nil { // before the worker starts, so no extraction is live
			log.Error("%s drive search: sweep %s: %v", logPrefix, docsTextTempDir(), err)
		}
		idx := docs_indexer.NewBleveIndexer(setting.AnorakDocs.IndexerPath)
		if _, err := idx.Init(ctx); err != nil {
			log.Error("%s drive search: open the index at %s: %v; delete that folder to rebuild it", logPrefix, setting.AnorakDocs.IndexerPath, err)
			return
		}
		if err := syncDocsIndexEpoch(ctx, idx.Epoch()); err != nil {
			log.Error("%s drive search: %v", logPrefix, err)
			idx.Close()
			return
		}
		docsIndex.Store(&idx)
		graceful.GetManager().RunAtTerminate(idx.Close)
		go graceful.GetManager().RunWithCancel(docsSearchQueue)
		pushDocsSearchBehind(ctx)
		docsSourcesIndexOpen(ctx)
		historyIndexOpen(ctx)
	}()
	return cron.RegisterTask("anorak_docs_search", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error { return DocsSearchPass(ctx) })
}

// syncDocsIndexEpoch marks every file as not indexed when the index isn't the one the database last published to: a
// new index, or one deleted or swapped since. One transaction, so an interrupted rebuild carries on from what lags.
func syncDocsIndexEpoch(ctx context.Context, epoch string) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		last, err := system_model.GetAppStateContent(ctx, docsIndexEpochKey)
		if err != nil || last == epoch {
			return err
		}
		if err := anorak_model.ResetDocSearch(ctx); err != nil {
			return err
		}
		if err := anorak_model.ResetHistorySearch(ctx); err != nil {
			return err
		}
		return system_model.SaveAppStateContent(ctx, docsIndexEpochKey, epoch)
	})
}

func bumpDocSearch(ctx context.Context, docList ...*anorak_model.Doc) error {
	for _, d := range docList {
		if err := anorak_model.BumpDocSearch(ctx, d.Scope(), d.ID); err != nil {
			return err
		}
	}
	return nil
}

// pushDocSearch asks the worker to index docs after a change commits. Only a hint: the pass catches a lost push.
func pushDocSearch(docList ...*anorak_model.Doc) {
	for _, d := range docList {
		pushDocSearchID(d.ID)
	}
}

func pushDocSearchID(id int64) {
	if docsSearchQueue == nil {
		return
	}
	if err := docsSearchQueue.Push(id); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
		log.Warn("%s drive search: push doc %d: %v", logPrefix, id, err)
	}
}

// DocsSearchPass gives Drive files from before search, or left without a row by a crash, their rows, marks files whose
// text older extractors or another limit read for a refresh, and pushes every file that lags behind or needs one.
func DocsSearchPass(ctx context.Context) error {
	for after := int64(0); ; {
		list, err := anorak_model.ListDocsWithoutSearch(ctx, after, docsSearchBatch)
		if err != nil {
			return err
		}
		byScope := map[anorak_model.DocScope][]int64{}
		for _, d := range list {
			byScope[d.Scope()], after = append(byScope[d.Scope()], d.ID), d.ID
		}
		for scope, ids := range byScope {
			if err := globallock.LockAndDo(ctx, scope.LockKey(), func(ctx context.Context) error {
				return db.WithTx(ctx, func(ctx context.Context) error {
					found, err := anorak_model.GetDocsByIDs(ctx, scope, ids)
					if err != nil {
						return err
					}
					rows, err := anorak_model.GetDocSearches(ctx, ids)
					if err != nil {
						return err
					}
					for _, id := range ids {
						if found[id] != nil && rows[id] == nil {
							if err := anorak_model.BumpDocSearch(ctx, scope, id); err != nil {
								return err
							}
						}
					}
					return nil
				})
			}); err != nil {
				return err
			}
		}
		if len(list) < docsSearchBatch {
			break
		}
	}
	for after := int64(0); ; {
		list, err := anorak_model.ListDocsWithOldText(ctx, after, docsSearchBatch, text.Version, setting.AnorakDocs.MaxTextSize)
		if err != nil {
			return err
		}
		ids := make([]int64, 0, len(list))
		for _, d := range list {
			ids, after = append(ids, d.ID), d.ID
		}
		if err := anorak_model.MarkDocSearchRefresh(ctx, ids); err != nil {
			return err
		}
		if len(list) < docsSearchBatch {
			break
		}
	}
	return pushDocsSearchBehindErr(ctx)
}

func pushDocsSearchBehind(ctx context.Context) {
	if err := pushDocsSearchBehindErr(ctx); err != nil {
		log.Error("%s drive search: list what lags behind: %v", logPrefix, err)
	}
}

func pushDocsSearchBehindErr(ctx context.Context) error {
	for after := int64(0); ; {
		ids, err := anorak_model.ListDocSearchBehind(ctx, after, docsSearchBatch)
		if err != nil {
			return err
		}
		for _, id := range ids {
			pushDocSearchID(id)
		}
		if len(ids) < docsSearchBatch {
			return nil
		}
		after = ids[len(ids)-1]
	}
}

// docsScope is the index scope of a Drive: a repo's, or a person's own.
func docsScope(scope anorak_model.DocScope) docs_indexer.Scope {
	if scope.Personal() {
		return docs_indexer.Scope{Kind: docs_indexer.ScopeUser, ID: scope.OwnerID}
	}
	return docs_indexer.Scope{Kind: docs_indexer.ScopeRepo, ID: scope.RepoID}
}

var docsSources = []string{docs_indexer.SourceDrive, docs_indexer.SourceArtifact, docs_indexer.SourceNodeArtifact}

// docSource is the index source of a Drive file, or of an artifact of this task: who may read it. A file in Deleted
// files has none.
func docSource(doc *anorak_model.Doc, task *anorak_model.AgentTask) string {
	switch {
	case doc.Kind == docs.KindDoc:
		return docs_indexer.SourceDrive
	case doc.Kind != docs.KindArtifact || task == nil:
		return ""
	case task.NodeRunID != 0:
		return docs_indexer.SourceNodeArtifact
	}
	return docs_indexer.SourceArtifact
}

// DriveReader is which of a repo's searchable files a reader may see besides its Drive files, which every caller
// already checked (CanReadDocs).
type DriveReader struct {
	Artifacts     bool // of people's tasks
	NodeArtifacts bool // of pipeline node tasks
	Sources       bool // the outside sources the Drive's search covers (DriveSources)
	Tasks         bool // people's tasks' conversations
	Issues        bool
	Pulls         bool
}

// DriveIn narrows a search to one area, everything the reader may see when zero.
type DriveIn struct {
	Kind     string // "", DriveInFiles, DriveInArtifacts or DriveInSource
	SourceID int64
}

const (
	DriveInFiles     = "files"
	DriveInArtifacts = "artifacts"
	DriveInSource    = "source"
	DriveInTasks     = "tasks"
	DriveInIssues    = "issues"
	DriveInPulls     = "pulls"
)

// ParseDriveIn reads a search's ?in=: files, artifacts or source-<id>; anything else is everything.
func ParseDriveIn(s string) DriveIn {
	switch s {
	case DriveInFiles, DriveInArtifacts:
		return DriveIn{Kind: s}
	}
	if n, ok := strings.CutPrefix(s, DriveInSource+"-"); ok {
		if id, err := strconv.ParseInt(n, 10, 64); err == nil && id > 0 {
			return DriveIn{Kind: DriveInSource, SourceID: id}
		}
	}
	return DriveIn{}
}

// DriveReaderFor is what a person with perm may see, as the artifact pages check it: tasks' artifacts with
// CanReadAgents, node tasks' only with the repo's Actions too (NodeTaskHidden).
func DriveReaderFor(ctx context.Context, perm access_model.Permission) DriveReader {
	agents := CanReadAgents(ctx, perm)
	return DriveReader{Artifacts: agents, NodeArtifacts: agents && perm.CanRead(unit_model.TypeActions)}
}

func (r DriveReader) sources() []string {
	sources := []string{docs_indexer.SourceDrive}
	if r.Artifacts {
		sources = append(sources, docs_indexer.SourceArtifact)
	}
	if r.NodeArtifacts {
		sources = append(sources, docs_indexer.SourceNodeArtifact)
	}
	return sources
}

// history are the sources of past work the reader may see.
func (r DriveReader) history() []string {
	var sources []string
	if r.Tasks {
		sources = append(sources, docs_indexer.SourceTask)
	}
	if r.Issues {
		sources = append(sources, docs_indexer.SourceIssue)
	}
	if r.Pulls {
		sources = append(sources, docs_indexer.SourcePull)
	}
	return sources
}

// historyIn is the source of past work an area names.
var historyIn = map[string]string{DriveInTasks: docs_indexer.SourceTask, DriveInIssues: docs_indexer.SourceIssue, DriveInPulls: docs_indexer.SourcePull}

func isHistorySource(source string) bool {
	return source == docs_indexer.SourceTask || source == docs_indexer.SourceIssue || source == docs_indexer.SourcePull
}

// indexDocSearch publishes one doc's latest revision, or removes a deleted doc, then records the generation it
// published. When a change bumped the row meanwhile, that is refused and the doc goes round again.
func indexDocSearch(ctx context.Context, docID int64) error {
	idx := docsIndex.Load()
	if idx == nil {
		return ErrDocsSearchNotReady
	}
	row, err := anorak_model.GetDocSearch(ctx, docID)
	if err != nil || row == nil {
		return err
	}
	key := strconv.FormatInt(docID, 10)
	scope := docsScope(row.Scope())
	var doc *anorak_model.Doc
	var task *anorak_model.AgentTask
	if !row.Deleted {
		if doc, err = anorak_model.GetDoc(ctx, row.Scope(), docID); err != nil {
			return err
		}
	}
	if doc != nil && doc.Kind == docs.KindArtifact && !row.Scope().Personal() {
		tasks, err := anorak_model.GetAgentTasksByIDs(ctx, row.RepoID, []int64{doc.TaskID})
		if err != nil {
			return err
		}
		task = tasks[doc.TaskID] // none only while its task's delete commits, which marks the row deleted
	}
	var entry *docs_indexer.Entry
	if doc != nil && (doc.Kind == docs.KindDoc || doc.Kind == docs.KindArtifact && task != nil) { // none for Deleted files
		entry = &docs_indexer.Entry{Scope: scope, Source: docSource(doc, task), Key: key, Gen: row.Gen, Updated: int64(doc.UpdatedUnix), Title: doc.Path().String()}
		if doc.Kind == docs.KindDoc && doc.OnShare() {
			if doc, err = detectShareType(ctx, doc); err != nil {
				return err
			}
		}
		if text.Has(doc.MediaType) {
			t, parts, err := readDocText(ctx, doc)
			if err != nil {
				return err
			}
			if t != nil && t.State == anorak_model.DocTextFound {
				for _, p := range parts {
					entry.Parts = append(entry.Parts, docs_indexer.Part{Page: p.Page, Text: p.Text})
				}
			}
		}
	}
	// publishing holds the doc's lock and checks the row again, so a worker that read the doc before it was deleted
	// can't put it back after another worker removed it
	again := false // pushed after the lock is let go, as an immediate queue runs the push right away
	err = globallock.LockAndDo(ctx, "anorak_docs_search_"+key, func(ctx context.Context) error {
		now, err := anorak_model.GetDocSearch(ctx, docID)
		if err != nil || now == nil {
			return err
		} else if now.Gen != row.Gen {
			again = true
			return nil
		}
		finish := anorak_model.FinishDocSearch
		for _, source := range docsSources { // all but its own, so no other source keeps counting it
			if entry == nil || source != entry.Source {
				if err := (*idx).Delete(ctx, scope, source, key); err != nil {
					return err
				}
			}
		}
		if entry != nil {
			if err := (*idx).Replace(ctx, entry); err != nil {
				return err
			}
		}
		if doc == nil {
			finish = anorak_model.DropDocSearch
		}
		beforeFinishDocSearch(docID)
		done, err := finish(ctx, docID, row.Gen)
		again = !done
		return err
	})
	if err == nil && again {
		pushDocSearchID(docID)
	}
	return err
}

// readDocText returns the latest revision's text, reading it first when that hasn't been done with the current
// extractors and limit. A file that can't be read is a result (failed); other errors are retried. Nil when the
// revision went meanwhile or its type has no extractor.
func readDocText(ctx context.Context, doc *anorak_model.Doc) (*anorak_model.DocText, []*anorak_model.DocTextPart, error) {
	t, err := latestDocText(ctx, doc, false)
	if errors.Is(err, text.ErrNoExtractor) {
		return nil, nil, nil
	} else if err != nil || t == nil {
		return nil, nil, err
	}
	parts, err := anorak_model.GetDocTextParts(ctx, t.RevisionID)
	return t, parts, err
}

// latestDocText is readDocText without the parts, text.ErrNoExtractor for a type without text. A revision's text is read
// once at a time in this process, on the server's lifetime within a deadline, as others may wait on it; each caller
// waits only as long as its own context allows. An agent's read (now) takes one of docTextNow's slots while it runs.
func latestDocText(ctx context.Context, doc *anorak_model.Doc, now bool) (*anorak_model.DocText, error) {
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil || rev == nil {
		return nil, err
	}
	maxText := setting.AnorakDocs.MaxTextSize
	current := func(ctx context.Context) (*anorak_model.DocText, error) {
		t, err := anorak_model.GetDocText(ctx, rev.ID)
		if err != nil || t == nil || t.Extractor != text.Version || t.MaxText != maxText {
			return nil, err
		}
		return t, nil
	}
	if t, err := current(ctx); err != nil || t != nil {
		return t, err
	}
	ch := docTextFlight.DoChan(strconv.FormatInt(rev.ID, 10), func() (any, error) {
		readCtx, cancel := context.WithTimeout(graceful.GetManager().ShutdownContext(), setting.AnorakDocs.ExtractTimeout+time.Minute)
		defer cancel()
		if now {
			select {
			case docTextNow <- struct{}{}:
				defer func() { <-docTextNow }()
			case <-readCtx.Done():
				return nil, readCtx.Err()
			}
		}
		if t, err := current(readCtx); err != nil || t != nil { // a read that just finished saved it
			return t, err
		}
		docTextReading(rev.ID)
		return extractDocText(readCtx, doc, rev, maxText)
	})
	select {
	case res := <-ch:
		if res.Err != nil {
			return nil, res.Err
		}
		t, _ := res.Val.(*anorak_model.DocText)
		return t, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readDriveTextNow reads the latest revision's text for an agent when it hasn't been read yet and its extractor runs in
// the server, as for Markdown, text and small HTML pages, at most two at once; a PDF waits for the worker,
// errDocTextLater meanwhile.
func readDriveTextNow(ctx context.Context, doc *anorak_model.Doc) (*anorak_model.DocText, error) {
	if e := text.Lookup(doc.MediaType); e == nil || e.InChild(doc.Size) {
		return nil, errDocTextLater
	}
	return latestDocText(ctx, doc, true)
}

func extractDocText(ctx context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision, maxText int64) (*anorak_model.DocText, error) {
	t := &anorak_model.DocText{RevisionID: rev.ID, RepoID: rev.RepoID, DocID: doc.ID, Extractor: text.Version, MaxText: maxText}
	var parts []*anorak_model.DocTextPart
	var same *anorak_model.DocText
	var err error
	if rev.SHA256 != "" { // a share's version has no hash: its bytes weren't kept
		if same, err = anorak_model.FindDocTextBySHA(ctx, doc.ID, rev.SHA256, text.Version, maxText); err != nil {
			return nil, err
		}
	}
	if same != nil && same.RevisionID != rev.ID {
		if parts, err = anorak_model.GetDocTextParts(ctx, same.RevisionID); err != nil {
			return nil, err
		}
		t.State, t.Pages, t.Cut, t.Error = same.State, same.Pages, same.Cut, same.Error
		for _, p := range parts {
			p.ID = 0
		}
	} else {
		var res *text.Result
		err = readRevisionStable(ctx, doc, rev, func(f storage.Object) (err error) {
			if !contentOf(f, rev) {
				return errDocTextLater // a newer version was found on the share: its revision's own read follows
			}
			res, err = text.Extract(ctx, rev.MediaType, f, rev.Size, text.Options{
				MaxText: maxText, Timeout: setting.AnorakDocs.ExtractTimeout, TempDir: docsTextTempDir(), Executable: setting.AppPath,
			})
			return err
		})
		failure, isFailure := errors.AsType[*text.Error](err)
		switch {
		case isFailure:
			t.State, t.Error = anorak_model.DocTextFailed, failure.Reason
			log.Info("%s drive search: read the text of doc %d revision %d: %v", logPrefix, doc.ID, rev.ID, err)
		case err != nil:
			return nil, err
		default:
			t.State, t.Pages, t.Cut = anorak_model.DocTextNone, res.Pages, res.Cut
			for _, p := range res.Parts {
				parts = append(parts, &anorak_model.DocTextPart{Page: p.Page, Text: p.Text})
			}
			if len(parts) > 0 {
				t.State = anorak_model.DocTextFound
			}
		}
	}
	// under the Drive's lock, which every revision delete holds, so a revision deleted meanwhile leaves no text
	if err := globallock.LockAndDo(ctx, anorak_model.DocScope{OwnerID: rev.OwnerID, RepoID: rev.RepoID}.LockKey(), func(ctx context.Context) error {
		return anorak_model.SaveDocText(ctx, t, parts)
	}); err != nil {
		return nil, err
	}
	return t, nil
}

// DocText returns how reading a revision's text went and its parts, nil before it has been read or for a type without
// text. A cut text is flagged Cut: the parts hold only what was read.
func DocText(ctx context.Context, rev *anorak_model.DocRevision) (*anorak_model.DocText, []*anorak_model.DocTextPart, error) {
	t, err := anorak_model.GetDocText(ctx, rev.ID)
	if err != nil || t == nil || t.State != anorak_model.DocTextFound {
		return t, nil, err
	}
	parts, err := anorak_model.GetDocTextParts(ctx, rev.ID)
	return t, parts, err
}

// DriveSnippet is a piece of a file's text around matches: SnippetParts mark the matched words.
type DriveSnippet struct {
	Page  int   // 0 when the file has no pages
	Seq   int64 // a past task's: the event in its journal
	Parts []docs_indexer.SnippetPart
}

// DriveSearchFile is a file that matched, with up to three snippets in page order and how many more parts matched. A
// page of an outside source has Source and Page set instead of Doc, and a library's page found live Source and Live. A
// past task's conversation has History and Task, an issue or pull request History and Issue; their snippets' pages
// are the task's turns and the issue's posts.
type DriveSearchFile struct {
	Hit       int // its place among all the search's hits, from 0
	Doc       *anorak_model.Doc
	Task      *anorak_model.AgentTask // the task that published an artifact, nil for a Drive file
	Source    *anorak_model.DocSource
	Page      *anorak_model.DocSourcePage
	Live      *DriveLivePage
	History   *anorak_model.HistorySearch
	Score     float64 // a past task's relevance, set by searchPastTasks
	Issue     *issues_model.Issue
	Repo      *repo_model.Repository // another repo's past task's (SearchPastTasks), nil for the Drive's own repo
	NameMatch bool
	Snippets  []DriveSnippet
	More      int
}

// DriveSearchResult is a page of matching files. About is set when entries that lag behind their files were left out,
// so Total is a guess and the page may hold fewer files.
type DriveSearchResult struct {
	Hits  int // the index's hits this page read, shown or not
	Total int
	About bool
	Files []*DriveSearchFile
}

// SearchDrive searches a Drive, and in a repo's the artifacts reader may see, for a keyword, a phrase in double quotes,
// a page (from 1) at a time. Callers check CanReadDocs for a repo's. Only entries that match their file's current state
// show.
func SearchDrive(ctx context.Context, d Drive, reader DriveReader, keyword string, page int) (*DriveSearchResult, error) {
	return SearchDriveIn(ctx, d, reader, DriveIn{}, keyword, page)
}

// SearchDriveIn is SearchDrive of one area, and with reader.Sources of the outside sources the Drive's search covers
// too, but for libraries, searched live only as their own area. A source the search doesn't cover is
// ErrDocSourceNotExist; a library that doesn't answer is a *DocSourceLiveError.
func SearchDriveIn(ctx context.Context, d Drive, reader DriveReader, in DriveIn, keyword string, page int) (*DriveSearchResult, error) {
	return searchDriveFrom(ctx, d, reader, in, keyword, (max(page, 1)-1)*DocsSearchPage)
}

// searchDriveFrom is SearchDriveIn from the skip-th hit on, a page's worth of hits. The index searches only the areas
// reader may see, so hidden artifacts and sources count nowhere; each hit is checked again against its file and task,
// or its page and source.
func searchDriveFrom(ctx context.Context, d Drive, reader DriveReader, in DriveIn, keyword string, skip int) (*DriveSearchResult, error) {
	var only *anorak_model.DocSource
	if in.Kind == DriveInSource {
		if !reader.Sources {
			return nil, ErrDocSourceNotExist
		}
		s, err := driveSource(ctx, d, in.SourceID)
		if err != nil {
			return nil, err
		}
		if s.IsLive() {
			return searchDriveLive(ctx, d, s, keyword, skip, DocsSearchPage)
		}
		only = s
	}
	idx := docsIndex.Load()
	if idx == nil {
		return nil, ErrDocsSearchNotReady
	}
	scope := d.Scope()
	if scope.Personal() { // a person's own Drive holds no artifacts or past work
		reader.Artifacts, reader.NodeArtifacts, reader.Tasks, reader.Issues, reader.Pulls = false, false, false, false, false
	}
	var allowed []string
	switch in.Kind {
	case "":
		allowed = append(reader.sources(), reader.history()...)
	case DriveInFiles:
		allowed = []string{docs_indexer.SourceDrive}
	case DriveInArtifacts:
		allowed = reader.sources()[1:]
	case DriveInTasks, DriveInIssues, DriveInPulls:
		if slices.Contains(reader.history(), historyIn[in.Kind]) {
			allowed = []string{historyIn[in.Kind]}
		}
	}
	var areas []docs_indexer.Area
	if len(allowed) > 0 {
		areas = append(areas, docs_indexer.Area{Scope: docsScope(scope), Sources: allowed})
	}
	sources := map[int64]*anorak_model.DocSource{}
	switch {
	case only != nil:
		sources[only.ID] = only
	case in.Kind == "" && reader.Sources:
		list, err := DriveSources(ctx, d)
		if err != nil {
			return nil, err
		}
		for _, s := range list {
			if !s.IsLive() {
				sources[s.ID] = s
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(sources)) {
		areas = append(areas, docs_indexer.Area{Scope: docSourceScope(id), Sources: []string{docs_indexer.SourcePage}})
	}
	res, err := (*idx).Search(ctx, &docs_indexer.SearchOptions{Areas: areas, Keyword: keyword, Skip: skip, Limit: DocsSearchPage})
	if err != nil {
		return nil, err
	}
	own := docsScope(scope)
	var ids, pageIDs, taskIDs, issueIDs []int64
	for _, h := range res.Hits {
		id, err := strconv.ParseInt(h.Key, 10, 64)
		switch {
		case err != nil:
		case h.Scope == own && h.Source == docs_indexer.SourceTask:
			taskIDs = append(taskIDs, id)
		case h.Scope == own && isHistorySource(h.Source):
			issueIDs = append(issueIDs, id)
		case h.Scope == own:
			ids = append(ids, id)
		case h.Scope.Kind == docs_indexer.ScopeSource:
			pageIDs = append(pageIDs, id)
		}
	}
	// docs before rows: a change committed in between bumps the row in the doc's transaction, which hides the hit
	found, err := anorak_model.GetDocsByIDs(ctx, scope, ids)
	if err != nil {
		return nil, err
	}
	rows, err := anorak_model.GetDocSearches(ctx, ids)
	if err != nil {
		return nil, err
	}
	past, err := loadPastWork(ctx, []int64{scope.RepoID}, taskIDs, issueIDs)
	if err != nil {
		return nil, err
	}
	for _, d := range found {
		if d.Kind == docs.KindArtifact {
			taskIDs = append(taskIDs, d.TaskID)
		}
	}
	tasks, err := anorak_model.GetAgentTasksByIDs(ctx, scope.RepoID, taskIDs)
	if err != nil {
		return nil, err
	}
	pages, err := anorak_model.GetDocSourcePagesByIDs(ctx, pageIDs)
	if err != nil {
		return nil, err
	}
	result := &DriveSearchResult{Hits: len(res.Hits), Total: res.Total}
	for i, h := range res.Hits {
		id, _ := strconv.ParseInt(h.Key, 10, 64)
		if h.Scope == own && isHistorySource(h.Source) {
			file := past.hit(h, id, allowed)
			if file == nil {
				result.About = true
				continue
			}
			file.Hit = skip + i
			if file.Snippets, file.More, err = historySnippets(ctx, file.History, h.Matches); err != nil {
				return nil, err
			}
			result.Files = append(result.Files, file)
			continue
		}
		if h.Scope.Kind == docs_indexer.ScopeSource {
			src, page := sources[h.Scope.ID], pages[id]
			if src == nil || page == nil || page.SourceID != src.ID || h.Source != docs_indexer.SourcePage || h.Gen != page.Gen || page.DoneGen != page.Gen {
				result.About = true
				continue
			}
			file := &DriveSearchFile{Hit: skip + i, Source: src, Page: page, NameMatch: h.TitleMatch}
			if file.Snippets, file.More, err = searchSnippets(h.Matches, func(picked []int) ([]snippetText, error) {
				parts, err := anorak_model.GetDocSourceParts(ctx, page.ID, picked...)
				texts := make([]snippetText, len(parts))
				for i, p := range parts {
					texts[i] = snippetText{Part: p.Part, Page: p.Page, Text: p.Text}
				}
				return texts, err
			}); err != nil {
				return nil, err
			}
			result.Files = append(result.Files, file)
			continue
		}
		row, doc := rows[id], found[id]
		var task *anorak_model.AgentTask
		if doc != nil && doc.Kind == docs.KindArtifact {
			task = tasks[doc.TaskID]
		}
		if h.Scope != own || row == nil || doc == nil || doc.Kind == docs.KindArtifact && task == nil || row.Deleted || row.Scope() != scope ||
			h.Gen != row.Gen || row.DoneGen != row.Gen || h.Source != docSource(doc, task) || !slices.Contains(allowed, h.Source) {
			result.About = true
			continue
		}
		file := &DriveSearchFile{Hit: skip + i, Doc: doc, Task: task, NameMatch: h.TitleMatch}
		if file.Snippets, file.More, err = driveSnippets(ctx, doc, h.Matches); err != nil {
			return nil, err
		}
		result.Files = append(result.Files, file)
	}
	return result, nil
}

// driveSnippets builds a file's snippets from its first matched parts, read from the latest revision's text, which the
// index entry was built from.
func driveSnippets(ctx context.Context, doc *anorak_model.Doc, matches []docs_indexer.Match) ([]DriveSnippet, int, error) {
	return searchSnippets(matches, func(picked []int) ([]snippetText, error) {
		parts, err := anorak_model.GetDocTextParts(ctx, doc.LatestRevisionID, picked...)
		texts := make([]snippetText, len(parts))
		for i, p := range parts {
			texts[i] = snippetText{Part: p.Part, Page: p.Page, Text: p.Text}
		}
		return texts, err
	})
}

type snippetText struct {
	Part, Page int
	Seq        int64 // a task's part: its event in the task's journal
	Text       string
}

// searchSnippets builds up to three snippets from the first matched parts, which read loads, and counts the other
// matched parts.
func searchSnippets(matches []docs_indexer.Match, read func(picked []int) ([]snippetText, error)) ([]DriveSnippet, int, error) {
	var picked []int
	byPart := map[int][]docs_indexer.Match{}
	for _, m := range matches {
		if _, seen := byPart[m.Part]; !seen && len(byPart) < docsSnippetsMax {
			picked = append(picked, m.Part)
		}
		byPart[m.Part] = append(byPart[m.Part], m)
	}
	more := len(byPart) - len(picked)
	if len(picked) == 0 {
		return nil, 0, nil
	}
	parts, err := read(picked)
	if err != nil {
		return nil, 0, err
	}
	snippets := make([]DriveSnippet, 0, len(parts))
	for _, p := range parts {
		if s := docs_indexer.Snippet(p.Text, byPart[p.Part], docsSnippetWidth); len(s) > 0 {
			snippets = append(snippets, DriveSnippet{Page: p.Page, Seq: p.Seq, Parts: s})
		}
	}
	return snippets, more, nil
}

// DriveUnsearchable is a Drive file search can find only by name: no text found, or its text couldn't be read.
type DriveUnsearchable struct {
	Doc  *anorak_model.Doc
	Text *anorak_model.DocText
}

// ListDriveUnsearchable lists up to limit of a Drive's files without searchable text, by path, and how many
// there are.
func ListDriveUnsearchable(ctx context.Context, d Drive, limit int) ([]*DriveUnsearchable, int64, error) {
	list, n, err := anorak_model.ListDocsWithoutText(ctx, d.Scope(), limit)
	if err != nil || len(list) == 0 {
		return nil, n, err
	}
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.LatestRevisionID
	}
	texts, err := anorak_model.GetDocTextsByRevisionIDs(ctx, ids)
	if err != nil {
		return nil, 0, err
	}
	out := make([]*DriveUnsearchable, 0, len(list))
	for _, d := range list {
		if t := texts[d.LatestRevisionID]; t != nil {
			out = append(out, &DriveUnsearchable{Doc: d, Text: t})
		}
	}
	return out, n, nil
}
