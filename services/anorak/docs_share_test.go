// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"io"
	"path"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onShare puts the fixture repo's Drive on a fake share, connected by its owner.
func (f *docsFixture) onShare() (*placetest.Fake, *anorak_model.DriveStorage) {
	require.NoError(f.t, db.TruncateBeans(f.ctx, new(anorak_model.DriveStorage), new(anorak_model.DriveCopy), new(anorak_model.DriveChange), new(anorak_model.Trigger)))
	fake := placetest.New()
	f.t.Cleanup(test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) { return fake, nil }))
	row := &anorak_model.DriveStorage{
		OwnerID: 2, RepoID: 1, Kind: anorak_model.DriveStorageFolder, Address: "/srv/share", ConnectedByID: 2, Version: 1, State: anorak_model.DriveStorageOK,
	}
	require.NoError(f.t, anorak_model.InsertDriveStorage(f.ctx, row))
	shareDown.Clear()
	f.t.Cleanup(shareDown.Clear)
	return fake, row
}

func (f *docsFixture) shareRow() *anorak_model.DriveStorage {
	row, err := anorak_model.GetDriveStorage(f.ctx, anorak_model.RepoDocScope(1))
	require.NoError(f.t, err)
	require.NotNil(f.t, row)
	return row
}

func (f *docsFixture) drivePaths(kind docs.Kind) (out []string) {
	list, err := anorak_model.ListDocs(f.ctx, anorak_model.ListDocsOptions{Scope: anorak_model.RepoDocScope(1), Kind: kind})
	require.NoError(f.t, err)
	for _, d := range list {
		out = append(out, d.Path().String())
	}
	return out
}

func removeOnShare(t *testing.T, fake *placetest.Fake, p string) {
	e, err := fake.Stat(t.Context(), p)
	require.NoError(t, err)
	if e.Dir {
		require.NoError(t, fake.RemoveDir(t.Context(), p))
		return
	}
	require.NoError(t, fake.Remove(t.Context(), p, &e.Token))
}

