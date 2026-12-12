// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"io"
	"io/fs"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type docsFixture struct {
	t     *testing.T
	ctx   context.Context
	repo  *repo_model.Repository
	owner DocWriter // user 2, who owns repo 1
}

func newDocsFixture(t *testing.T) *docsFixture {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	// no fixtures for these tables, and storage outlives a test
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch),
		new(anorak_model.DocSource), new(anorak_model.DocSourceRepo), new(anorak_model.DocSourcePage), new(anorak_model.DocSourcePart)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(ctx, 1))
	return &docsFixture{
		t: t, ctx: ctx,
		repo:  unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}),
		owner: DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})},
	}
}

func (f *docsFixture) task(repoID int64) DocWriter {
	index, err := anorak_model.NextAgentTaskIndex(f.ctx, repoID)
	require.NoError(f.t, err)
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: repoID, Index: index, Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2}
	require.NoError(f.t, db.Insert(f.ctx, task))
	return DocWriter{Doer: f.owner.Doer, Task: task}
}

func (f *docsFixture) put(w DocWriter, path, content string, opts ...PutDocOptions) (*anorak_model.Doc, *anorak_model.DocRevision, error) {
	o := PutDocOptions{}
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.Size == 0 {
		o.Size = -1
	}
	o.Path, o.Content = path, strings.NewReader(content)
	if w.Task != nil {
		return PutArtifact(f.ctx, f.repo, w, o)
	}
	return PutDoc(f.ctx, RepoDrive(f.repo), w, o)
}

func (f *docsFixture) read(doc *anorak_model.Doc, revisionID int64) string {
	_, obj, err := OpenDocRevision(f.ctx, doc, revisionID)
	require.NoError(f.t, err)
	defer obj.Close()
	b, err := io.ReadAll(obj)
	require.NoError(f.t, err)
	return string(b)
}

func (f *docsFixture) blobs() []string {
	paths := []string{}
	require.NoError(f.t, storage.AnorakDocs.IterateObjects("", func(path string, _ storage.Object) error {
		if !strings.HasPrefix(path, "tmp/") {
			paths = append(paths, path)
		}
		return nil
	}))
	return paths
}

func pngBytes(tail string) string { return "\x89PNG\r\n\x1a\n" + tail }

