// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/setting/config"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAnorakDriveStorageWeb: who sees the Storage button and which choices, the form's routes refusing who may not
// use them, a site admin connecting an empty Drive to a folder on the server through them, the Drive tab on the share
// (where-line, tags, "on the share", skipped items, history), its banners and switching back.
func TestAnorakDriveStorageWeb(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.DriveStorage)))
	admin, owner, reader := loginUser(t, "user1"), loginUser(t, "user2"), loginUser(t, "user4")
	drive := "/user2/repo1/drive"
	page := func(s *TestSession, p string) *HTMLDoc {
		return NewHTMLParser(t, s.MakeRequest(t, NewRequest(t, "GET", p), http.StatusOK).Body)
	}
	post := func(s *TestSession, p string, values map[string]string, status int) map[string]any {
		resp := s.MakeRequest(t, NewRequestWithValues(t, "POST", p, values), status)
		if status == http.StatusNotFound {
			return nil
		}
		return DecodeJSON(t, resp, map[string]any{})
	}
	setSwitch := func(key, value string) {
		require.NoError(t, system_model.SetSettings(ctx, map[string]string{key: value}))
		config.GetDynGetter().InvalidateCache()
	}

	assert.Zero(t, page(reader, drive).Find(`[data-modal="#docs-storage-modal"]`).Length(), "readers get no Storage button")
	doc := page(owner, drive)
	assert.Equal(t, 1, doc.Find(`[data-modal="#docs-storage-modal"]`).Length())
	assert.True(t, doc.Find(`input[name="docs-storage-kind"][value="folder"]`).Is("[disabled]"), "a folder on the server is for site admins")
	assert.False(t, doc.Find(`input[name="docs-storage-kind"][value="smb"]`).Is("[disabled]"))
	assert.True(t, doc.Find(".docs-storage-connect").Is("[disabled]"), "no Connect before a test passes")
	setSwitch(setting.Config().AnorakDrive.SharesSMB.DynKey(), "false")
	doc = page(owner, drive)
	assert.True(t, doc.Find(`input[name="docs-storage-kind"][value="smb"]`).Is("[disabled]"))
	assert.Contains(t, doc.Find("#docs-storage-modal").Text(), "Your site admin turned off Drives on shares.")
	setSwitch(setting.Config().AnorakDrive.SharesSMB.DynKey(), "true")

	dir := t.TempDir()
	folder := map[string]string{"kind": "folder", "address": dir}
	assert.Contains(t, post(reader, drive+"/-/storage/test", folder, http.StatusBadRequest)["errorMessage"], "Set by a site admin")
	assert.Contains(t, post(owner, drive+"/-/storage/connect", folder, http.StatusBadRequest)["errorMessage"], "Set by a site admin")
	post(reader, "/user2/repo2/drive/-/storage/check", nil, http.StatusNotFound) // a Drive the person can't read
	assert.Contains(t, post(admin, drive+"/-/storage/connect", folder, http.StatusBadRequest)["errorMessage"], "Test the connection first")
	tested := post(admin, drive+"/-/storage/test", folder, http.StatusOK)
	assert.Equal(t, true, tested["ok"])
	assert.Contains(t, tested["text"], dir)
	assert.Contains(t, tested["text"], "can write")
	assert.Equal(t, drive, post(admin, drive+"/-/storage/connect", folder, http.StatusOK)["redirect"])

	require.NoError(t, os.WriteFile(filepath.Join(dir, "added.md"), []byte("from another computer"), 0o644))
	require.NoError(t, os.Symlink("added.md", filepath.Join(dir, "link.md")))
	asAdmin := page(admin, drive)
	assert.Contains(t, asAdmin.Find(".docs-where").Text(), dir, "site admins see the folder")
	doc = page(owner, drive)
	assert.Contains(t, doc.Find(".docs-where").Text(), "On a folder on the server")
	assert.Contains(t, doc.Find(".docs-where").Text(), "reached just now")
	assert.NotContains(t, doc.Find("body").Text(), dir, "a folder's path is for site admins only")
	row := doc.Find(".docs-row").FilterFunction(func(_ int, s *goquery.Selection) bool { return s.Find(`a[href$="/added.md"]`).Length() > 0 })
	assert.Contains(t, row.Find(".docs-share-tag").Text(), "added on the share")
	assert.Contains(t, row.Find(".docs-by .docs-on-share").Text(), "on the share")
	assert.Contains(t, doc.Find(".docs-share-foot").Text(), "Space is the share's own")
	assert.Contains(t, doc.Find(".docs-share-foot").Text(), "1 item on the share isn't shown")
	assert.Contains(t, doc.Find("#docs-skipped-modal").Text(), "link.md")
	assert.Contains(t, doc.Find("#docs-storage-modal").Text(), "Set by a site admin.")
	assert.Zero(t, doc.Find("#docs-storage-modal .docs-storage-connect").Length(), "no form for a repository admin")

	require.NoError(t, os.WriteFile(filepath.Join(dir, "added.md"), []byte("changed from another computer"), 0o644))
	assert.Contains(t, page(reader, drive).Find(".docs-share-tag").Text(), "changed on the share")
	assert.Contains(t, page(reader, drive+"/added.md?history").Find(".docs-history").Text(), "Changed on the share")

	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	storage, err := anorak_model.GetDriveStorage(ctx, anorak_service.RepoDrive(repo).Scope())
	require.NoError(t, err)
	encrypted, err := secret.EncryptSecret(setting.SecretKey, "hunter2-secret")
	require.NoError(t, err)
	storage.Kind, storage.Address, storage.UserName, storage.PasswordEncrypted = anorak_model.DriveStorageSMB, "smb://nas.lan/team-docs", "anorak-webapp", encrypted
	_, err = db.GetEngine(ctx).ID(storage.ID).Cols("kind", "address", "user_name", "password_encrypted").Update(storage)
	require.NoError(t, err)
	fake := placetest.New()
	fake.Fail(placetest.OpList, driveplace.NewError(driveplace.ErrLoginRefused, "the share refused the login: STATUS_LOGON_FAILURE at /srv/private"), 100)
	undoFake := anorak_service.MockSharePlace(fake)
	defer undoFake()
	doc = page(owner, drive)
	banner := doc.Find(".docs-share-banner").Text()
	assert.Contains(t, banner, "Can't reach smb://nas.lan/team-docs")
	assert.Contains(t, banner, "the share refused the login · tried just now")
	assert.Zero(t, doc.Find(".docs-foot").Length(), "no footer while the share is down")
	assert.Equal(t, 1, doc.Find(`.docs-share-banner [data-storage-focus="login"]`).Length(), "managers get Update login")
	assert.True(t, doc.Find(".docs-actions .docs-upload-button").Length() == 0 && doc.Find(".docs-actions button[disabled]").Length() == 3, "nothing can be written meanwhile")
	assert.Contains(t, doc.Find(".docs-share-empty").Text(), "No files to show while the share is unreachable.")
	assert.True(t, doc.Find("#docs-storage-address").Is("[readonly]"), "only the login of a connected share changes")
	assert.Equal(t, "anorak-webapp", doc.Find("#docs-storage-user").AttrOr("value", ""))
	asReader := page(reader, drive)
	assert.Contains(t, asReader.Find(".docs-share-banner").Text(), "Try again")
	for _, d := range []*HTMLDoc{doc, asReader} {
		html, _ := d.doc.Html()
		assert.NotContains(t, html, "hunter2-secret")
		assert.NotContains(t, html, encrypted)
	}
	readerHTML, _ := asReader.doc.Html()
	assert.NotContains(t, readerHTML, "STATUS_LOGON_FAILURE", "the share's detail is for those who can change the storage")
	assert.NotContains(t, readerHTML, "/srv/private")
	assert.Contains(t, page(reader, drive+"/-/search?q=changed").Find(".docs-textnote").Text(), "as of the last check")

	undoFake()
	storage.Kind, storage.Address, storage.UserName, storage.PasswordEncrypted = anorak_model.DriveStorageFolder, dir, "", ""
	_, err = db.GetEngine(ctx).ID(storage.ID).Cols("kind", "address", "user_name", "password_encrypted").Update(storage)
	require.NoError(t, err)
	scope := anorak_service.RepoDrive(repo).Scope()
	settled := func(state string) {
		require.Eventually(t, func() bool {
			row, err := anorak_model.GetDriveStorage(ctx, scope)
			return err == nil && (row == nil && state == "" || row != nil && row.State == state)
		}, 10*time.Second, 20*time.Millisecond, "the copy runs in the background")
	}

	doc = page(admin, drive)
	assert.Contains(t, doc.Find(`.docs-storage-fields[data-kind="server"]`).Text(), "copied into Anorak, and the Drive is read-only until the copy is done")
	assert.Equal(t, drive, post(admin, drive+"/-/storage/disconnect", nil, http.StatusOK)["redirect"])
	settled("")
	assert.FileExists(t, filepath.Join(dir, "added.md"), "the share is left as it is")
	assert.Contains(t, page(owner, drive).Find(".docs-table").Text(), "added.md", "back on this server")

	files, bin, err := anorak_model.CountDriveFiles(ctx, scope)
	require.NoError(t, err)
	copied := strconv.FormatInt(files+bin, 10)
	doc = page(admin, drive)
	assert.Contains(t, doc.Find(".docs-storage-has-files").Text(), "This Drive already has "+copied+" file")
	assert.Equal(t, "Connect and copy "+copied+util.Iif(files+bin == 1, " file", " files"), strings.TrimSpace(doc.Find(".docs-storage-connect").Text()))
	assert.True(t, doc.Find(`input[name="after_copy"][value="keep"]`).Is("[checked]"), "keep is the default")
	tested = post(admin, drive+"/-/storage/test", folder, http.StatusOK)
	assert.Contains(t, tested["clashes"], "added (from Anorak).md", "the dry run names the clash")
	folder["after_copy"] = "delete"
	assert.Equal(t, drive, post(admin, drive+"/-/storage/connect", folder, http.StatusOK)["redirect"])
	settled(anorak_model.DriveStorageOK)
	got, err := os.ReadFile(filepath.Join(dir, "added (from Anorak).md"))
	require.NoError(t, err)
	assert.Equal(t, "changed from another computer", string(got))
	assert.Nil(t, func() *anorak_model.DriveBackup {
		v, err := anorak_service.GetDriveStorage(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1}), anorak_service.RepoDrive(repo))
		require.NoError(t, err)
		return v.Backup
	}(), "deleted once every file was on the share")

	storage, err = anorak_model.GetDriveStorage(ctx, scope)
	require.NoError(t, err)
	storage.State, storage.CopyDirection, storage.CopyTotal, storage.CopyDone, storage.CopyStartedBy = anorak_model.DriveStorageCopyingTo, anorak_model.DriveCopyToShare, 12, 7, 1
	storage.CopyStartedUnix = timeutil.TimeStampNow()
	_, err = db.GetEngine(ctx).ID(storage.ID).Cols("state", "copy_direction", "copy_total", "copy_done", "copy_started_by", "copy_started_unix").Update(storage)
	require.NoError(t, err)
	doc = page(reader, drive)
	banner = doc.Find(".docs-copy-banner").Text()
	assert.Contains(t, banner, "Copying files onto the folder on the server")
	assert.Contains(t, banner, "7 of 12 files · started by user1")
	assert.Contains(t, banner, "You can open and download files.")
	assert.Zero(t, doc.Find(".docs-where").Length(), "the banner says where")
	progress := DecodeJSON(t, reader.MakeRequest(t, NewRequest(t, "GET", drive+"/-/storage/progress"), http.StatusOK), map[string]any{})
	assert.Equal(t, map[string]any{"copying": true, "stopped": false, "done": float64(7), "total": float64(12), "percent": float64(58), "text": "7 of 12 files"}, progress)
	doc = page(owner, drive)
	assert.True(t, doc.Find(".docs-actions .docs-upload-button").Length() == 0 && doc.Find(".docs-actions button[disabled]").Length() >= 4, "read-only meanwhile")
	assert.Zero(t, doc.Find(`.docs-actions [data-modal="#docs-storage-modal"]`).Length(), "Storage waits too")

	storage.State, storage.CopyFailed, storage.LastError = anorak_model.DriveStorageCopyStopped, 2, "the disk said no"
	_, err = db.GetEngine(ctx).ID(storage.ID).Cols("state", "copy_failed", "last_error").Update(storage)
	require.NoError(t, err)
	assert.Contains(t, page(reader, drive).Find(".docs-share-banner").Text(), "Copy stopped: 2 files couldn't be copied (the disk said no)")
	assert.Zero(t, page(reader, drive).Find(`.docs-share-banner form`).Length(), "Try again and Cancel are for managers")
	assert.Equal(t, 2, page(admin, drive).Find(`.docs-share-banner form`).Length())
	assert.Equal(t, drive, post(admin, drive+"/-/storage/copy/cancel", nil, http.StatusOK)["redirect"])
	settled("")
}