// TestDriveShareRead: listings and opening a file mirror the share (new, changed, case-renamed and gone files, skipped
// names, a partial listing removing nothing), older versions have no bytes, a read is one version, search reads the
// share, an unreachable share answers the rows as they were and fails fast, and changes there
// start triggers once, as the person who connected it.
func TestDriveShareRead(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})

	fake.Put("a.txt", []byte("hello share"))
	fake.Put("Docs/b.md", []byte("# b"))
	fake.Put("z.txt", []byte("z"))
	fake.Put("C.txt", []byte("c"))
	fake.Put("c.txt", []byte("c2"))
	fake.PutLink("link")
	fake.Put(".DS_Store", []byte("junk"))
	fake.Put(".anorak-x1", nil)

	list, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.True(t, list.Share && list.Listed)
	assert.Equal(t, []string{"Docs"}, list.Folders)
	var skipped []string
	for _, s := range list.Skipped {
		skipped = append(skipped, s.Path)
	}
	assert.Equal(t, []string{"c.txt", "link"}, skipped, "a case twin and a link; junk drops silently")
	assert.Len(t, DriveShareSkipped(f.shareRow()), 2, "kept on the storage row")
	assert.Equal(t, []string{"a.txt", "C.txt", "z.txt"}, f.drivePaths(docs.KindDoc))
	assert.Equal(t, []string{"uploaded doc C.txt", "uploaded doc a.txt", "uploaded doc z.txt"}, driveChanges(t))
	changes, err := anorak_model.ListDriveChanges(ctx, 1)
	require.NoError(t, err)
	assert.True(t, changes[0].OnShare)
	assert.Equal(t, int64(2), changes[0].DoerID, "by the person who connected it")
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Len(t, driveChanges(t), 3, "found once")

	sub, err := ListDriveFolder(ctx, d, "docs")
	require.NoError(t, err, "a folder opens by any case")
	assert.Len(t, sub.Docs, 1)

	a, err := GetDriveFile(ctx, d, "a.txt")
	require.NoError(t, err)
	assert.True(t, a.OnShare())
	assert.Equal(t, anorak_model.DocOutsideAdded, a.Outside)
	rev1, err := anorak_model.GetDocRevision(ctx, a.ID, a.LatestRevisionID)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocContentOnShare, rev1.Content)
	assert.Equal(t, "hello share", f.read(a, a.LatestRevisionID))
	a, err = GetDriveFile(ctx, d, "A.TXT")
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DocOutsideNone, a.Outside, "opened")

	fake.Put("a.txt", []byte("hello again"))
	a, err = GetDriveFile(ctx, d, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, 2, a.Revisions)
	assert.Equal(t, anorak_model.DocOutsideChanged, a.Outside)
	assert.Equal(t, "hello again", f.read(a, a.LatestRevisionID))
	_, _, err = OpenDocRevision(ctx, a, rev1.ID)
	assert.ErrorIs(t, err, ErrDocNoContent, "an older version stays only on the share's past")

	fake.ChangeBetween("a.txt")
	b, err := ReadDocRevision(ctx, a, a.LatestRevisionID, 1024)
	require.NoError(t, err)
	assert.Equal(t, "hello again changed", string(b), "read once more as the share's version")
	a, err = GetDriveFile(ctx, d, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, 3, a.Revisions)

	f.openIndex()
	f.index()
	assert.Equal(t, []string{"a.txt"}, f.paths(f.search("again")))

	fake.Put("Fresh/new.txt", []byte("new"))
	fresh, err := GetDriveFile(ctx, d, "fresh/new.txt")
	require.NoError(t, err, "opens before any listing found it")
	assert.Equal(t, "Fresh/new.txt", fresh.Path().String())
	removeOnShare(t, fake, "Fresh/new.txt")
	removeOnShare(t, fake, "Fresh")
	limits, err := GetDriveLimits(ctx, d, docs.KindDoc)
	require.NoError(t, err)
	assert.True(t, limits.Share)
	assert.Equal(t, int64(1024*1024*1024), limits.Free)

	fake.PartialList("")
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "C.txt", "Docs/b.md", "z.txt"}, f.drivePaths(docs.KindDoc), "a short listing removes nothing the share still has")

	removeOnShare(t, fake, "C.txt")
	removeOnShare(t, fake, "z.txt")
	removeOnShare(t, fake, "Docs/b.md")
	removeOnShare(t, fake, "Docs")
	fake.Fail(placetest.OpStat, driveplace.ErrUnreachable, 2)
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "c.txt", "Docs/b.md", "z.txt"}, f.drivePaths(docs.KindDoc), "a Stat that fails removes nothing")
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt", "c.txt"}, f.drivePaths(docs.KindDoc), "c.txt takes C.txt's row, the others go")
	assert.Empty(t, f.drivePaths(docs.KindBin), "nothing kept here: gone for good")
	assert.Len(t, DriveShareSkipped(f.shareRow()), 1)
	c, err := GetDriveFile(ctx, d, "c.txt")
	require.NoError(t, err)
	assert.Equal(t, "c2", f.read(c, c.LatestRevisionID))
	assert.Contains(t, driveChanges(t), "moved doc c.txt from C.txt")
	assert.Contains(t, driveChanges(t), "deleted doc Docs/b.md")
	_, err = GetDriveFile(ctx, d, "Docs/b.md")
	require.ErrorIs(t, err, ErrDocNotExist)

	fake.Fail(placetest.OpList, driveplace.ErrUnreachable, 1)
	list, err = ListDriveFolder(ctx, d, "")
	shareErr, ok := errors.AsType[*ShareError](err)
	require.True(t, ok, "%v", err)
	assert.Contains(t, shareErr.AgentMessage(), "can't be reached")
	assert.Len(t, list.Docs, 2, "the rows as they last were")
	assert.Equal(t, anorak_model.DriveStorageUnreachable, f.shareRow().State)
	calls := len(fake.Calls)
	doc, err := GetDriveFile(ctx, d, "a.txt")
	_, ok = errors.AsType[*ShareError](err)
	assert.True(t, ok)
	assert.Equal(t, a.ID, doc.ID)
	assert.Len(t, fake.Calls, calls, "fails fast while the share was just down")
	shareDown.Clear()
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DriveStorageOK, f.shareRow().State)
}

