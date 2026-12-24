// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (f *docsFixture) revisions(doc *anorak_model.Doc) []*anorak_model.DocRevision {
	list, err := anorak_model.ListDocRevisions(f.ctx, doc.ID)
	require.NoError(f.t, err)
	return list
}

// binAt is the docs in Deleted files deleted from folder.
func (f *docsFixture) binAt(folder string) (out []*anorak_model.Doc) {
	list, err := anorak_model.ListBinDocs(f.ctx, RepoDrive(f.repo).Scope())
	require.NoError(f.t, err)
	for _, doc := range list {
		if doc.Folder == folder {
			out = append(out, doc)
		}
	}
	return out
}

// fileAt is the Drive's file at p, nil when there is none.
func (f *docsFixture) fileAt(p string) *anorak_model.Doc {
	doc, err := anorak_model.GetDocByPath(f.ctx, RepoDrive(f.repo).Scope(), docs.KindDoc, 0, strings.ToLower(p))
	require.NoError(f.t, err)
	return doc
}

func (f *docsFixture) docAt(p string) *anorak_model.Doc {
	doc, err := GetDocByPath(f.ctx, RepoDrive(f.repo), docs.KindDoc, 0, p)
	require.NoError(f.t, err)
	return doc
}

// TestDriveShareWrite: every write lands on the share in the issue's order: a version found there is recorded first
// (an edit on top of it is a conflict), the share's bytes are kept before they are overwritten or deleted (for types
// that keep history), a name the share has is never overwritten, folders move and go with one call each, outside files
// stay, and a failure at any point leaves the rows and the share agreeing after the next listing.
func TestDriveShareWrite(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})

	// upload, then edit: Markdown keeps history, so each version is also stored
	a, rev1, err := f.put(f.owner, "Notes/a.md", "one", PutDocOptions{CreateOnly: true})
	require.NoError(t, err)
	assert.Equal(t, "one", string(fake.Data("Notes/a.md")))
	assert.True(t, a.OnShare())
	assert.True(t, rev1.Stored())
	assert.Equal(t, int64(2), rev1.DoerID)
	a, rev2, err := f.put(f.owner, "Notes/a.md", "two", PutDocOptions{BaseRevisionID: rev1.ID})
	require.NoError(t, err)
	assert.Equal(t, "two", string(fake.Data("Notes/a.md")))
	assert.Equal(t, 2, a.Revisions)
	_, err = ListDriveFolder(ctx, d, "Notes")
	require.NoError(t, err)
	assert.Equal(t, 2, f.docAt("Notes/a.md").Revisions, "Anorak's own writes aren't found again")
	assert.Equal(t, []string{"uploaded doc Notes/a.md", "changed doc Notes/a.md"}, driveChanges(t))

	// an outside edit between opening and saving
	fake.Put("Notes/a.md", []byte("outside"))
	_, _, err = f.put(f.owner, "Notes/a.md", "three", PutDocOptions{BaseRevisionID: rev2.ID})
	require.ErrorIs(t, err, ErrDocShareConflict)
	require.ErrorIs(t, err, ErrDocConflict)
	assert.Equal(t, "outside", string(fake.Data("Notes/a.md")), "nothing overwritten")
	a = f.docAt("Notes/a.md")
	assert.Equal(t, 3, a.Revisions, "the outside version is recorded")
	assert.Equal(t, "outside", f.read(a, a.LatestRevisionID), "and its bytes kept with the conflict")
	require.True(t, f.revisions(a)[0].Stored())
	_, _, err = f.put(f.owner, "Notes/a.md", "three", PutDocOptions{BaseRevisionID: a.LatestRevisionID})
	require.NoError(t, err, "saving again after a reload works")
	assert.Equal(t, "three", string(fake.Data("Notes/a.md")))
	a = f.docAt("Notes/a.md")
	revs := f.revisions(a)
	require.Len(t, revs, 4)
	assert.True(t, revs[1].Stored(), "the share's bytes were kept before they were overwritten")
	assert.Equal(t, "outside", f.read(a, revs[1].ID))

	// a type that doesn't keep history on local storage keeps no bytes
	fake.Put("b.png", []byte(pngBytes("1")))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	blobs := len(f.blobs())
	b, brev, err := f.put(f.owner, "b.png", pngBytes("2"))
	require.NoError(t, err)
	assert.False(t, brev.Stored())
	assert.Len(t, f.revisions(b), 1, "the share's earlier version isn't kept")
	assert.Len(t, f.blobs(), blobs, "nothing stored for it")
	assert.Equal(t, pngBytes("2"), f.read(b, b.LatestRevisionID))

	// a new name the share has meanwhile: never overwritten, the person gets the exists flow
	fake.Put("c.md", []byte("theirs"))
	_, _, err = f.put(f.owner, "c.md", "mine", PutDocOptions{CreateOnly: true})
	require.ErrorIs(t, err, ErrDocExists)
	assert.Equal(t, "theirs", string(fake.Data("c.md")))
	c := f.docAt("c.md")
	assert.Equal(t, anorak_model.DocOutsideAdded, c.Outside, "found, as a listing would")
	fake.Put("Report.txt", []byte("theirs"))
	_, _, err = f.put(f.owner, "report.txt", "mine")
	require.ErrorIs(t, err, ErrDocExists, "the same name by another case, on a share that tells case apart")
	assert.Nil(t, fake.Data("report.txt"))
	assert.Equal(t, "Report.txt", f.docAt("report.txt").Path().String())
	fake.Put("Twin.md", []byte("theirs"))
	_, err = MoveDoc(ctx, d, f.owner, c.ID, "twin.md")
	require.ErrorIs(t, err, ErrDocExists, "a rename to it too")
	assert.Equal(t, "theirs", string(fake.Data("c.md")))
	assert.Nil(t, fake.Data("twin.md"))

	// a new file in a folder the share spells another way lands in that folder
	_, _, err = f.put(f.owner, "notes/d.md", "d", PutDocOptions{CreateOnly: true})
	require.NoError(t, err)
	assert.Equal(t, "d", string(fake.Data("Notes/d.md")))

	// rename and move: one rename on the share, and the next listing finds nothing to record
	moved, err := MoveDoc(ctx, d, f.owner, a.ID, "Other/a2.md")
	require.NoError(t, err)
	assert.Equal(t, "Other/a2.md", moved.Path().String())
	assert.Nil(t, fake.Data("Notes/a.md"))
	assert.Equal(t, "three", string(fake.Data("Other/a2.md")))
	_, err = ListDriveFolder(ctx, d, "Other")
	require.NoError(t, err)
	assert.Equal(t, 4, f.docAt("Other/a2.md").Revisions)
	_, err = RenameDoc(ctx, d, f.owner, moved.ID, "A2.md")
	require.NoError(t, err, "a rename by case")
	assert.Equal(t, "three", string(fake.Data("Other/A2.md")))

	// new folder: on the share at once
	made, err := MakeDriveFolder(ctx, d, f.owner, "Empty/Inner")
	require.NoError(t, err)
	assert.Equal(t, "Empty/Inner", made)
	list, err := ListDriveFolder(ctx, d, "Empty")
	require.NoError(t, err)
	assert.Equal(t, []string{"Empty/Inner"}, list.Folders)

	// folder move with a file added on the share meanwhile: it moves too
	_, _, err = f.put(f.owner, "F/x.md", "x")
	require.NoError(t, err)
	fake.Put("F/outside.txt", []byte("o"))
	n, err := MoveFolder(ctx, d, f.owner, "F", "G/F2")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "o", string(fake.Data("G/F2/outside.txt")))
	changes := len(driveChanges(t))
	_, err = ListDriveFolder(ctx, d, "G/F2")
	require.NoError(t, err)
	assert.Equal(t, 1, f.docAt("G/F2/x.md").Revisions, "its files keep their versions")
	assert.Equal(t, []string{"uploaded doc G/F2/outside.txt"}, driveChanges(t)[changes:])
	_, err = MoveFolder(ctx, d, f.owner, "Empty", "G")
	require.ErrorIs(t, err, ErrDocExists, "the target is there")
	_, err = MoveFolder(ctx, d, f.owner, "Empty", "Vacant")
	require.NoError(t, err, "an empty folder moves too")
	assert.Contains(t, fake.Names(), "Vacant/Inner")

	// folder delete keeps files added on the share meanwhile
	_, _, err = f.put(f.owner, "H/y.md", "y")
	require.NoError(t, err)
	fake.Put("H/new.txt", []byte("n"))
	gone, kept, err := DeleteDriveFolder(ctx, d, f.owner, "H")
	require.NoError(t, err)
	assert.True(t, kept)
	assert.Len(t, gone, 1)
	assert.Equal(t, []string{"H", "H/new.txt"}, filterPrefix(fake.Names(), "H"))
	bin := f.drivePaths(docs.KindBin)
	assert.Contains(t, bin, "H/y.md", "a kept version goes to Deleted files")
	_, kept, err = DeleteDriveFolder(ctx, d, f.owner, "Vacant")
	require.NoError(t, err)
	assert.False(t, kept)
	assert.Empty(t, filterPrefix(fake.Names(), "Vacant"))

	// delete a file, restore it from Deleted files; refused when the name is taken on the share
	require.NoError(t, DeleteDoc(ctx, d, f.owner, f.docAt("Notes/d.md").ID))
	assert.Nil(t, fake.Data("Notes/d.md"))
	binned, err := anorak_model.ListBinDocs(ctx, d.Scope())
	require.NoError(t, err)
	var dDoc *anorak_model.Doc
	for _, x := range binned {
		if x.Name == "d.md" {
			dDoc = x
		}
	}
	require.NotNil(t, dDoc)
	fake.Put("Notes/d.md", []byte("theirs"))
	_, err = RestoreFromBin(ctx, d, f.owner, dDoc.ID, "", false)
	require.ErrorIs(t, err, ErrDocShareNameTaken)
	assert.Equal(t, "theirs", string(fake.Data("Notes/d.md")))
	fake.Put("Notes/D2.md", []byte("theirs"))
	_, err = RestoreFromBin(ctx, d, f.owner, dDoc.ID, "Notes/d2.md", false)
	require.ErrorIs(t, err, ErrDocShareNameTaken, "taken by another case")
	assert.Nil(t, fake.Data("Notes/d2.md"))
	_, err = RestoreFromBin(ctx, d, f.owner, dDoc.ID, "Notes/d-back.md", false)
	require.NoError(t, err)
	assert.Equal(t, "d", string(fake.Data("Notes/d-back.md")))
	back := f.docAt("Notes/d-back.md")
	assert.True(t, back.OnShare())
	_, err = ListDriveFolder(ctx, d, "Notes")
	require.NoError(t, err)
	assert.Equal(t, back.Revisions, f.docAt("Notes/d-back.md").Revisions, "restored without a change found after")

	// a png with no kept version goes for good when deleted
	require.NoError(t, DeleteDoc(ctx, d, f.owner, b.ID))
	assert.NotContains(t, f.drivePaths(docs.KindBin), "b.png")
	assert.Nil(t, fake.Data("b.png"))

	// restore from history writes the stored version back as a new one
	a = f.docAt("Other/A2.md")
	revs = f.revisions(a)
	_, _, err = RestoreDocRevision(ctx, d, f.owner, a.ID, revs[len(revs)-1].ID, a.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, "one", string(fake.Data("Other/A2.md")))
	assert.Equal(t, 5, f.docAt("Other/A2.md").Revisions)
	a = f.docAt("Other/A2.md")
	_, _, err = RestoreDocRevision(ctx, d, f.owner, a.ID, a.LatestRevisionID, a.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, 5, f.docAt("Other/A2.md").Revisions, "restoring the latest adds nothing")
	fake.Put("Other/A2.md", []byte("elsewhere"))
	fake.Fail(placetest.OpOpen, driveplace.ErrUnreachable, 1)
	_, _, err = RestoreDocRevision(ctx, d, f.owner, a.ID, a.LatestRevisionID, a.LatestRevisionID)
	var shareErr *ShareError
	require.ErrorAs(t, err, &shareErr, "the outside version's bytes couldn't be kept: not a plain conflict")
	shareDown.Clear()
	_, _, err = RestoreDocRevision(ctx, d, f.owner, a.ID, a.LatestRevisionID, a.LatestRevisionID)
	require.ErrorIs(t, err, ErrDocShareConflict, "the latest the person saw isn't the share's any more")
	a = f.docAt("Other/A2.md")
	assert.True(t, f.revisions(a)[0].Stored())
	assert.Equal(t, "elsewhere", f.read(a, a.LatestRevisionID))

	// a file that keeps changing on the share isn't deleted
	fake.Fail(placetest.OpRemove, driveplace.ErrChanged, 2)
	require.ErrorIs(t, DeleteDoc(ctx, d, f.owner, a.ID), ErrDocShareChanged)
	assert.Equal(t, "elsewhere", string(fake.Data("Other/A2.md")))
	assert.NotNil(t, f.fileAt("Other/A2.md"))

	// agents write there too, with the task on the revision; artifacts stay on this server
	task := f.task(1)
	_, rev, err := PutDoc(ctx, d, task, PutDocOptions{Path: "w.md", Content: strings.NewReader("w"), Size: -1})
	require.NoError(t, err)
	assert.Equal(t, "w", string(fake.Data("w.md")))
	assert.Equal(t, task.Task.ID, rev.TaskID)
	_, _, err = f.put(task, "report.md", "artifact")
	require.NoError(t, err)
	assert.Nil(t, fake.Data("report.md"))

	// a writer naming no version doesn't overwrite one found on the share that nobody opened: kept, refused
	fake.Put("w.md", []byte("from elsewhere"))
	w, err := GetDriveFile(ctx, d, "w.md")
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocOutsideChanged, w.Outside)
	_, _, err = PutDoc(ctx, d, f.owner, PutDocOptions{Path: "w.md", Content: strings.NewReader("mine"), Size: -1, BaseRevisionID: w.LatestRevisionID, ExpectSeen: true})
	require.ErrorIs(t, err, ErrDocShareConflict)
	assert.Equal(t, "from elsewhere", f.read(w, w.LatestRevisionID))
	_, _, err = PutDoc(ctx, d, f.owner, PutDocOptions{Path: "w.md", Content: strings.NewReader("mine"), Size: -1, BaseRevisionID: w.LatestRevisionID, ExpectSeen: true})
	require.NoError(t, err, "opened since")
	assert.Equal(t, "mine", string(fake.Data("w.md")))
	assert.Equal(t, "from elsewhere", f.read(w, w.LatestRevisionID), "its bytes kept")

	// a move to another Drive deletes the source for good, only while it is the version copied
	fake.Put("gone.md", []byte("g"))
	g, err := GetDriveFile(ctx, d, "gone.md")
	require.NoError(t, err)
	fake.Put("gone.md", []byte("g2"))
	require.ErrorIs(t, DeleteDocAt(ctx, d, f.owner, g.ID, g.LatestRevisionID, g.LowerPath), ErrDocConflict)
	assert.Equal(t, "g2", string(fake.Data("gone.md")), "changed since: stays")
	g = f.docAt("gone.md")
	require.NoError(t, DeleteDocAt(ctx, d, f.owner, g.ID, g.LatestRevisionID, g.LowerPath))
	assert.Nil(t, fake.Data("gone.md"))
	assert.NotContains(t, f.drivePaths(docs.KindDoc), "gone.md")
	assert.NotContains(t, f.drivePaths(docs.KindBin), "gone.md", "no second copy in Deleted files")
}