// TestDocRevisions: every content write is a revision, and every write prunes to what is kept, even one that changes
// nothing: MAX_REVISIONS of each file, and on local storage no older revisions but a Markdown or text doc's.
func TestDocRevisions(t *testing.T) {
	f := newDocsFixture(t)
	doc, rev1, err := f.put(f.owner, "notes/plan.md", "one")
	require.NoError(t, err)
	assert.Equal(t, 1, rev1.Number)
	assert.Equal(t, "text/markdown", doc.MediaType)
	_, _, err = f.put(f.owner, "Notes/Plan.md", "uno", PutDocOptions{CreateOnly: true})
	assert.ErrorIs(t, err, ErrDocExists)

	doc, rev2, err := f.put(f.owner, "notes/plan.md", "two", PutDocOptions{BaseRevisionID: rev1.ID})
	require.NoError(t, err)
	assert.Equal(t, 2, rev2.Number)
	assert.Equal(t, rev2.ID, doc.LatestRevisionID)
	assert.Equal(t, "two", f.read(doc, rev2.ID))
	assert.Equal(t, "one", f.read(doc, rev1.ID), "local storage keeps a Markdown doc's history")
	_, _, err = f.put(f.owner, "notes/plan.md", "three", PutDocOptions{BaseRevisionID: rev1.ID})
	assert.ErrorIs(t, err, ErrDocConflict)
	_, same, err := f.put(f.owner, "notes/plan.md", "two")
	require.NoError(t, err)
	assert.Equal(t, rev2.ID, same.ID, "the same content adds nothing")
	assert.Len(t, f.blobs(), 2)

	empty, placeholder, err := f.put(f.owner, "ph.txt", "")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "ph.txt", "", PutDocOptions{DropPlaceholder: placeholder.ID})
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: empty.ID}, 1) // the same content: nothing to drop it for
	_, _, err = f.put(f.owner, "ph.txt", "full", PutDocOptions{DropPlaceholder: placeholder.ID})
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: empty.ID}, 1)
	_, _, err = f.put(f.owner, "ph.txt", "fuller", PutDocOptions{DropPlaceholder: placeholder.ID})
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: empty.ID}, 2) // only while it is the latest
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, empty.ID))
	require.NoError(t, PurgeFromBin(f.ctx, RepoDrive(f.repo), f.owner, empty.ID))

	defer test.MockVariableValue(&setting.AnorakDocs.MaxRevisions, 3)()
	for _, content := range []string{"three", "four", "five"} {
		_, _, err = f.put(f.owner, "notes/plan.md", content)
		require.NoError(t, err)
	}
	revisions, err := ListDocRevisions(f.ctx, doc)
	require.NoError(t, err)
	require.Len(t, revisions, 3)
	assert.Equal(t, []int{5, 4, 3}, []int{revisions[0].Number, revisions[1].Number, revisions[2].Number})
	assert.Len(t, f.blobs(), 3)
	used, err := anorak_model.SumDocRevisionSizes(f.ctx, anorak_model.RepoDocScope(1), docs.KindDoc)
	require.NoError(t, err)
	assert.EqualValues(t, len("three")+len("four")+len("five"), used)

	png, _, err := f.put(f.owner, "flow.png", pngBytes("1"))
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "flow.png", pngBytes("2"))
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: png.ID}, 1)
	restore := test.MockVariableValue(&setting.AnorakDocs.Storage, &setting.Storage{Type: setting.MinioStorageType})
	_, _, err = f.put(f.owner, "flow.png", pngBytes("3"))
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: png.ID}, 2)
	restore() // back on local storage, the next write drops the PNG's history, though it changes nothing
	_, _, err = f.put(f.owner, "flow.png", pngBytes("3"))
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: png.ID}, 1)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: doc.ID}, 3)

	task := f.task(1)
	artifact, _, err := f.put(task, "log.txt", "a")
	require.NoError(t, err)
	_, _, err = f.put(task, "log.txt", "b")
	require.NoError(t, err)
	unittest.AssertCount(t, &anorak_model.DocRevision{DocID: artifact.ID}, 2) // a text artifact keeps its history on local storage too

	diagram, _, err := f.put(f.owner, "diagram", "sketch")
	require.NoError(t, err)
	for _, tail := range []string{"x", "y"} {
		_, _, err = f.put(f.owner, "diagram", pngBytes(tail))
		require.NoError(t, err)
	}
	revisions, err = ListDocRevisions(f.ctx, diagram)
	require.NoError(t, err)
	require.Len(t, revisions, 2, "a doc that became a PNG keeps its text revisions, not its older PNG ones")
	assert.Equal(t, []int{3, 1}, []int{revisions[0].Number, revisions[1].Number})
}

