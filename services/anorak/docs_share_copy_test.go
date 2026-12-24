// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/test"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// connectWithFiles tests and connects the fixture repo's Drive to dir as a site admin, keeping or deleting its files
// here afterwards, and answers the storage row in copying_to.
func (f *docsFixture) connectWithFiles(dir string, deleteBackup bool) *anorak_model.DriveStorage {
	f.t.Cleanup(test.MockVariableValue(&driveProtectedPaths, func() []string { return []string{"/etc"} }))
	f.t.Cleanup(test.MockVariableValue(&driveCopyWaits, []time.Duration{0}))
	admin := unittest.AssertExistsAndLoadBean(f.t, &user_model.User{ID: 1})
	in := DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: dir, DeleteBackup: deleteBackup}
	_, err := TestDriveStorage(f.ctx, admin, RepoDrive(f.repo), in)
	require.NoError(f.t, err)
	v, err := ConnectDriveStorage(f.ctx, admin, RepoDrive(f.repo), in)
	require.NoError(f.t, err)
	require.NotNil(f.t, v.Copy)
	row := f.shareRow()
	require.Equal(f.t, anorak_model.DriveStorageCopyingTo, row.State)
	return row
}

// TestDriveCopyToShare: a Drive with files connects to a real folder. The test names the clashes (one on the
// "(from Anorak)" name too), the share's own files stay byte for byte, the Drive reads from this server and refuses
// writes meanwhile, Deleted files move as rows, the cutover brings in what was on the share, and the backup kept here
// is deleted later, Deleted files' versions aside.
func TestDriveCopyToShare(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveStorage), new(anorak_model.DriveCopy)))
	share := t.TempDir()
	write := func(p, s string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(share, p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(share, p), []byte(s), 0o644))
	}
	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(share, p))
		require.NoError(t, err)
		return string(b)
	}
	write("budget.xlsx", "theirs")
	write("budget (from Anorak).xlsx", "theirs too")
	write("Guides/old.md", "old")
	write("Re\u0301sume\u0301s/cv.md", "cv") // as macOS writes it, in NFD
	d := RepoDrive(f.repo)
	_, _, err := f.put(f.owner, "budget.xlsx", "ours")
	require.NoError(t, err)
	_, _, err = f.put(f.owner, "R\u00e9sum\u00e9s/mine.md", "mine")
	require.NoError(t, err)
	_, first, err := f.put(f.owner, "guides/a.md", "a1")
	require.NoError(t, err)
	a, _, err := f.put(f.owner, "guides/a.md", "a2")
	require.NoError(t, err)
	gone, _, err := f.put(f.owner, "gone.txt", "gone")
	require.NoError(t, err)
	require.NoError(t, DeleteDoc(ctx, d, f.owner, gone.ID))

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	defer test.MockVariableValue(&driveProtectedPaths, func() []string { return []string{"/etc"} })()
	r, err := TestDriveStorage(ctx, admin, d, DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: share})
	require.NoError(t, err)
	assert.Equal(t, []DriveClash{{Name: "budget.xlsx", As: "budget (from Anorak 2).xlsx"}}, r.Clashes, "the dry run")
	assert.Equal(t, 1, r.ClashCount)

	row := f.connectWithFiles(share, false)
	assert.EqualValues(t, 4, row.CopyTotal, "Deleted files count too")
	_, _, err = f.put(f.owner, "new.txt", "n")
	require.ErrorIs(t, err, ErrDriveShareCopying)
	list, err := ListDriveFolder(ctx, d, "")
	require.NoError(t, err)
	assert.False(t, list.Share, "read from this server until the cutover")
	assert.Equal(t, "a2", f.read(a, a.LatestRevisionID))
	assert.Equal(t, "theirs", read("budget.xlsx"))

	require.NoError(t, runDriveCopy(ctx, row.ID))
	row = f.shareRow()
	assert.Equal(t, anorak_model.DriveStorageOK, row.State)
	assert.Empty(t, row.CopyDirection)
	n, err := db.GetEngine(ctx).Count(new(anorak_model.DriveCopy))
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Equal(t, "theirs", read("budget.xlsx"), "never replaced")
	assert.Equal(t, "theirs too", read("budget (from Anorak).xlsx"))
	assert.Equal(t, "ours", read("budget (from Anorak 2).xlsx"))
	assert.Equal(t, "a2", read("Guides/a.md"), "into the share's own spelling of the folder")
	assert.Equal(t, "mine", read("Re\u0301sume\u0301s/mine.md"), "in any Unicode form")
	assert.NoDirExists(t, filepath.Join(share, "R\u00e9sum\u00e9s"))
	assert.NoFileExists(t, filepath.Join(share, "gone.txt"), "a Deleted file moves as a row")
	assert.ElementsMatch(t, []string{
		"budget.xlsx", "budget (from Anorak).xlsx", "budget (from Anorak 2).xlsx", "Guides/a.md", "Guides/old.md",
		"R\u00e9sum\u00e9s/cv.md", "R\u00e9sum\u00e9s/mine.md",
	}, f.drivePaths(docs.KindDoc))
	assert.Equal(t, []string{"gone.txt"}, f.drivePaths(docs.KindBin))

	v, err := GetDriveStorage(ctx, admin, d)
	require.NoError(t, err)
	require.NotNil(t, v.Backup, "kept as a backup")
	assert.EqualValues(t, 3, v.Backup.Files)
	kept, err := anorak_model.GetDocRevision(ctx, a.ID, first.ID)
	require.NoError(t, err)
	assert.True(t, kept.Stored(), "history intact")

	_, err = DeleteDriveBackup(ctx, admin, d)
	require.NoError(t, err)
	v, err = GetDriveStorage(ctx, admin, d)
	require.NoError(t, err)
	assert.Nil(t, v.Backup)
	kept, err = anorak_model.GetDocRevision(ctx, a.ID, first.ID)
	require.NoError(t, err)
	assert.False(t, kept.Stored(), "its bytes are gone, History still lists it")
	bin, err := anorak_model.GetDocRevision(ctx, gone.ID, gone.LatestRevisionID)
	require.NoError(t, err)
	assert.True(t, bin.Stored(), "Deleted files keep their versions")
	assert.Equal(t, "theirs", read("budget.xlsx"))
}