func filterPrefix(names []string, prefix string) (out []string) {
	for _, n := range names {
		if n == prefix || strings.HasPrefix(n, prefix+"/") {
			out = append(out, n)
		}
	}
	return out
}

// TestDriveShareWriteFailures: the per-file limit and the share's free space refuse a write, and a failure at each
// point of the write order leaves nothing recorded that the share doesn't have.
func TestDriveShareWriteFailures(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)

	defer test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, 8)()
	_, _, err := f.put(f.owner, "big.txt", "123456789")
	var limit *DriveLimitError
	require.ErrorAs(t, err, &limit)
	assert.Nil(t, fake.Data("big.txt"))

	fake.SetFree(3)
	calls := len(fake.Calls)
	_, _, err = f.put(f.owner, "four.txt", "four", PutDocOptions{Size: 4})
	var full *ShareFullError
	require.ErrorAs(t, err, &full)
	assert.Equal(t, "The share has 3 B free.", full.Error())
	assert.Equal(t, []placetest.Op{placetest.OpFree}, fake.Calls[calls:], "refused before anything was sent")
	_, _, err = f.put(f.owner, "four.txt", "four")
	require.ErrorAs(t, err, &full, "a share that fills up while writing")
	require.ErrorIs(t, err, driveplace.ErrNoSpace)
	fake.SetFree(-1)
	_, _, err = f.put(f.owner, "four.txt", "four", PutDocOptions{Size: 4})
	require.NoError(t, err, "free space unknown: written")
	assert.Empty(t, f.drivePaths(docs.KindBin))

	doc := f.docAt("four.txt")
	fake.Put("four.txt", []byte("theirs")) // the outside version, not yet seen
	for _, op := range []placetest.Op{placetest.OpStat, placetest.OpOpen, placetest.OpWrite} {
		fake.Fail(op, driveplace.ErrUnreachable, 1)
		_, _, err = f.put(f.owner, "four.txt", "mine")
		_, isShare := errors.AsType[*ShareError](err)
		require.True(t, isShare, "%s: %v", op, err)
		assert.Equal(t, "theirs", string(fake.Data("four.txt")), "%s: the share's file stays", op)
		shareDown.Clear()
		_, err = ListDriveFolder(ctx, d, "")
		require.NoError(t, err)
		now := f.docAt("four.txt")
		assert.Equal(t, "theirs", f.read(now, now.LatestRevisionID), "%s: the row reads what the share has", op)
	}
	assert.Equal(t, anorak_model.DriveStorageOK, f.shareRow().State, "back to ok once a call went through")
	revs := f.revisions(doc)
	assert.Equal(t, 2, revs[0].Number, "only the outside version was recorded")

	now := f.docAt("four.txt")
	fake.Fail(placetest.OpRename, errors.New("login refused for user secret at //host/share"), 1)
	_, err = MoveDoc(ctx, d, f.owner, now.ID, "five.txt")
	var shareErr *ShareError
	require.ErrorAs(t, err, &shareErr)
	assert.NotContains(t, err.Error(), "secret", "no share details in the message")
	assert.Equal(t, "four.txt", f.docAt("four.txt").Path().String())
	shareDown.Clear()
	fake.Fail(placetest.OpRemove, driveplace.ErrUnreachable, 1)
	require.ErrorAs(t, DeleteDoc(ctx, d, f.owner, now.ID), &shareErr)
	assert.NotNil(t, fake.Data("four.txt"))
	assert.NotNil(t, f.fileAt("four.txt"), "nothing recorded")
	shareDown.Clear()

	fake.ChangeBetween("four.txt") // changes right after the write's Stat, so the write finds another version twice
	_, _, err = f.put(f.owner, "four.txt", "mine")
	require.NoError(t, err, "changed once: the write starts over and goes through")
	assert.Equal(t, "mine", string(fake.Data("four.txt")))
}