// TestDocRestore: restoring adds the old content as a new revision of the same doc, wherever it is by then.
func TestDocRestore(t *testing.T) {
	f := newDocsFixture(t)
	doc, rev1, err := f.put(f.owner, "notes/plan.md", "one")
	require.NoError(t, err)
	_, rev2, err := f.put(f.owner, "notes/plan.md", "two")
	require.NoError(t, err)

	doc, rev3, err := RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev1.ID, rev2.ID)
	require.NoError(t, err)
	assert.Equal(t, 3, rev3.Number)
	assert.Equal(t, "one", f.read(doc, rev3.ID))
	_, _, err = RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev1.ID, rev2.ID)
	assert.ErrorIs(t, err, ErrDocConflict)
	_, same, err := RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev1.ID, rev3.ID)
	require.NoError(t, err)
	assert.Equal(t, rev3.ID, same.ID, "the latest content again adds nothing")

	p, err := docs.NormalizePath("notes/plan.md")
	require.NoError(t, err)
	blob, err := stageDocBlob(anorak_model.RepoDocScope(f.repo.ID), docs.KindDoc, p.Name, strings.NewReader("staged"), -1, setting.AnorakDocs.MaxFileSize)
	require.NoError(t, err)
	_, err = MoveDoc(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, "archive/plan.md")
	require.NoError(t, err)
	doc, rev4, err := commitDocRevision(f.ctx, RepoDrive(f.repo), f.owner, docs.KindDoc, p, PutDocOptions{DocID: doc.ID}, blob, siteLimits(f, docs.KindDoc))
	require.NoError(t, err, "a move between staging and the commit")
	assert.Equal(t, "archive/plan.md", doc.Path().String())
	assert.Equal(t, 4, rev4.Number)
	unittest.AssertCount(t, &anorak_model.Doc{}, 1)

	blobs := f.blobs()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, int64(len("one")+len("two")+len("one")+len("staged")))()
	_, _, err = RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev2.ID, rev4.ID)
	assert.ErrorIs(t, err, ErrDocQuota)
	assert.ElementsMatch(t, blobs, f.blobs(), "a refused restore leaves no blob")

	artifact, artifactRev, err := f.put(f.task(1), "report.md", "r")
	require.NoError(t, err)
	_, _, err = RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, artifact.ID, artifactRev.ID, 0)
	assert.ErrorIs(t, err, ErrDocNotExist, "artifacts aren't restored")
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, doc.ID))
	_, _, err = RestoreDocRevision(f.ctx, RepoDrive(f.repo), f.owner, doc.ID, rev2.ID, 0)
	assert.ErrorIs(t, err, ErrDocNotExist)
}

// TestDocFolders: a folder moves with everything under it, by lowercase path; a path is a doc, a folder or nothing.
func TestDocFolders(t *testing.T) {
	f := newDocsFixture(t)
	for _, path := range []string{"Guides/a.md", "guides/b/c.md", "guidesx/d.md", "a_b/x.md", "axb/y.md", "p/q/z.md", "p/q/q/z.md", "other/a.md", "src/a.md", "file.md"} {
		_, _, err := f.put(f.owner, path, path)
		require.NoError(t, err, path)
	}
	at := func(path string) bool {
		_, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, path)
		return err == nil
	}

	n, err := MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "guides", "manual/guides")
	require.NoError(t, err)
	assert.Equal(t, 2, n, "both cases of the folder")
	assert.True(t, at("manual/guides/a.md"))
	assert.True(t, at("manual/guides/b/c.md"))
	assert.True(t, at("guidesx/d.md"))
	n, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "manual/guides", "manual/Guides")
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "manual/guides/b/c.md")
	require.NoError(t, err)
	assert.Equal(t, "manual/Guides/b", doc.Folder, "a change of case only")

	n, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "a_b", "w")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "an underscore matches only itself")
	n, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "p/q", "p")
	require.NoError(t, err)
	assert.Equal(t, 2, n, "p/q/q/z.md takes p/q/z.md's old path in the same move")
	assert.True(t, at("p/z.md"))
	assert.True(t, at("p/q/z.md"))

	_, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "manual", "manual/sub")
	assert.ErrorIs(t, err, docs.ErrPath)
	_, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "src", "other")
	assert.ErrorIs(t, err, ErrDocExists)
	assert.True(t, at("src/a.md"), "a refused move changes nothing")
	_, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "src", "file.md")
	assert.ErrorIs(t, err, ErrDocFolderClash)
	_, err = MoveFolder(f.ctx, RepoDrive(f.repo), f.owner, "nothing", "here")
	assert.ErrorIs(t, err, ErrDocNotExist)
	_, err = MoveFolder(f.ctx, RepoDrive(f.repo), DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})}, "src", "dst")
	assert.ErrorIs(t, err, ErrDocPermission)

	_, _, err = f.put(f.owner, "Other", "a doc named like a folder")
	assert.ErrorIs(t, err, ErrDocFolderClash)
	_, _, err = f.put(f.owner, "file.md/inner.md", "in a folder named like a doc")
	assert.ErrorIs(t, err, ErrDocFolderClash)
	src, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "src/a.md")
	require.NoError(t, err)
	_, err = MoveDoc(f.ctx, RepoDrive(f.repo), f.owner, src.ID, "file.md/a.md")
	assert.ErrorIs(t, err, ErrDocFolderClash)
	_, err = MoveDoc(f.ctx, RepoDrive(f.repo), f.owner, src.ID, "src")
	assert.NoError(t, err, "its own folder empties as it moves")

	gone, err := DeleteFolder(f.ctx, RepoDrive(f.repo), f.owner, "MANUAL")
	require.NoError(t, err)
	assert.Len(t, gone, 2)
	assert.False(t, at("manual/guides/a.md"))
	assert.True(t, at("guidesx/d.md"))
	_, err = DeleteFolder(f.ctx, RepoDrive(f.repo), f.owner, "file.md")
	assert.ErrorIs(t, err, ErrDocNotExist, "a doc isn't a folder")
}