// TestDriveCopyStopped: a file that keeps failing stops the copy once the rest are done, a file written before a crash
// counts as copied, Try again finishes only what failed, and Cancel leaves the Drive on this server with the files
// already written left on the share.
func TestDriveCopyStopped(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		f := newDocsFixture(t)
		ctx := f.ctx
		require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveStorage), new(anorak_model.DriveCopy)))
		fake := placetest.New()
		defer MockSharePlace(fake)()
		defer MockDriveStorageTest(fake)()
		for _, p := range []string{"a.txt", "b.txt", "c.txt"} {
			_, _, err := f.put(f.owner, p, p[:1])
			require.NoError(t, err)
		}
		row := f.connectWithFiles(t.TempDir(), false)
		_, err := db.GetEngine(ctx).Where("storage_id = ? AND source_path = ?", row.ID, "b.txt").Cols("target_path").
			Update(&anorak_model.DriveCopy{TargetPath: "b.txt"})
		require.NoError(t, err)
		fake.Put("b.txt", []byte("b")) // written just before a restart

		fake.Fail(placetest.OpWrite, driveplace.NewError(driveplace.ErrOther, "the disk said no"), 3)
		require.NoError(t, runDriveCopy(ctx, row.ID))
		admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
		v, err := GetDriveStorage(ctx, admin, RepoDrive(f.repo))
		require.NoError(t, err)
		require.NotNil(t, v.Copy)
		assert.True(t, v.Copy.Stopped)
		assert.EqualValues(t, 1, v.Copy.Failed)
		assert.NotEmpty(t, v.Copy.Reason)
		assert.Equal(t, []string{"b.txt", "c.txt"}, fake.Names(), "no second copy of b.txt")

		if cancel {
			left, err := CancelDriveCopy(ctx, admin, RepoDrive(f.repo))
			require.NoError(t, err)
			assert.EqualValues(t, 2, left)
			gone, err := anorak_model.GetDriveStorage(ctx, anorak_model.RepoDocScope(1))
			require.NoError(t, err)
			assert.Nil(t, gone, "on this server, as before")
			assert.Equal(t, []string{"b.txt", "c.txt"}, fake.Names(), "left on the share")
			_, _, err = f.put(f.owner, "d.txt", "d")
			require.NoError(t, err, "writable again")
			continue
		}
		_, err = RetryDriveCopy(ctx, admin, RepoDrive(f.repo))
		require.NoError(t, err)
		require.NoError(t, runDriveCopy(ctx, row.ID))
		assert.Equal(t, anorak_model.DriveStorageOK, f.shareRow().State)
		assert.Equal(t, []string{"a.txt", "b.txt", "c.txt"}, fake.Names())
		assert.Equal(t, []string{"a.txt", "b.txt", "c.txt"}, f.drivePaths(docs.KindDoc))
	}
}