// TestDriveShareWriteFolder: the same writes on a real folder on the server: nothing half-written is ever left there.
func TestDriveShareWriteFolder(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	f.onShare()
	dir := t.TempDir()
	place, err := driveplace.OpenFolder(dir, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = place.Close() })
	t.Cleanup(test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) {
		return noClose{place}, nil
	}))
	d := RepoDrive(f.repo)

	_, rev, err := f.put(f.owner, "Docs/a.md", "one", PutDocOptions{CreateOnly: true})
	require.NoError(t, err)
	b, err := os.ReadFile(filepath.Join(dir, "Docs", "a.md"))
	require.NoError(t, err)
	assert.Equal(t, "one", string(b))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "Docs", "a.md"), []byte("outside edit"), 0o666))
	_, _, err = f.put(f.owner, "Docs/a.md", "two", PutDocOptions{BaseRevisionID: rev.ID})
	require.ErrorIs(t, err, ErrDocShareConflict)
	doc := f.docAt("Docs/a.md")
	_, _, err = f.put(f.owner, "Docs/a.md", "two", PutDocOptions{BaseRevisionID: doc.LatestRevisionID})
	require.NoError(t, err)
	revs := f.revisions(doc)
	assert.Equal(t, "outside edit", f.read(doc, revs[1].ID))

	defer test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, 4)()
	_, _, err = f.put(f.owner, "Docs/big.md", "too large")
	require.Error(t, err)
	_, err = MoveFolder(ctx, d, f.owner, "Docs", "Moved")
	require.NoError(t, err)
	_, err = ListDriveFolder(ctx, d, "Moved")
	require.NoError(t, err)
	assert.Equal(t, 3, f.docAt("Moved/a.md").Revisions, "a folder's rename leaves its files' versions as they were")
	_, _, err = DeleteDriveFolder(ctx, d, f.owner, "Moved")
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no temp file, no empty folder")
}

