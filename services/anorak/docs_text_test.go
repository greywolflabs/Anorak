// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"io"
	"strconv"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs/text"
	docs_indexer "gitea.dev/modules/indexer/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f *docsFixture) openIndex() {
	idx := docs_indexer.NewBleveIndexer(f.t.TempDir())
	_, err := idx.Init(f.ctx)
	require.NoError(f.t, err)
	docsIndex.Store(&idx)
	f.t.Cleanup(func() {
		docsIndex.Store(nil)
		idx.Close()
	})
}

// index runs the worker on everything that lags behind, as the queue would.
func (f *docsFixture) index() {
	ids, err := anorak_model.ListDocSearchBehind(f.ctx, 0, 1000)
	require.NoError(f.t, err)
	for _, id := range ids {
		require.NoError(f.t, indexDocSearch(f.ctx, id))
	}
}

func (f *docsFixture) search(keyword string) *DriveSearchResult {
	return f.searchAs(DriveReader{}, keyword)
}

func (f *docsFixture) searchAs(reader DriveReader, keyword string) *DriveSearchResult {
	res, err := SearchDrive(f.ctx, RepoDrive(f.repo), reader, keyword, 1)
	require.NoError(f.t, err)
	return res
}

func (f *docsFixture) paths(res *DriveSearchResult) []string {
	var paths []string
	for _, file := range res.Files {
		paths = append(paths, file.Doc.Path().String())
	}
	return paths
}

func TestDriveSearch(t *testing.T) {
	f := newDocsFixture(t)
	_, err := SearchDrive(f.ctx, RepoDrive(f.repo), DriveReader{}, "rollback", 1)
	assert.ErrorIs(t, err, ErrDocsSearchNotReady)
	f.openIndex()

	guide, _, err := f.put(f.owner, "guides/release.md", "# Release\n\nIf the check stays <b>red</b>, start the rollback.")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "rollback-plan.txt", "nothing to see")
	require.NoError(t, err)
	_, _, err = f.put(f.task(f.repo.ID), "report.md", "the rollback artifact")
	require.NoError(t, err)
	f.index()

	res := f.search("rollback")
	assert.ElementsMatch(t, []string{"guides/release.md", "rollback-plan.txt"}, f.paths(res), "a reader without tasks sees no artifacts")
	assert.False(t, res.About)
	for _, file := range res.Files {
		if file.Doc.ID == guide.ID {
			require.Len(t, file.Snippets, 1)
			var b strings.Builder
			for _, p := range file.Snippets[0].Parts {
				b.WriteString(map[bool]string{true: "[" + p.Text + "]", false: p.Text}[p.Match])
			}
			assert.Equal(t, "# Release If the check stays <b>red</b>, start the [rollback].", b.String())
		} else {
			assert.True(t, file.NameMatch)
			assert.Empty(t, file.Snippets)
		}
	}
	dt, err := anorak_model.GetDocText(f.ctx, guide.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocTextFound, dt.State)

	// a write the index hasn't caught up with hides the file rather than showing old text
	guide, _, err = f.put(f.owner, "guides/release.md", "Now it says deploy.")
	require.NoError(t, err)
	res = f.search("rollback")
	assert.Equal(t, []string{"rollback-plan.txt"}, f.paths(res))
	assert.True(t, res.About)
	f.index()
	assert.Equal(t, []string{"guides/release.md"}, f.paths(f.search("deploy")))
	assert.Equal(t, []string{"rollback-plan.txt"}, f.paths(f.search("rollback")))

	// a change between the worker's publish and its finish leaves the doc behind for the next run
	once := true
	defer test.MockVariableValue(&beforeFinishDocSearch, func(int64) {
		if once {
			once = false
			_, err := RenameDoc(f.ctx, RepoDrive(f.repo), f.owner, guide.ID, "shipping.md")
			require.NoError(t, err)
		}
	})()
	_, err = RenameDoc(f.ctx, RepoDrive(f.repo), f.owner, guide.ID, "deploy.md")
	require.NoError(t, err)
	f.index()
	row, err := anorak_model.GetDocSearch(f.ctx, guide.ID)
	require.NoError(t, err)
	assert.Less(t, row.DoneGen, row.Gen)
	assert.Empty(t, f.search("deploy").Files, "the stale entry doesn't show")
	f.index()
	assert.Equal(t, []string{"guides/shipping.md"}, f.paths(f.search("deploy")))

	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, guide.ID))
	f.index()
	assert.Empty(t, f.search("deploy").Files)
	row, err = anorak_model.GetDocSearch(f.ctx, guide.ID)
	require.NoError(t, err)
	assert.Nil(t, row, "a deleted doc's row goes once its entry is gone")
	_, err = RestoreFromBin(f.ctx, RepoDrive(f.repo), f.owner, guide.ID, "", false)
	require.NoError(t, err)
	f.index()
	assert.Equal(t, []string{"guides/shipping.md"}, f.paths(f.search("deploy")), "restored from Deleted files, it's found again")

	// a repo delete marks its docs deleted in its transaction, and the worker removes them
	require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error { return anorak_model.DeleteDocRowsByRepo(ctx, f.repo.ID) }))
	f.index()
	assert.Empty(t, f.search("rollback").Files)
	behind, err := anorak_model.ListDocSearchBehind(f.ctx, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, behind)
}