// TestDocLimits: a refused write leaves no row and no blob; the quota counts what is kept after the write's pruning,
// docs and artifacts apart.
func TestDocLimits(t *testing.T) {
	f := newDocsFixture(t)
	task := f.task(1)
	binaryTail := strings.Repeat("a", 2000) + "\xff\x00"
	restrict := test.MockVariableValue(&setting.AnorakDocs.AllowedTypes, []string{"text/plain", "application/pdf"})
	_, _, err := f.put(f.owner, "fake.pdf", "\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")
	assert.ErrorIs(t, err, docs.ErrType, "from the first bytes")
	_, _, err = f.put(f.owner, "log.txt", binaryTail)
	assert.ErrorIs(t, err, docs.ErrType, "not UTF-8 once stored, so octet-stream")
	artifact, _, err := f.put(task, "log.txt", binaryTail)
	require.NoError(t, err)
	assert.Equal(t, "application/octet-stream", artifact.MediaType)
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), task, artifact.ID))
	restrict()
	doc, _, err := f.put(f.owner, "log.txt", binaryTail)
	require.NoError(t, err, "any file by default")
	assert.Equal(t, "application/octet-stream", doc.MediaType)
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, doc.ID))
	require.NoError(t, PurgeFromBin(f.ctx, RepoDrive(f.repo), f.owner, doc.ID))

	defer test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, 10)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, 10)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxArtifactsSize, 10)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxRevisions, 1)()
	_, _, err = f.put(f.owner, "big.txt", "eleven char")
	assert.ErrorIs(t, err, ErrDocTooLarge, "found while streaming")
	_, _, err = f.put(f.owner, "big.txt", "x", PutDocOptions{Size: 11})
	assert.ErrorIs(t, err, ErrDocTooLarge, "a known size, before anything is stored")
	assert.Empty(t, f.blobs())
	unittest.AssertCount(t, &anorak_model.DocRevision{}, 0)

	_, _, err = f.put(f.owner, "a.txt", "0123456789")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "a.txt", "0123456789")
	require.NoError(t, err, "the same content again, at the limit")
	_, _, err = f.put(f.owner, "a.txt", "abcdefghij")
	require.NoError(t, err, "replacing the only kept revision frees its room")
	_, _, err = f.put(f.owner, "b.txt", "x")
	assert.ErrorIs(t, err, ErrDocQuota)
	_, _, err = f.put(task, "report.md", "0123456789")
	require.NoError(t, err, "artifacts have their own quota")
	assert.Len(t, f.blobs(), 2)
	unittest.AssertCount(t, &anorak_model.DocRevision{}, 2)
}