// noClose shares one open place between the calls of a test.
type noClose struct{ driveplace.Place }

func (noClose) Close() error { return nil }

func TestDriveShareDeleteUnreadFolder(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	fake.Put("Reports/a.md", []byte("a"))
	fake.Put("Reports/Q1/b.md", []byte("b"))
	fake.Put("Reports/Q1/c.md", []byte("c"))
	list, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"Reports"}, list.Folders)
	assert.Empty(t, filterPrefix(f.drivePaths(docs.KindDoc), "Reports"), "a folder isn't read with its parent")

	_, kept, err := DeleteDriveFolder(ctx, d, f.owner, "Reports")
	require.NoError(t, err)
	assert.True(t, kept, "files nobody read stay on the share")
	assert.Len(t, filterPrefix(fake.Names(), "Reports"), 5)

	restore := test.MockVariableValue(&setting.AnorakDocs.ShareMaxFiles, 2)
	n, _, _, capped, err := ReadDriveFolder(ctx, d, "Reports")
	restore()
	require.NoError(t, err)
	assert.True(t, capped)
	assert.Equal(t, 2, n, "the files read before SHARE_MAX_FILES")

	n, folderPrint, seen, capped, err := ReadDriveFolder(ctx, d, "Reports")
	require.NoError(t, err)
	assert.False(t, capped)
	assert.Equal(t, 3, n, "the folders under it are read too")
	assert.Equal(t, []string{"Q1"}, seen)
	fake.Put("Reports/Q1/late.md", []byte("late"))
	_, err = ListDriveFolder(ctx, d, "Reports/Q1")
	require.NoError(t, err)
	_, _, err = DeleteDriveFolderAt(ctx, d, f.owner, "Reports", folderPrint, seen)
	require.ErrorIs(t, err, ErrDocConflict, "a file read after the count")
	assert.Len(t, filterPrefix(fake.Names(), "Reports"), 6)

	n, folderPrint, seen, _, err = ReadDriveFolder(ctx, d, "Reports")
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	require.NoError(t, fake.Mkdir(ctx, "Reports/Q1/Late"))
	require.NoError(t, fake.Mkdir(ctx, "Reports/q1"))
	gone, kept, err := DeleteDriveFolderAt(ctx, d, f.owner, "Reports", folderPrint, seen)
	require.NoError(t, err)
	assert.True(t, kept, "empty folders made after the count stay")
	assert.Len(t, gone, 4)
	assert.Equal(t, []string{"Reports", "Reports/Q1", "Reports/Q1/Late", "Reports/q1"}, filterPrefix(fake.Names(), "Reports"))

	require.NoError(t, fake.RemoveDir(ctx, "Reports/Q1/Late"))
	require.NoError(t, fake.RemoveDir(ctx, "Reports/Q1"))
	_, folderPrint, seen, _, err = ReadDriveFolder(ctx, d, "Reports")
	require.NoError(t, err)
	assert.Equal(t, []string{"q1"}, seen)
	_, kept, err = DeleteDriveFolderAt(ctx, d, f.owner, "Reports", folderPrint, seen)
	require.NoError(t, err)
	assert.False(t, kept)
	assert.Empty(t, filterPrefix(fake.Names(), "Reports"))
}