func TestDriveSearchArtifacts(t *testing.T) {
	f := newDocsFixture(t)
	f.openIndex()
	person := f.task(f.repo.ID)
	node := f.task(f.repo.ID)
	node.Task.NodeRunID = 7
	_, err := db.GetEngine(f.ctx).ID(node.Task.ID).Cols("node_run_id").Update(node.Task)
	require.NoError(t, err)

	_, _, err = f.put(f.owner, "notes.md", "rollback steps")
	require.NoError(t, err)
	page, _, err := f.put(person, "report.html", `<html><head><title>Report</title><script>var hidden = "zebra";</script></head><body><p>rollback &amp; deploy</p></body></html>`)
	require.NoError(t, err)
	nodeDoc, _, err := f.put(node, "report.html", "<p>rollback from the pipeline</p>")
	require.NoError(t, err)
	f.index()

	tasks, all := DriveReader{Artifacts: true}, DriveReader{Artifacts: true, NodeArtifacts: true}
	res := f.search("rollback")
	assert.Equal(t, 1, res.Total, "hidden artifacts aren't counted")
	assert.Equal(t, []string{"notes.md"}, f.paths(res))
	res = f.searchAs(tasks, "rollback")
	assert.Equal(t, 2, res.Total)
	assert.False(t, res.About)
	assert.ElementsMatch(t, []string{"notes.md", "report.html"}, f.paths(res))
	for _, file := range res.Files {
		if file.Doc.ID == page.ID {
			require.NotNil(t, file.Task)
			assert.Equal(t, person.Task.ID, file.Task.ID)
			require.Len(t, file.Snippets, 1)
			var b strings.Builder
			for _, p := range file.Snippets[0].Parts {
				b.WriteString(p.Text)
			}
			assert.Equal(t, "Report rollback & deploy", b.String(), "the page's text, never its script")
		} else {
			assert.Nil(t, file.Task)
		}
	}
	assert.Equal(t, 3, f.searchAs(all, "rollback").Total)
	assert.Zero(t, f.searchAs(all, "zebra").Total)

	// an entry left in another source, as if its task's kind changed, is removed when the artifact is published again
	idx := docsIndex.Load()
	require.NoError(t, (*idx).Replace(f.ctx, &docs_indexer.Entry{Scope: docsScope(anorak_model.RepoDocScope(f.repo.ID)), Source: docs_indexer.SourceArtifact, Key: strconv.FormatInt(nodeDoc.ID, 10), Gen: 1, Title: "report.html"}))
	assert.Equal(t, 2, f.searchAs(tasks, "report").Total, "a stale entry in a source the reader sees")
	require.NoError(t, anorak_model.BumpDocSearch(f.ctx, anorak_model.RepoDocScope(f.repo.ID), nodeDoc.ID))
	f.index()
	assert.Equal(t, 1, f.searchAs(tasks, "report").Total)
	assert.Equal(t, 2, f.searchAs(all, "report").Total)

	// a new revision replaces the text, a delete and a task's delete remove the entries
	_, _, err = f.put(person, "report.html", "<p>now about shipping</p>")
	require.NoError(t, err)
	f.index()
	assert.Equal(t, 2, f.searchAs(all, "rollback").Total)
	assert.Equal(t, []string{"report.html"}, f.paths(f.searchAs(tasks, "shipping")))
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, page.ID))
	f.index()
	assert.Zero(t, f.searchAs(all, "shipping").Total)
	docsGone, _, err := anorak_model.DeleteDocRowsByTask(f.ctx, f.repo.ID, node.Task.ID)
	require.NoError(t, err)
	require.Len(t, docsGone, 1)
	f.index()
	assert.Equal(t, 1, f.searchAs(all, "rollback").Total)
	behind, err := anorak_model.ListDocSearchBehind(f.ctx, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, behind)
}