// TestDocPermissions: people who may write the code write docs, and so do agents as them; only its task writes an
// artifact; nothing is written in an archived repo.
func TestDocPermissions(t *testing.T) {
	f := newDocsFixture(t)
	reader := DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})}
	task1, task2, elsewhere := f.task(1), f.task(1), f.task(2)

	_, _, err := f.put(reader, "a.md", "a")
	assert.ErrorIs(t, err, ErrDocPermission, "a reader")
	byTask, rev, err := PutDoc(f.ctx, RepoDrive(f.repo), task1, PutDocOptions{Path: "a.md", Content: strings.NewReader("a"), Size: -1})
	require.NoError(t, err, "a task writes a doc as its credential owner, who may write the code")
	assert.Equal(t, task1.Task.ID, rev.TaskID)
	assert.Zero(t, byTask.TaskID, "a Drive file, not among the task's artifacts")
	_, _, err = PutDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: reader.Doer, Task: task1.Task}, PutDocOptions{Path: "b.md", Content: strings.NewReader("b"), Size: -1})
	assert.ErrorIs(t, err, ErrDocPermission, "a task whose credential owner only reads")
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), task1, byTask.ID))
	_, _, err = PutArtifact(f.ctx, f.repo, f.owner, PutDocOptions{Path: "a.md", Content: strings.NewReader("a"), Size: -1})
	assert.ErrorIs(t, err, ErrDocPermission, "a person writing an artifact")
	_, _, err = f.put(elsewhere, "a.md", "a")
	assert.ErrorIs(t, err, ErrDocPermission, "a task of another repo")

	mine, _, err := f.put(task1, "report.md", "mine")
	require.NoError(t, err)
	assert.Equal(t, task1.Task.ID, mine.TaskID)
	theirs, _, err := f.put(task2, "report.md", "theirs")
	require.NoError(t, err)
	assert.NotEqual(t, mine.ID, theirs.ID, "each task has its own paths")
	_, err = RenameDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: f.owner.Doer, Task: &anorak_model.AgentTask{ID: task2.Task.ID, RepoID: 1}}, mine.ID, "taken.md")
	assert.ErrorIs(t, err, ErrDocPermission, "another task's artifact, by the stored rows")
	assert.ErrorIs(t, DeleteDoc(f.ctx, RepoDrive(f.repo), DocWriter{Doer: reader.Doer, Task: task2.Task}, mine.ID), ErrDocPermission, "another task's artifact, as a reader")
	_, err = RenameDoc(f.ctx, RepoDrive(f.repo), f.owner, mine.ID, "taken.md")
	assert.ErrorIs(t, err, ErrDocPermission, "people don't move artifacts")
	assert.ErrorIs(t, DeleteDoc(f.ctx, RepoDrive(f.repo), reader, theirs.ID), ErrDocPermission)
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, theirs.ID), "a person who may write the code cleans artifacts up")
	again, _, err := f.put(task2, "report.md", "again")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(f.ctx, RepoDrive(f.repo), task1, again.ID), "and so does a task, as that person")

	require.NoError(t, repo_model.SetArchiveRepoState(f.ctx, f.repo, true))
	_, _, err = f.put(f.owner, "a.md", "a")
	assert.ErrorIs(t, err, ErrDocRepoArchived)
	_, _, err = f.put(task1, "b.md", "b")
	assert.ErrorIs(t, err, ErrDocRepoArchived)
	assert.ErrorIs(t, DeleteDoc(f.ctx, RepoDrive(f.repo), f.owner, mine.ID), ErrDocRepoArchived)
}

// TestDocRenameMoveDelete: paths are unique whatever their case; a move keeps the blobs, a delete removes them.
func TestDocRenameMoveDelete(t *testing.T) {
	f := newDocsFixture(t)
	a, _, err := f.put(f.owner, "notes/A.md", "a")
	require.NoError(t, err)
	b, revB, err := f.put(f.owner, "notes/b.md", "b")
	require.NoError(t, err)

	_, err = MoveDoc(f.ctx, RepoDrive(f.repo), f.owner, b.ID, "Notes/a.MD")
	assert.ErrorIs(t, err, ErrDocExists)
	moved, err := MoveDoc(f.ctx, RepoDrive(f.repo), f.owner, b.ID, "archive/2026/b.md")
	require.NoError(t, err)
	assert.Equal(t, docs.Path{Folder: "archive/2026", Name: "b.md"}, moved.Path())
	got, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, "ARCHIVE/2026/B.md")
	require.NoError(t, err)
	assert.Equal(t, b.ID, got.ID)
	assert.Equal(t, "b", f.read(got, revB.ID))
	renamed, err := RenameDoc(f.ctx, RepoDrive(f.repo), f.owner, a.ID, "a.md")
	require.NoError(t, err, "a change of case only")
	assert.Equal(t, docs.Path{Folder: "notes", Name: "a.md"}, renamed.Path())
	list, err := ListDocs(f.ctx, RepoDrive(f.repo), anorak_model.ListDocsOptions{Kind: docs.KindDoc, Folder: optional.Some("notes")})
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, a.ID, list[0].ID)

	assert.ErrorIs(t, DeleteDocAt(f.ctx, RepoDrive(f.repo), f.owner, a.ID, a.LatestRevisionID, "notes/b.md"), ErrDocConflict, "moved since")
	assert.ErrorIs(t, DeleteDocAt(f.ctx, RepoDrive(f.repo), f.owner, a.ID, a.LatestRevisionID+100, renamed.LowerPath), ErrDocConflict, "written since")
	require.NoError(t, DeleteDocAt(f.ctx, RepoDrive(f.repo), f.owner, a.ID, renamed.LatestRevisionID, renamed.LowerPath))
	unittest.AssertNotExistsBean(t, &anorak_model.DocRevision{DocID: a.ID})
	_, err = GetDoc(f.ctx, RepoDrive(f.repo), a.ID)
	assert.ErrorIs(t, err, ErrDocNotExist)
	assert.Equal(t, []string{revB.StoragePath}, f.blobs())
}