// TestDriveShareTriggerPaused: changes on the share start nothing while the person who connected it may no longer
// write, and say why on the storage row; it clears once a change goes through.
func TestDriveShareTriggerPaused(t *testing.T) {
	f := newDocsFixture(t)
	f.onShare()
	kept, err := keepShareChanges(f.ctx, f.repo, []*anorak_model.DriveChange{{OnShare: true, DoerID: 9999}, {DoerID: 9999}})
	require.NoError(t, err)
	assert.Len(t, kept, 1, "only the change made through Anorak")
	assert.Contains(t, f.shareRow().TriggerPaused, "no longer has write access")
	kept, err = keepShareChanges(f.ctx, f.repo, []*anorak_model.DriveChange{{OnShare: true, DoerID: 2}})
	require.NoError(t, err)
	assert.Len(t, kept, 1)
	assert.Empty(t, f.shareRow().TriggerPaused)

	_, err = keepShareChanges(f.ctx, f.repo, []*anorak_model.DriveChange{{OnShare: true, DoerID: 9999}})
	require.NoError(t, err)
	row := f.shareRow()
	row.ConnectedByID = 2 // reconnected by someone who may write
	_, err = db.GetEngine(f.ctx).ID(row.ID).Cols("connected_by_id").Update(row)
	require.NoError(t, err)
	require.NoError(t, walkShare(f.ctx, row))
	assert.Empty(t, f.shareRow().TriggerPaused, "the next check clears it, with no change needed")
}

// listHook runs after each List, as another reader might between a listing and its commit.
type listHook struct {
	*placetest.Fake
	after func()
}

func (h *listHook) List(ctx context.Context, dir string) ([]driveplace.Entry, error) {
	list, err := h.Fake.List(ctx, dir)
	if h.after != nil {
		after := h.after
		h.after = nil
		after()
	}
	return list, err
}

// TestDriveShareStaleListing: a listing that saw a file's older version doesn't record it over the newer one a read
// recorded meanwhile.
func TestDriveShareStaleListing(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	h := &listHook{Fake: fake}
	t.Cleanup(test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) { return h, nil }))
	d := RepoDrive(f.repo)
	fake.Put("a.txt", []byte("one"))
	_, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)

	fake.Put("a.txt", []byte("two"))
	h.after = func() {
		fake.Put("a.txt", []byte("three"))
		_, err := GetDriveFile(ctx, d, "a.txt")
		require.NoError(t, err)
	}
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	a, err := GetDriveFile(ctx, d, "a.txt")
	require.NoError(t, err)
	assert.Equal(t, 2, a.Revisions, "the listing's \"two\" was older than the read's \"three\"")
	assert.Equal(t, "three", f.read(a, a.LatestRevisionID))
}