// TestDriveShareRecordFailed: a write whose record fails after the share changed is recorded later with the same doc
//: a move keeps its ID and history, a delete lands in Deleted
// files by its writer as one delete, a removal for good leaves nothing there, and a restore's retry finishes it.
func TestDriveShareRecordFailed(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})
	defer test.MockVariableValue(&shareRecordFails, nil)()
	failNext := func(times ...int) {
		fails := 1
		if len(times) > 0 {
			fails = times[0]
		}
		shareRecordFails = func() error {
			if fails--; fails >= 0 {
				return errors.New("the database went away")
			}
			return nil
		}
	}

	a, _, err := f.put(f.owner, "a.md", "one")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "a.md", "two")
	require.NoError(t, err)
	failNext(4) // the move's record, then three tries to record it later, as while the database is away
	_, err = MoveDoc(ctx, d, f.owner, a.ID, "Moved/a2.md")
	require.Error(t, err)
	assert.Equal(t, "two", string(fake.Data("Moved/a2.md")))
	changes := len(driveChanges(t))
	for range 3 {
		_, err = ListDriveFolder(ctx, d, "")
		require.Error(t, err, "kept for the next try")
	}
	assert.Equal(t, a.ID, f.docAt("a.md").ID, "and the old file isn't taken as deleted meanwhile")
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	moved := f.fileAt("Moved/a2.md")
	require.NotNil(t, moved)
	assert.Equal(t, a.ID, moved.ID, "the same doc")
	assert.Equal(t, 2, moved.Revisions, "with its history")
	assert.Equal(t, anorak_model.DocOutsideNone, moved.Outside)
	assert.Empty(t, f.drivePaths(docs.KindBin))
	assert.Equal(t, []string{"moved doc Moved/a2.md from a.md"}, driveChanges(t)[changes:], "by the person")

	// an edit there before the move is recorded, even one keeping the file's size and modified time, is found after it
	c, _, err := f.put(f.owner, "c.md", "cccc")
	require.NoError(t, err)
	failNext()
	_, err = MoveDoc(ctx, d, f.owner, c.ID, "c2.md")
	require.Error(t, err)
	fake.PutSameTime("c2.md", []byte("dddd"))
	for range 2 {
		_, err = ListDriveFolder(ctx, d, "")
		require.NoError(t, err)
	}
	c = f.docAt("c2.md")
	assert.Equal(t, "dddd", f.read(c, c.LatestRevisionID))

	_, _, err = f.put(f.owner, "F/x.md", "x")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "F/sub/y.md", "y")
	require.NoError(t, err)
	x := f.docAt("F/x.md")
	failNext()
	_, err = MoveFolder(ctx, d, f.owner, "F", "G")
	require.Error(t, err)
	_, err = ListDriveFolder(ctx, d, "G")
	require.NoError(t, err)
	assert.Equal(t, x.ID, f.docAt("G/x.md").ID)
	assert.NotNil(t, f.fileAt("G/sub/y.md"))
	assert.Nil(t, f.fileAt("F/x.md"))
	assert.Empty(t, f.drivePaths(docs.KindBin))

	_, _, err = f.put(f.owner, "H/1.md", "1")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "H/2.md", "2")
	require.NoError(t, err)
	failNext()
	_, _, err = DeleteDriveFolder(ctx, d, f.owner, "H")
	require.Error(t, err)
	assert.Nil(t, fake.Data("H/1.md"))
	_, _, err = f.put(f.owner, "later.md", "l")
	require.NoError(t, err, "the next write records it first")
	bin, err := anorak_model.ListBinDocs(ctx, d.Scope())
	require.NoError(t, err)
	require.Len(t, bin, 2)
	for _, b := range bin {
		assert.Equal(t, f.owner.Doer.ID, b.DeleterID)
		assert.False(t, b.DeletedOnShare)
		assert.Equal(t, "H", b.DeletedFolder)
		assert.Equal(t, bin[0].DeleteGroup, b.DeleteGroup, "one delete")
	}

	failNext()
	_, err = RestoreFromBin(ctx, d, f.owner, bin[0].ID, "", true)
	require.Error(t, err)
	assert.Equal(t, "1", string(fake.Data("H/1.md")))
	_, err = db.GetEngine(ctx).Where("op = ?", anorak_model.ShareChangeRestore).Cols("token").Update(&anorak_model.DriveShareChange{})
	require.NoError(t, err) // as a crash before the written versions were noted: the files are known by their bytes
	unwritten, err := fake.Stat(ctx, bin[1].Path().String())
	require.NoError(t, err)
	require.NoError(t, fake.Remove(ctx, bin[1].Path().String(), &unwritten.Token)) // and before the second was written
	back, err := RestoreFromBin(ctx, d, f.owner, bin[0].ID, "", true)
	require.NoError(t, err, "the retry finishes it, rather than finding the name taken")
	assert.Len(t, back, 2)
	assert.Equal(t, bin[0].ID, f.docAt(bin[0].Path().String()).ID)
	assert.Empty(t, f.drivePaths(docs.KindBin))
	_, err = ListDriveFolder(ctx, d, "H")
	require.NoError(t, err)
	assert.Equal(t, 1, f.docAt("H/1.md").Revisions)
	assert.Len(t, filterPrefix(f.drivePaths(docs.KindDoc), "H"), 2, "no second rows")
	_, err = RestoreFromBin(ctx, d, DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5})}, bin[1].ID, "", true)
	require.ErrorIs(t, err, ErrDocPermission, "answered only to a writer")
	again, err := RestoreFromBin(ctx, d, f.owner, bin[1].ID, "", true)
	require.NoError(t, err, "asked again, the restore is done")
	assert.Len(t, again, 1)

	g := f.docAt("later.md")
	failNext()
	require.Error(t, DeleteDocAt(ctx, d, f.owner, g.ID, g.LatestRevisionID, g.LowerPath))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Nil(t, f.fileAt("later.md"))
	assert.Empty(t, f.drivePaths(docs.KindBin), "a removal for good leaves no copy in Deleted files")

	// a folder another computer put in place of the moved one: dropped, the listings take what's there
	_, _, err = f.put(f.owner, "P/p.md", "p")
	require.NoError(t, err)
	p := f.docAt("P/p.md")
	failNext()
	_, err = MoveFolder(ctx, d, f.owner, "P", "Q")
	require.Error(t, err)
	q, err := fake.Stat(ctx, "Q/p.md")
	require.NoError(t, err)
	require.NoError(t, fake.Remove(ctx, "Q/p.md", &q.Token))
	require.NoError(t, fake.RemoveDir(ctx, "Q"))
	fake.Put("Q/other.md", []byte("o"))
	for range 2 {
		_, err = ListDriveFolder(ctx, d, "")
		require.NoError(t, err)
	}
	_, err = ListDriveFolder(ctx, d, "Q")
	require.NoError(t, err)
	assert.Nil(t, f.fileAt("Q/p.md"))
	assert.NotEqual(t, p.ID, f.docAt("Q/other.md").ID)
	assert.Contains(t, f.drivePaths(docs.KindBin), "P/p.md", "deleted on the share")

	// the target gone from the share meanwhile: the change is dropped and the listing takes the file as found
	b, _, err := f.put(f.owner, "b.md", "b")
	require.NoError(t, err)
	failNext()
	_, err = MoveDoc(ctx, d, f.owner, b.ID, "b2.md")
	require.Error(t, err)
	e, err := fake.Stat(ctx, "b2.md")
	require.NoError(t, err)
	require.NoError(t, fake.Remove(ctx, "b2.md", &e.Token))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.NotNil(t, f.fileAt("b.md"), "a listing that read the share while the change was pending leaves it")
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Nil(t, f.fileAt("b.md"))
	assert.Contains(t, f.drivePaths(docs.KindBin), "b.md", "deleted on the share, its kept version in Deleted files")

	// a removal the share makes but whose answer is lost: settled later into the same delete
	_, _, err = f.put(f.owner, "U/1.md", "1")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "U/2.md", "2")
	require.NoError(t, err)
	fake.Around(placetest.OpRemove, nil, fake.LoseRemove)
	_, _, err = DeleteDriveFolder(ctx, d, f.owner, "U")
	var shareErr *ShareError
	require.ErrorAs(t, err, &shareErr)
	assert.Empty(t, filterPrefix(fake.Names(), "U/"), "both removed")
	shareDown.Clear()
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	var groups []int64
	for _, b := range f.binAt("U") {
		assert.Equal(t, f.owner.Doer.ID, b.DeleterID)
		assert.False(t, b.DeletedOnShare)
		groups = append(groups, b.DeleteGroup)
	}
	require.Len(t, groups, 2)
	assert.Equal(t, groups[0], groups[1], "one delete")

	// a group restore whose second name another computer takes after the first file was written, and whose undo fails:
	// a retry puts back the first and still finds the second's name taken, which shows on the next refresh
	u, err := anorak_model.ListBinGroup(ctx, d.Scope(), groups[0]) // in the order the restore writes them
	require.NoError(t, err)
	require.Len(t, u, 2)
	fake.Around(placetest.OpWrite, nil, func() {
		fake.Put(u[1].Path().String(), []byte("theirs"))
		fake.Fail(placetest.OpRemove, driveplace.ErrUnreachable, 1)
	})
	_, err = RestoreFromBin(ctx, d, f.owner, u[0].ID, "", true)
	require.ErrorIs(t, err, ErrDocShareNameTaken)
	_, err = RestoreFromBin(ctx, d, f.owner, u[0].ID, "", true)
	require.ErrorIs(t, err, ErrDocShareNameTaken, "not answered as done")
	assert.Equal(t, u[0].ID, f.docAt(u[0].Path().String()).ID)
	_, err = ListDriveFolder(ctx, d, "U")
	require.NoError(t, err)
	theirs := f.fileAt(u[1].Path().String())
	require.NotNil(t, theirs)
	assert.NotEqual(t, u[1].ID, theirs.ID)
	assert.Equal(t, []string{u[1].Path().String()}, filterPrefix(f.drivePaths(docs.KindBin), "U"))
}