// TestDocCommitRechecks: what changed between a blob's upload and its commit decides the commit, which records the
// blob or removes it.
func TestDocCommitRechecks(t *testing.T) {
	unittest.PrepareTestEnv(t) // the repo's git, which its deletion removes
	t.Cleanup(func() { unittest.PrepareTestEnv(t) })
	f := newDocsFixture(t)
	task := f.task(1)
	p, err := docs.NormalizePath("race.md")
	require.NoError(t, err)
	stage := func(kind docs.Kind) *docBlob {
		blob, err := stageDocBlob(anorak_model.RepoDocScope(f.repo.ID), kind, p.Name, strings.NewReader("staged"), -1, setting.AnorakDocs.MaxFileSize)
		require.NoError(t, err)
		return blob
	}
	commit := func(w DocWriter, kind docs.Kind, blob *docBlob) error {
		_, _, err := commitDocRevision(f.ctx, RepoDrive(f.repo), w, kind, p, PutDocOptions{}, blob, siteLimits(f, kind))
		return err
	}
	gone := func(blob *docBlob) {
		_, err := storage.AnorakDocs.Stat(blob.path)
		assert.ErrorIs(t, err, fs.ErrNotExist)
	}

	blob := stage(docs.KindDoc)
	require.NoError(t, storage.AnorakDocs.Delete(blob.path)) // as the doctor removes a stalled upload's
	assert.ErrorIs(t, commit(f.owner, docs.KindDoc, blob), ErrDocBlobGone)
	unittest.AssertCount(t, &anorak_model.Doc{}, 0)

	blob = stage(docs.KindDoc)
	require.NoError(t, repo_model.SetArchiveRepoState(f.ctx, f.repo, true))
	assert.ErrorIs(t, commit(f.owner, docs.KindDoc, blob), ErrDocRepoArchived)
	gone(blob)
	require.NoError(t, repo_model.SetArchiveRepoState(f.ctx, f.repo, false))

	blob = stage(docs.KindArtifact)
	require.NoError(t, repo_model.UpdateRepositoryColsNoAutoTime(f.ctx, &repo_model.Repository{ID: 1, OwnerID: 3}, "owner_id")) // a transfer
	require.NoError(t, commit(task, docs.KindArtifact, blob))
	unittest.AssertExistsAndLoadBean(t, &anorak_model.Doc{RepoID: 1, OwnerID: 3, TaskID: task.Task.ID})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.DocRevision{RepoID: 1, OwnerID: 3, StoragePath: blob.path})

	staged := stage(docs.KindDoc)
	require.NoError(t, repo_service.DeleteRepositoryDirectly(f.ctx, 1))
	assert.Error(t, commit(f.owner, docs.KindDoc, staged))
	gone(staged)
	gone(blob)
	unittest.AssertCount(t, &anorak_model.Doc{}, 0)
	unittest.AssertCount(t, &anorak_model.DocRevision{}, 0)
}