// TestDriveShareWalk: the background check stops at SHARE_MAX_FILES, goes on from where a stopped walk was, backs off
// while the share doesn't answer, and a Drive whose files are all only on the share can switch back.
func TestDriveShareWalk(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, row := f.onShare()
	fake.Put("top.txt", []byte("t"))
	fake.Put("a/1.txt", []byte("a1"))
	fake.Put("a/2.txt", []byte("a2"))
	fake.Put("b/1.txt", []byte("b1"))

	func() {
		defer test.MockVariableValue(&setting.AnorakDocs.ShareMaxFiles, 2)()
		require.NoError(t, walkShare(ctx, row))
		require.NoError(t, walkShare(ctx, f.shareRow()), "the next walk starts at the top again")
	}()
	row = f.shareRow()
	assert.EqualValues(t, 2, row.Capped)
	assert.Empty(t, row.WalkNext)
	assert.Equal(t, []string{"a/1.txt", "top.txt"}, f.drivePaths(docs.KindDoc))
	assert.Greater(t, row.NextCheckUnix, timeutil.TimeStampNow())

	row.WalkNext, row.WalkFiles = "b", 2
	fake.Put("a/3.txt", []byte("a3"))
	require.NoError(t, walkShare(ctx, row))
	assert.Equal(t, []string{"a/1.txt", "b/1.txt", "top.txt"}, f.drivePaths(docs.KindDoc), "a stopped walk goes on at b, a is done")
	row = f.shareRow()
	assert.Zero(t, row.Capped)

	fake.Fail(placetest.OpList, driveplace.ErrUnreachable, 2)
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute} {
		require.NoError(t, walkShare(ctx, row))
		row = f.shareRow()
		assert.Equal(t, i+1, row.CheckFailures)
		assert.InDelta(t, float64(timeutil.TimeStampNow().AddDuration(wait)), float64(row.NextCheckUnix), 2)
	}
	_, err := db.GetEngine(ctx).ID(row.ID).Cols("next_check_unix").Update(&anorak_model.DriveStorage{})
	require.NoError(t, err)
	require.NoError(t, CheckDriveShares(ctx))
	row = f.shareRow()
	assert.Zero(t, row.CheckFailures)
	assert.Equal(t, []string{"a/1.txt", "a/2.txt", "a/3.txt", "b/1.txt", "top.txt"}, f.drivePaths(docs.KindDoc))

	func() {
		defer test.MockVariableValue(&setting.AnorakDocs.ShareMaxFiles, 5)()
		require.NoError(t, walkShare(ctx, f.shareRow()))
	}()
	assert.Zero(t, f.shareRow().Capped, "exactly SHARE_MAX_FILES files: all of them read")

	assert.True(t, walkReaches("b", "b/c"))
	assert.True(t, walkReaches("c", "b/c"))
	assert.False(t, walkReaches("a", "b/c"))
	assert.False(t, walkReaches("b/a", "b/c"))

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	fake.Put("b/new.txt", []byte("new")) // since the last check: the copy back's walk brings it
	v, err := DisconnectDriveStorage(ctx, admin, RepoDrive(f.repo))
	require.NoError(t, err)
	require.NotNil(t, v.Copy)
	assert.True(t, v.Copy.Back)
	_, _, err = f.put(f.owner, "x.txt", "x")
	assert.ErrorIs(t, err, ErrDriveShareCopyingBack)
	list, err := ListDriveFolder(ctx, RepoDrive(f.repo), "a")
	require.NoError(t, err, "reads still go to the share")
	assert.Len(t, list.Docs, 3)
	require.NoError(t, runDriveCopy(ctx, row.ID))
	gone, err := anorak_model.GetDriveStorage(ctx, anorak_model.RepoDocScope(1))
	require.NoError(t, err)
	assert.Nil(t, gone)
	assert.Equal(t, []string{"a/1.txt", "a/2.txt", "a/3.txt", "b/1.txt", "b/new.txt", "top.txt"}, f.drivePaths(docs.KindDoc), "every file came back")
	doc, err := GetDocByPath(ctx, RepoDrive(f.repo), docs.KindDoc, 0, "b/new.txt")
	require.NoError(t, err)
	assert.Equal(t, "new", f.read(doc, doc.LatestRevisionID))
	assert.Empty(t, doc.ShareToken, "stored on this server now")
	assert.Equal(t, []byte("t"), fake.Data("top.txt"), "the share is left as it is")
}

