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
	assert.Equal(t, 1, f.docAt("G/F2/x.md").Revisions, "the move's new versions are recorded")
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
	assert.NotNil(t, f.docAt("Other/A2.md"))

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
	assert.NotNil(t, f.docAt("four.txt"), "nothing recorded")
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
	_, _, err = DeleteDriveFolder(ctx, d, f.owner, "Moved")
	require.NoError(t, err)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no temp file, no empty folder")
}

// noClose shares one open place between the calls of a test.
type noClose struct{ driveplace.Place }

func (noClose) Close() error { return nil }