// TestDriveCopyDeleteChosen: with delete chosen, the files here stay until the cutover, then their bytes and earlier
// versions go, History keeping the entries.
func TestDriveCopyDeleteChosen(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveStorage), new(anorak_model.DriveCopy)))
	fake := placetest.New()
	defer MockSharePlace(fake)()
	defer MockDriveStorageTest(fake)()
	_, first, err := f.put(f.owner, "a.txt", "a1")
	require.NoError(t, err)
	a, _, err := f.put(f.owner, "a.txt", "a2")
	require.NoError(t, err)
	stored := f.blobs()
	require.Len(t, stored, 2)

	row := f.connectWithFiles(t.TempDir(), true)
	assert.Equal(t, stored, f.blobs(), "nothing goes before every file is on the share")
	require.NoError(t, runDriveCopy(ctx, row.ID))
	assert.Equal(t, anorak_model.DriveStorageOK, f.shareRow().State)
	assert.Equal(t, []byte("a2"), fake.Data("a.txt"))
	assert.Empty(t, f.blobs(), "deleted after the cutover")
	assert.Zero(t, f.shareRow().BackupRevID)
	for _, id := range []int64{first.ID, a.LatestRevisionID} {
		rev, err := anorak_model.GetDocRevision(ctx, a.ID, id)
		require.NoError(t, err)
		assert.False(t, rev.Stored(), "listed in History without its bytes")
	}
}

// TestDriveCopyBackCancel: a copy back that stops keeps the Drive on the share; Cancel removes the bytes it staged
// here and leaves the share as it is. A share that can't be opened stops the copy with a reason too.
func TestDriveCopyBackCancel(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	fake, row := f.onShare()
	defer test.MockVariableValue(&driveCopyWaits, []time.Duration{0})()
	fake.Put("a.txt", []byte("a"))
	fake.Put("b.txt", []byte("b"))
	_, err := ListDriveFolder(ctx, RepoDrive(f.repo), "")
	require.NoError(t, err)
	before := f.blobs()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})

	_, err = DisconnectDriveStorage(ctx, admin, RepoDrive(f.repo))
	require.NoError(t, err)
	fake.Fail(placetest.OpOpen, driveplace.NewError(driveplace.ErrOther, "the disk said no"), 3)
	require.NoError(t, runDriveCopy(ctx, row.ID))
	assert.Equal(t, anorak_model.DriveStorageCopyStopped, f.shareRow().State)
	assert.Len(t, f.blobs(), len(before)+1, "b.txt staged here")
	_, err = CancelDriveCopy(ctx, admin, RepoDrive(f.repo))
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DriveStorageOK, f.shareRow().State, "still on the share")
	assert.Equal(t, before, f.blobs(), "the staged bytes went")
	assert.Equal(t, []string{"a.txt", "b.txt"}, fake.Names())

	_, err = DisconnectDriveStorage(ctx, admin, RepoDrive(f.repo))
	require.NoError(t, err)
	defer test.MockVariableValue(&openSharePlace, func(context.Context, *anorak_model.DriveStorage) (driveplace.Place, error) {
		return nil, driveplace.NewError(driveplace.ErrUnreachable, "no route to host")
	})()
	require.NoError(t, runDriveCopy(ctx, row.ID))
	stopped := f.shareRow()
	assert.Equal(t, anorak_model.DriveStorageCopyStopped, stopped.State)
	assert.NotEmpty(t, stopped.LastError)
}