// TestDriveShareNFDNames: names a share spells in NFD, as macOS writes them, show in NFC like the rest, and every read
// and write reaches the share's own spelling; a name differing from another only by Unicode form is skipped like a
// case twin.
func TestDriveShareNFDNames(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	driveSignals(t)
	addDriveTrigger(t, "drive", &anorak_model.EventConfig{Type: "drive"})
	defer test.MockVariableValue(&shareRecordFails, nil)()
	const nfdDir, nfcDir = "Cafe\u0301", "Caf\u00e9"
	const nfdName, nfcName = "re\u0301sume\u0301.md", "r\u00e9sum\u00e9.md"

	fake.Put(nfdDir+"/"+nfdName, []byte("bonjour"))
	fake.Put("twin-"+nfdName, []byte("nfd"))
	fake.Put("twin-"+nfcName, []byte("nfc"))
	a, err := GetDriveFile(ctx, d, nfcDir+"/"+nfcName)
	require.NoError(t, err, "opens before any listing found it")
	assert.Equal(t, nfcDir+"/"+nfcName, a.Path().String())
	assert.Equal(t, nfdDir+"/"+nfdName, a.SharePath())
	assert.Equal(t, "bonjour", f.read(a, a.LatestRevisionID))

	list, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.Equal(t, []string{nfcDir}, list.Folders, "in NFC, as the Drive names it")
	require.Len(t, list.Skipped, 1)
	assert.Equal(t, ShareSkip{Path: "twin-" + nfcName, Reason: "its name differs from twin-" + nfdName + " only by its Unicode form"}, list.Skipped[0])
	twin := f.docAt("twin-" + nfcName)
	assert.Equal(t, "nfd", f.read(twin, twin.LatestRevisionID), "the first by bytes shows")
	sub, err := ListDriveFolder(ctx, d, nfcDir)
	require.NoError(t, err)
	assert.Len(t, sub.Docs, 1)
	f.openIndex()
	f.index()
	assert.Equal(t, []string{nfcDir + "/" + nfcName}, f.paths(f.search("bonjour")))

	removeOnShare(t, fake, "twin-"+nfdName)
	changes := len(driveChanges(t))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	now := f.docAt("twin-" + nfcName)
	assert.Equal(t, twin.ID, now.ID, "the other spelling takes its row")
	assert.Equal(t, "twin-"+nfcName, now.SharePath())
	assert.Equal(t, "nfc", f.read(now, now.LatestRevisionID))
	assert.Equal(t, []string{"changed doc twin-" + nfcName}, driveChanges(t)[changes:], "not moved: its Drive path is the same")
	assert.Empty(t, DriveShareSkipped(f.shareRow()))

	// writes go to the share's spelling; new names are written in NFC, in the share's folders
	_, _, err = f.put(f.owner, nfcDir+"/"+nfcName, "salut", PutDocOptions{BaseRevisionID: a.LatestRevisionID})
	require.NoError(t, err)
	assert.Equal(t, "salut", string(fake.Data(nfdDir+"/"+nfdName)))
	n, _, err := f.put(f.owner, nfcDir+"/new.md", "n", PutDocOptions{CreateOnly: true})
	require.NoError(t, err)
	assert.Equal(t, nfdDir+"/new.md", n.SharePath(), "in the share's folder, not a second one")
	assert.Equal(t, nfcDir+"/new.md", n.Path().String())
	fake.Put(nfdDir+"/e\u0301te\u0301.md", []byte("theirs"))
	_, _, err = f.put(f.owner, nfcDir+"/\u00e9t\u00e9.md", "mine", PutDocOptions{CreateOnly: true})
	require.ErrorIs(t, err, ErrDocExists, "the share has it in another form")
	assert.Equal(t, "theirs", string(fake.Data(nfdDir+"/e\u0301te\u0301.md")))
	assert.Nil(t, fake.Data(nfdDir+"/\u00e9t\u00e9.md"))
	made, err := MakeDriveFolder(ctx, d, f.owner, nfcDir+"/Sub")
	require.NoError(t, err)
	assert.Equal(t, nfcDir+"/Sub", made)
	assert.Contains(t, fake.Names(), nfdDir+"/Sub")

	// rename by case, then a move whose record fails: settled later as the same doc
	a, err = RenameDoc(ctx, d, f.owner, a.ID, "R\u00e9sum\u00e9.md")
	require.NoError(t, err)
	assert.Equal(t, nfcDir+"/R\u00e9sum\u00e9.md", a.Path().String())
	assert.Equal(t, "salut", string(fake.Data(nfdDir+"/R\u00e9sum\u00e9.md")))
	assert.Nil(t, fake.Data(nfdDir+"/"+nfdName))
	shareRecordFails = func() error { shareRecordFails = nil; return errors.New("the database went away") }
	_, err = MoveDoc(ctx, d, f.owner, a.ID, nfcDir+"/Sub/a.md")
	require.Error(t, err)
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	moved := f.docAt(nfcDir + "/Sub/a.md")
	assert.Equal(t, a.ID, moved.ID)
	assert.Equal(t, nfdDir+"/Sub/a.md", moved.SharePath())

	// a folder move takes each file's own spelling with it, also when its record is made later from the journal
	shareRecordFails = func() error { shareRecordFails = nil; return errors.New("the database went away") }
	_, err = MoveFolder(ctx, d, f.owner, nfcDir, "Moved")
	require.Error(t, err)
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	theirs := f.docAt("Moved/\u00e9t\u00e9.md")
	assert.Equal(t, "Moved/e\u0301te\u0301.md", theirs.SharePath())
	assert.Equal(t, "theirs", f.read(theirs, theirs.LatestRevisionID))
	assert.Equal(t, "Moved/Sub/a.md", f.docAt("Moved/Sub/a.md").SharePath())

	// delete and restore into a folder spelled in NFD, then delete the folder with what its count read
	fake.Put("Vieux/Anne\u0301e/x.md", []byte("x"))
	x, err := GetDriveFile(ctx, d, "Vieux/Ann\u00e9e/x.md")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(ctx, d, f.owner, x.ID))
	assert.Nil(t, fake.Data("Vieux/Anne\u0301e/x.md"))
	_, err = RestoreFromBin(ctx, d, f.owner, x.ID, "", false)
	require.NoError(t, err)
	assert.Equal(t, "x", string(fake.Data("Vieux/Anne\u0301e/x.md")))
	assert.Equal(t, "Vieux/Anne\u0301e/x.md", f.docAt("Vieux/Ann\u00e9e/x.md").SharePath())
	_, err = MakeDriveFolder(ctx, d, f.owner, "Vieux/Ann\u00e9e/Empty")
	require.NoError(t, err)
	files, folderPrint, seen, _, err := ReadDriveFolder(ctx, d, "Vieux")
	require.NoError(t, err)
	assert.Equal(t, 1, files)
	_, kept, err := DeleteDriveFolderAt(ctx, d, f.owner, "Vieux", folderPrint, seen)
	require.NoError(t, err)
	assert.False(t, kept, "its folders were all read, in the share's spelling")
	assert.Empty(t, filterPrefix(fake.Names(), "Vieux"))
}