// TestDriveShareListingSkipsOwnChanges: a listing that reads the share while Anorak adds and removes a file there
// doesn't add it back.
func TestDriveShareListingSkipsOwnChanges(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})
	_, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)

	fake.Around(placetest.OpList, func() {
		_, _, err := f.put(f.owner, "flash.md", "f")
		assert.NoError(t, err)
	}, func() {
		assert.NoError(t, DeleteDoc(ctx, d, f.owner, f.docAt("flash.md").ID))
	})
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Nil(t, fake.Data("flash.md"))
	assert.Nil(t, f.fileAt("flash.md"), "not added back")
	assert.Equal(t, []string{"uploaded doc flash.md", "deleted doc flash.md"}, driveChanges(t))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"flash.md"}, f.drivePaths(docs.KindBin))

	// a move onto a file another computer just added, which the share refuses, doesn't keep the listing from it
	m, _, err := f.put(f.owner, "m.md", "m")
	require.NoError(t, err)
	fake.Put("theirs.md", []byte("t"))
	fake.Around(placetest.OpList, nil, func() {
		_, err := MoveDoc(ctx, d, f.owner, m.ID, "theirs.md")
		assert.ErrorIs(t, err, ErrDocExists)
	})
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.NotNil(t, f.fileAt("theirs.md"), "shown on this refresh")
	assert.Equal(t, m.ID, f.docAt("m.md").ID)

	// an upload whose record fails while a listing reads the share: that listing records it once, by the person
	defer test.MockVariableValue(&shareRecordFails, nil)()
	changes := len(driveChanges(t))
	fake.Around(placetest.OpList, nil, func() {
		shareRecordFails = func() error { shareRecordFails = nil; return errors.New("the database went away") }
		_, _, err := f.put(f.owner, "during.md", "d")
		assert.Error(t, err)
	})
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	during := f.fileAt("during.md")
	require.NotNil(t, during)
	assert.Equal(t, anorak_model.DocOutsideNone, during.Outside)
	assert.Equal(t, 1, during.Revisions)
	assert.Equal(t, []string{"uploaded doc during.md"}, driveChanges(t)[changes:])
}