func TestDocTextLifecycle(t *testing.T) {
	f := newDocsFixture(t)
	f.openIndex()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxRevisions, 2)()

	doc, rev1, err := f.put(f.owner, "notes.md", "alpha")
	require.NoError(t, err)
	f.index()
	_, rev2, err := f.put(f.owner, "notes.md", "beta")
	require.NoError(t, err)
	f.index()
	_, rev3, err := RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev1.ID, rev2.ID)
	require.NoError(t, err)
	f.index()
	dt, parts, err := DocText(f.ctx, rev3)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocTextFound, dt.State)
	require.Len(t, parts, 1)
	assert.Equal(t, "alpha", parts[0].Text)
	dt, err = anorak_model.GetDocText(f.ctx, rev1.ID)
	require.NoError(t, err)
	assert.Nil(t, dt, "pruning a revision deletes its text")

	// a file whose text can't be read stays uploaded, found by its name, with the reason kept
	defer text.Register("text/plain", text.Lookup("text/plain"))
	text.Register("text/plain", &text.Extractor{Read: func(io.ReaderAt, int64, *text.Writer) error {
		return &text.Error{Reason: text.ReasonDamaged}
	}})
	broken, _, err := f.put(f.owner, "broken.txt", "unreadable words")
	require.NoError(t, err)
	f.index()
	dt, err = anorak_model.GetDocText(f.ctx, broken.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocTextFailed, dt.State)
	assert.Equal(t, text.ReasonDamaged, dt.Error)
	assert.Empty(t, f.search("unreadable").Files)
	assert.Len(t, f.search("broken").Files, 1)

	// docs from before search get their rows from the pass; a new index republishes everything
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.DocSearch)))
	require.NoError(t, DocsSearchPass(f.ctx))
	f.index()
	assert.Len(t, f.search("alpha").Files, 1)
	require.NoError(t, syncDocsIndexEpoch(f.ctx, "one"))
	require.NoError(t, syncDocsIndexEpoch(f.ctx, "one"))
	behind, err := anorak_model.ListDocSearchBehind(f.ctx, 0, 10)
	require.NoError(t, err)
	assert.Len(t, behind, 2, "a new epoch marks every doc as not indexed, once")
	f.index()

	// another text limit reads the files again, and they stay searchable until then
	defer test.MockVariableValue(&setting.AnorakDocs.MaxTextSize, 1024*1024)()
	require.NoError(t, DocsSearchPass(f.ctx))
	behind, err = anorak_model.ListDocSearchBehind(f.ctx, 0, 10)
	require.NoError(t, err)
	assert.Len(t, behind, 2, "both files' text was read with the old limit")
	assert.Len(t, f.search("alpha").Files, 1)
	f.index()
	behind, err = anorak_model.ListDocSearchBehind(f.ctx, 0, 10)
	require.NoError(t, err)
	assert.Empty(t, behind)
}