// TestDriveShareTwinFolders: of two folders, or two files, the Drive takes as one, only the one listings show is read
// or written, even when the other has the Drive's own spelling.
func TestDriveShareTwinFolders(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	d := RepoDrive(f.repo)
	const nfdDir, nfcDir = "Cafe\u0301", "Caf\u00e9"
	fake.Put(nfdDir+"/shown.md", []byte("shown"))
	fake.Put(nfcDir+"/hidden.md", []byte("hidden"))
	fake.Put("T/re\u0301sume\u0301.md", []byte("nfd"))
	fake.Put("T/r\u00e9sum\u00e9.md", []byte("nfc"))

	list, err := ListDriveFolder(ctx, d, nfcDir)
	require.NoError(t, err)
	require.Len(t, list.Docs, 1)
	assert.Equal(t, nfdDir+"/shown.md", list.Docs[0].SharePath(), "the folder the top's listing shows, not the one spelled as asked")
	_, _, err = f.put(f.owner, nfcDir+"/new.md", "n", PutDocOptions{CreateOnly: true})
	require.NoError(t, err)
	assert.Equal(t, "n", string(fake.Data(nfdDir+"/new.md")))
	assert.Nil(t, fake.Data(nfcDir+"/new.md"))
	_, err = GetDriveFile(ctx, d, nfcDir+"/hidden.md")
	require.ErrorIs(t, err, ErrDocNotExist)

	_, _, err = f.put(f.owner, "T/r\u00e9sum\u00e9.md", "mine", PutDocOptions{CreateOnly: true})
	require.ErrorIs(t, err, ErrDocExists)
	assert.Equal(t, "nfd", string(fake.Data("T/re\u0301sume\u0301.md")))
	assert.Equal(t, "nfc", string(fake.Data("T/r\u00e9sum\u00e9.md")), "the twin with the Drive's spelling is never written")
	assert.Equal(t, "T/re\u0301sume\u0301.md", f.docAt("T/r\u00e9sum\u00e9.md").SharePath(), "the shown one is recorded")

	// a twin sorting first appears after the Drive read the folder: a move takes the folder now shown, with its rows
	fake.Put("R\u00e9sum\u00e9s/old.md", []byte("old"))
	fake.Put("R\u00e9sum\u00e9s/Sub/deep.md", []byte("deep"))
	_, _, _, _, err = ReadDriveFolder(ctx, d, "R\u00e9sum\u00e9s")
	require.NoError(t, err)
	fake.Put("Re\u0301sume\u0301s/new.md", []byte("new"))
	fake.Put("Re\u0301sume\u0301s/Sub/other.md", []byte("other"))
	n, err := MoveFolder(ctx, d, f.owner, "R\u00e9sum\u00e9s", "Moved")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "new", string(fake.Data("Moved/new.md")))
	assert.Equal(t, "old", string(fake.Data("R\u00e9sum\u00e9s/old.md")), "the skipped twin stays as it is")
	assert.Equal(t, "deep", string(fake.Data("R\u00e9sum\u00e9s/Sub/deep.md")), "with what is under it")
	assert.Equal(t, "other", string(fake.Data("Moved/Sub/other.md")))
	assert.Nil(t, f.fileAt("R\u00e9sum\u00e9s/Sub/deep.md"))
	assert.Nil(t, f.fileAt("R\u00e9sum\u00e9s/old.md"))
	assert.NotNil(t, f.fileAt("Moved/new.md"))
}

