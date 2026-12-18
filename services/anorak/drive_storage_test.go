// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/json"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/setting/config"
	"gitea.dev/modules/test"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDriveStorageRules: who may connect each kind, the site switches, the test pass binding (person, Drive, row
// version, settings, password, 10 minutes, one use), empty Drives only, the password never shown, and the row
// following its repo or person.
func TestDriveStorageRules(t *testing.T) {
	f := newDocsFixture(t)
	ctx := f.ctx
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveStorage)))
	dir := t.TempDir()
	share, other, data := filepath.Join(dir, "share"), filepath.Join(dir, "other"), filepath.Join(dir, "data")
	for _, d := range []string{share, other, data} {
		require.NoError(t, os.Mkdir(d, 0o755))
	}
	defer test.MockVariableValue(&driveProtectedPaths, func() []string { return []string{"/etc", data} })()

	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	otherAdmin := *admin
	otherAdmin.ID = 40
	owner, writer := f.owner.Doer, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 40})
	repoDrive, mine := RepoDrive(f.repo), PersonalDrive(owner)
	folder := DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: share}

	can := func(doer *user_model.User, d Drive, kind string) bool {
		ok, err := CanManageDriveStorage(ctx, doer, d, kind)
		require.NoError(t, err)
		return ok
	}
	assert.True(t, can(owner, repoDrive, anorak_model.DriveStorageSMB), "the repo's admin")
	assert.False(t, can(owner, repoDrive, anorak_model.DriveStorageFolder), "a folder is for site admins")
	assert.False(t, can(writer, repoDrive, anorak_model.DriveStorageSMB), "writing isn't enough")
	assert.True(t, can(admin, repoDrive, anorak_model.DriveStorageFolder))
	assert.True(t, can(owner, mine, anorak_model.DriveStorageSMB), "your own Drive")
	assert.False(t, can(writer, mine, anorak_model.DriveStorageSMB), "someone else's own Drive")
	assert.False(t, can(nil, repoDrive, anorak_model.DriveStorageSMB))

	_, err := TestDriveStorage(ctx, owner, repoDrive, folder)
	assert.ErrorIs(t, err, util.ErrPermissionDenied)
	_, err = TestDriveStorage(ctx, admin, repoDrive, DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: data})
	assert.ErrorIs(t, err, util.ErrInvalidArgument, "a protected folder")
	_, err = TestDriveStorage(ctx, admin, repoDrive, DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: share + "/../data"})
	assert.ErrorIs(t, err, util.ErrInvalidArgument)
	_, err = TestDriveStorage(ctx, admin, repoDrive, DriveStorageInput{Kind: "s3", Address: "x"})
	assert.ErrorIs(t, err, util.ErrInvalidArgument)

	_, err = ConnectDriveStorage(ctx, admin, repoDrive, folder)
	assert.ErrorIs(t, err, errDriveNoTestPass, "no test")
	r, err := TestDriveStorage(ctx, admin, repoDrive, folder)
	require.NoError(t, err)
	require.NoError(t, r.Err)
	assert.True(t, r.Reached && r.CanWrite)
	_, err = ConnectDriveStorage(ctx, &otherAdmin, repoDrive, folder)
	assert.ErrorIs(t, err, errDriveNoTestPass, "another person's test")
	_, err = ConnectDriveStorage(ctx, admin, repoDrive, DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: other})
	assert.ErrorIs(t, err, errDriveNoTestPass, "other settings")
	func() {
		defer test.MockVariableValue(&driveTestPassNow, func() time.Time { return time.Now().Add(11 * time.Minute) })()
		_, err = ConnectDriveStorage(ctx, admin, repoDrive, folder)
		assert.ErrorIs(t, err, errDriveNoTestPass, "expired")
	}()

	v, err := ConnectDriveStorage(ctx, admin, repoDrive, folder)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.DriveStorageFolder, v.Kind)
	assert.Equal(t, share, v.Address)
	assert.Equal(t, anorak_model.DriveStorageOK, v.State)
	_, err = ConnectDriveStorage(ctx, admin, repoDrive, folder)
	assert.ErrorIs(t, err, errDriveNoTestPass, "a pass connects once")
	_, err = TestDriveStorage(ctx, admin, repoDrive, DriveStorageInput{Kind: anorak_model.DriveStorageFolder, Address: other})
	assert.ErrorIs(t, err, errDriveOtherShare)
	read, err := GetDriveStorage(ctx, owner, repoDrive)
	require.NoError(t, err)
	assert.False(t, read.CanManage, "set by a site admin")
	_, err = DisconnectDriveStorage(ctx, owner, repoDrive)
	assert.ErrorIs(t, err, util.ErrPermissionDenied)

	connectedRow, err := anorak_model.GetDriveStorage(ctx, repoDrive.Scope())
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(connectedRow.ID).Delete(new(anorak_model.DriveStorage))
	require.NoError(t, err)
	require.NoError(t, anorak_model.InsertDriveStorage(ctx, connectedRow))
	require.NoError(t, anorak_model.DeleteDocRowsByRepo(ctx, f.repo.ID), "the row goes with its repo")
	gone, err := anorak_model.GetDriveStorage(ctx, repoDrive.Scope())
	require.NoError(t, err)
	assert.Nil(t, gone)

	_, _, err = f.put(f.owner, "b.txt", "b")
	require.NoError(t, err)
	_, err = TestDriveStorage(ctx, admin, repoDrive, folder)
	require.NoError(t, err)
	v, err = ConnectDriveStorage(ctx, admin, repoDrive, folder)
	require.NoError(t, err)
	require.NotNil(t, v.Copy, "a Drive with files is copied onto the share")
	assert.Equal(t, int64(1), v.Copy.Total)
	_, err = ConnectDriveStorage(ctx, admin, repoDrive, folder)
	assert.ErrorIs(t, err, errDriveCopyBusy)
	_, err = DisconnectDriveStorage(ctx, admin, repoDrive)
	assert.ErrorIs(t, err, errDriveCopyBusy)
	require.NoError(t, anorak_model.DeleteDocRowsByRepo(ctx, f.repo.ID))
	left, err := db.GetEngine(ctx).Count(new(anorak_model.DriveCopy))
	require.NoError(t, err)
	assert.Zero(t, left, "the copy's rows go with the repo")

	off := map[string]string{setting.Config().AnorakDrive.SharesFolder.DynKey(): "false", setting.Config().AnorakDrive.SharesSMB.DynKey(): "false"}
	require.NoError(t, system_model.SetSettings(ctx, off))
	config.GetDynGetter().InvalidateCache()
	_, err = TestDriveStorage(ctx, admin, repoDrive, folder)
	assert.ErrorIs(t, err, errDriveFolderOff)
	_, err = TestDriveStorage(ctx, owner, mine, DriveStorageInput{Kind: anorak_model.DriveStorageSMB, Address: `\\nas\docs`})
	assert.ErrorIs(t, err, errDriveSMBOff)

	encrypted, err := secret_module.EncryptSecret(setting.SecretKey, "saved-pass")
	require.NoError(t, err)
	row := &anorak_model.DriveStorage{
		OwnerID: owner.ID, RepoID: f.repo.ID, Kind: anorak_model.DriveStorageSMB, Address: "smb://nas/docs", SubFolder: "team",
		UserName: "anorak", PasswordEncrypted: encrypted, Version: 1, State: anorak_model.DriveStorageLoginRefused, LastError: "the share refused the login: details",
	}
	require.NoError(t, anorak_model.InsertDriveStorage(ctx, row))
	edit, saved, err := prepareDriveTarget(ctx, owner, repoDrive, DriveStorageInput{Kind: anorak_model.DriveStorageSMB, Address: `\\nas\docs\team`, UserName: "anorak2"})
	require.NoError(t, err, "a login edit works with the switch off")
	assert.Equal(t, "saved-pass", edit.password, "an empty password keeps the saved one")
	retyped, renamed := edit, edit
	retyped.password, renamed.user = "new-pass", "anorak3"
	putPass := func(d Drive, row *anorak_model.DriveStorage) {
		require.NoError(t, cache.GetCache().Put(driveTestPassKey(owner, d)+":"+driveTestPassMAC(owner, repoDrive, row, edit), strconv.FormatInt(time.Now().Unix(), 10), 600))
	}
	putPass(repoDrive, saved)
	assert.True(t, hasDriveTestPass(owner, repoDrive, saved, edit))
	assert.False(t, hasDriveTestPass(owner, repoDrive, saved, retyped), "another password")
	assert.False(t, hasDriveTestPass(owner, repoDrive, saved, renamed), "another user name with the kept password")
	require.NoError(t, cache.GetCache().Put(driveTestPassSlot(owner, repoDrive, saved, retyped), strconv.FormatInt(time.Now().Unix(), 10), 600))
	assert.True(t, hasDriveTestPass(owner, repoDrive, saved, edit), "a slower test of other values finishing later leaves this pass")
	bumped := *saved
	bumped.Version++
	assert.False(t, hasDriveTestPass(owner, repoDrive, &bumped, edit), "a login saved since the test")
	putPass(mine, saved)
	assert.False(t, hasDriveTestPass(owner, mine, saved, edit), "a pass for another Drive")

	asOwner, err := GetDriveStorage(ctx, owner, repoDrive)
	require.NoError(t, err)
	asWriter, err := GetDriveStorage(ctx, writer, repoDrive)
	require.NoError(t, err)
	assert.Equal(t, "anorak", asOwner.UserName)
	assert.Equal(t, "the share refused the login: details", asOwner.Message)
	assert.Empty(t, asWriter.UserName, "readers get no login")
	assert.Equal(t, "The share refused the login.", asWriter.Message)
	assert.Equal(t, "login", asWriter.Reason)
	for _, view := range []*DriveStorageView{asOwner, asWriter} {
		b, err := json.Marshal(view)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "saved-pass")
		assert.NotContains(t, string(b), encrypted)
	}

	require.NoError(t, anorak_model.MoveDocRowsToOwner(ctx, f.repo.ID, 3))
	moved, err := anorak_model.GetDriveStorage(ctx, repoDrive.Scope())
	require.NoError(t, err)
	assert.EqualValues(t, 3, moved.OwnerID, "a transfer moves the row")
	require.NoError(t, system_model.SetSettings(ctx, map[string]string{setting.Config().AnorakDrive.SharesFolder.DynKey(): "true", setting.Config().AnorakDrive.SharesSMB.DynKey(): "true"}))
	config.GetDynGetter().InvalidateCache()
	require.NoError(t, anorak_model.DeleteDocRowsByRepo(ctx, f.repo.ID))

	require.NoError(t, anorak_model.InsertDriveStorage(ctx, &anorak_model.DriveStorage{
		OwnerID: owner.ID, Kind: anorak_model.DriveStorageSMB, Address: "smb://nas/me", Version: 1, State: anorak_model.DriveStorageOK,
	}))
	require.NoError(t, anorak_model.DeleteDocRowsByOwner(ctx, owner.ID), "the row goes with its person")
	gone, err = anorak_model.GetDriveStorage(ctx, mine.Scope())
	require.NoError(t, err)
	assert.Nil(t, gone)
}

func TestShareReason(t *testing.T) {
	for detail, want := range map[string]string{
		"couldn't list: dial tcp 10.0.0.9:445: i/o timeout":                      "timeout",
		"the share didn't answer in time (list)":                                 "timeout",
		"couldn't list: dial tcp 10.0.0.9:445: connect: connection refused":      "refused",
		"couldn't list: dial tcp: lookup nas.lan: no such host":                  "no_host",
		"this address isn't allowed: add its IP to [security] ALLOWED_HOST_LIST": "not_allowed",
		"the share's connection is closed":                                       "down",
	} {
		assert.Equal(t, want, ShareReason(driveplace.NewError(driveplace.ErrUnreachable, detail)), detail)
	}
	assert.Equal(t, "timeout", ShareReason(&ShareError{Err: driveplace.NewError(driveplace.ErrUnreachable, "dial tcp 10.0.0.9:445: i/o timeout")}), "a listing's error")
	assert.Equal(t, "login", ShareReason(driveplace.NewError(driveplace.ErrLoginRefused, "the share refused the login: STATUS_LOGON_FAILURE")))
	assert.Equal(t, "error", ShareReason(driveplace.NewError(driveplace.ErrOther, "There is no folder at /srv/private on the server.")))
}