// TestDriveShareFolderMoveKeepsVersions: a folder move keeps its files' versions, so a change made on the share before
// it is found after it, even one that kept the file's size and modified time.
func TestDriveShareFolderMoveKeepsVersions(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	_, _, err := f.put(f.owner, "K/k.md", "aaaa")
	require.NoError(t, err)
	fake.PutSameTime("K/k.md", []byte("bbbb"))
	_, err = MoveFolder(ctx, d, f.owner, "K", "L")
	require.NoError(t, err)
	_, err = ListDriveFolder(ctx, d, "L")
	require.NoError(t, err)
	k := f.docAt("L/k.md")
	assert.Equal(t, 2, k.Revisions, "the outside change is recorded")
	assert.Equal(t, "bbbb", f.read(k, k.LatestRevisionID))
}

// TestDriveShareWriteRecordFailed: an upload or edit whose record fails after the share took it is recorded later as
// its write would have been, by its writer, with its version kept for a type that keeps history, and its staged blob
// kept until then and no longer.
func TestDriveShareWriteRecordFailed(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, row := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})
	defer test.MockVariableValue(&shareRecordFails, nil)()
	failNext := func(times int) {
		shareRecordFails = func() error {
			if times--; times >= 0 {
				return errors.New("the database went away")
			}
			return nil
		}
	}
	pending := func() []*anorak_model.DriveShareChange {
		list, err := anorak_model.ListPendingDriveShareChanges(ctx, row.ID)
		require.NoError(t, err)
		return list
	}
	list := func() {
		_, err := ListDriveFolder(ctx, d, "")
		require.NoError(t, err)
	}
	forgetToken := func() { // as a crash before the written version was noted: the file is known by its bytes
		_, err := db.GetEngine(ctx).Where("done = ?", false).Cols("token").Update(&anorak_model.DriveShareChange{})
		require.NoError(t, err)
	}
	byNumber := func(doc *anorak_model.Doc, n int) *anorak_model.DocRevision {
		for _, r := range f.revisions(doc) {
			if r.Number == n {
				return r
			}
		}
		t.Fatalf("no revision %d", n)
		return nil
	}

	failNext(4) // the upload's record, then three tries to record it later, as while the database is away
	_, _, err := f.put(f.owner, "a.md", "one")
	require.Error(t, err)
	assert.Equal(t, "one", string(fake.Data("a.md")))
	notes := pending()
	require.Len(t, notes, 1)
	assert.NotEmpty(t, notes[0].Token, "the written version is noted")
	assert.Contains(t, f.blobs(), notes[0].BlobPath, "its blob is kept")
	held, err := anorak_model.DocBlobRecorded(ctx, notes[0].BlobPath)
	require.NoError(t, err)
	assert.True(t, held, "and the doctor leaves it")
	changes := len(driveChanges(t))
	for range 3 {
		_, err = ListDriveFolder(ctx, d, "")
		require.Error(t, err, "kept for the next try")
	}
	list()
	a := f.docAt("a.md")
	assert.Equal(t, anorak_model.DocOutsideNone, a.Outside)
	rev := byNumber(a, 1)
	assert.Equal(t, f.owner.Doer.ID, rev.DoerID)
	assert.Equal(t, notes[0].BlobPath, rev.StoragePath, "the version written is stored")
	assert.Equal(t, "one", f.read(a, rev.ID))
	assert.Equal(t, []string{"uploaded doc a.md"}, driveChanges(t)[changes:], "by the person")
	assert.Empty(t, pending())

	// an edit another computer changes before it is recorded: the person's version, then theirs on top
	failNext(1)
	_, _, err = f.put(f.owner, "a.md", "two", PutDocOptions{BaseRevisionID: a.LatestRevisionID})
	require.Error(t, err)
	fake.Put("a.md", []byte("three"))
	list()
	list()
	a = f.docAt("a.md")
	assert.Equal(t, 3, a.Revisions)
	assert.Equal(t, f.owner.Doer.ID, byNumber(a, 2).DoerID)
	assert.Equal(t, "two", f.read(a, byNumber(a, 2).ID))
	assert.Equal(t, int64(0), byNumber(a, 3).DoerID)
	assert.Equal(t, anorak_model.DocOutsideChanged, a.Outside)

	// a type that keeps no history: the share's version by the person, and the blob goes
	failNext(1)
	_, _, err = f.put(f.owner, "b.png", pngBytes("1"))
	require.Error(t, err)
	blob := pending()[0].BlobPath
	list()
	b := f.docAt("b.png")
	assert.Equal(t, f.owner.Doer.ID, byNumber(b, 1).DoerID)
	assert.False(t, byNumber(b, 1).Stored())
	assert.NotContains(t, f.blobs(), blob)

	// its version not noted: known by its bytes
	failNext(1)
	_, _, err = f.put(f.owner, "c.md", "c")
	require.Error(t, err)
	forgetToken()
	list()
	c := f.docAt("c.md")
	assert.Equal(t, f.owner.Doer.ID, byNumber(c, 1).DoerID)
	assert.Equal(t, anorak_model.DocOutsideNone, c.Outside)

	// not noted and changed on the share since: dropped with its blob, the listing takes what is there
	failNext(1)
	_, _, err = f.put(f.owner, "e.md", "mine")
	require.Error(t, err)
	forgetToken()
	blob = pending()[0].BlobPath
	fake.Put("e.md", []byte("theirs"))
	list()
	list()
	e := f.docAt("e.md")
	assert.Equal(t, anorak_model.DocOutsideAdded, e.Outside)
	assert.Equal(t, "theirs", f.read(e, e.LatestRevisionID))
	assert.NotContains(t, f.blobs(), blob)
	assert.Empty(t, pending())

	// a write the share made whose answer was lost: recorded by the next write
	fake.LoseWrite()
	_, _, err = f.put(f.owner, "g.md", "g")
	var shareErr *ShareError
	require.ErrorAs(t, err, &shareErr)
	assert.Equal(t, "g", string(fake.Data("g.md")))
	require.Len(t, pending(), 1)
	shareDown.Clear()
	_, _, err = f.put(f.owner, "h.md", "h")
	require.NoError(t, err, "the next write records it first")
	g := f.docAt("g.md")
	assert.Equal(t, f.owner.Doer.ID, byNumber(g, 1).DoerID)
	assert.Equal(t, "g", f.read(g, g.LatestRevisionID))
	assert.Empty(t, pending())
}