// foldPlace answers any spelling of a path by case, as a share on Windows does.
type foldPlace struct{ *placetest.Fake }

func (p foldPlace) real(ctx context.Context, at string) string {
	spelled := ""
	for seg := range strings.SplitSeq(strings.Trim(at, "/"), "/") {
		list, _ := p.Fake.List(ctx, spelled)
		name := seg
		for _, e := range list {
			if strings.EqualFold(e.Name, seg) {
				name = e.Name
				break
			}
		}
		spelled = path.Join(spelled, name)
	}
	return spelled
}

func (p foldPlace) Stat(ctx context.Context, at string) (driveplace.Entry, error) {
	return p.Fake.Stat(ctx, p.real(ctx, at))
}

func (p foldPlace) List(ctx context.Context, dir string) ([]driveplace.Entry, error) {
	return p.Fake.List(ctx, p.real(ctx, dir))
}

func (p foldPlace) Open(ctx context.Context, at string) (driveplace.File, driveplace.Entry, error) {
	return p.Fake.Open(ctx, p.real(ctx, at))
}

func (p foldPlace) Write(ctx context.Context, at string, r io.Reader, limit int64, mode driveplace.WriteMode, expect *driveplace.Token) (driveplace.Entry, error) {
	return p.Fake.Write(ctx, p.real(ctx, at), r, limit, mode, expect)
}

func (p foldPlace) Rename(ctx context.Context, from, to string, mode driveplace.WriteMode, expect *driveplace.Token) error {
	return p.Fake.Rename(ctx, p.real(ctx, from), p.real(ctx, to), mode, expect)
}

func (p foldPlace) Remove(ctx context.Context, at string, expect *driveplace.Token) error {
	return p.Fake.Remove(ctx, p.real(ctx, at), expect)
}

func (p foldPlace) RemoveDir(ctx context.Context, at string) error {
	return p.Fake.RemoveDir(ctx, p.real(ctx, at))
}

// TestDriveShareFolderRespelled: on a share that ignores case, a folder renamed by case there is the same folder, so
// its move takes the rows under it before a listing of their own folders respelled them.
func TestDriveShareFolderRespelled(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, _ := f.onShare()
	t.Cleanup(test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) {
		return foldPlace{fake}, nil
	}))
	d := RepoDrive(f.repo)
	fake.Put("docs/sub/x.md", []byte("x"))
	_, _, _, _, err := ReadDriveFolder(ctx, d, "docs")
	require.NoError(t, err)
	e, err := fake.Stat(ctx, "docs")
	require.NoError(t, err)
	require.NoError(t, fake.Rename(ctx, "docs", "Docs", driveplace.CreateOnly, &e.Token))
	_, err = ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	require.Equal(t, "docs/sub/x.md", f.fileAt("Docs/sub/x.md").SharePath(), "not listed again yet")
	n, err := MoveFolder(ctx, d, f.owner, "Docs", "Moved")
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Equal(t, "x", string(fake.Data("Moved/sub/x.md")))
	assert.Equal(t, "Moved/sub/x.md", f.fileAt("Moved/sub/x.md").SharePath())
}

// noIDPlace is a share that gives no file IDs.
type noIDPlace struct{ *placetest.Fake }

func (p noIDPlace) Stat(ctx context.Context, at string) (driveplace.Entry, error) {
	e, err := p.Fake.Stat(ctx, at)
	e.Token.FileID = ""
	return e, err
}

// TestDriveShareTwinUnsure: when the share can't say whether a row's folder is the one now shown or a twin of it (a
// Stat fails, or it gives no file IDs), a folder's delete or move refuses and touches neither.
func TestDriveShareTwinUnsure(t *testing.T) {
	for _, noIDs := range []bool{false, true} {
		f := newDocsFixture(t)
		ctx := f.ctx
		fake, _ := f.onShare()
		if noIDs {
			defer test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) {
				return noIDPlace{fake}, nil
			})()
		}
		d := RepoDrive(f.repo)
		fake.Put("Caf\u00e9/old.md", []byte("old"))
		_, err := ListDriveFolder(ctx, d, "Caf\u00e9")
		require.NoError(t, err)
		fake.Put("Cafe\u0301/new.md", []byte("new"))
		if !noIDs {
			fake.Fail(placetest.OpStat, driveplace.ErrUnreachable, 1000)
		}
		_, _, err = DeleteDriveFolder(ctx, d, f.owner, "Caf\u00e9")
		require.Error(t, err)
		shareDown.Clear()
		_, err = MoveFolder(ctx, d, f.owner, "Caf\u00e9", "Moved")
		require.Error(t, err)
		assert.Equal(t, "old", string(fake.Data("Caf\u00e9/old.md")))
		assert.Equal(t, "new", string(fake.Data("Cafe\u0301/new.md")))
		assert.NotContains(t, fake.Names(), "Moved")
	}
}
