// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	api "gitea.dev/modules/structs"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPIAnorakDriveStorage: a site admin tests and connects
// an empty Drive to a folder on the server, a repo admin can't; the Drive then mirrors the folder (on_share, outside,
// place, skipped links, older versions with no bytes), takes writes onto the folder (a conflict for a file changed there,
// a name there never overwritten), and switches back while nothing is kept here.
func TestAPIAnorakDriveStorage(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.DriveStorage)))
	admin := getUserToken(t, "user1", auth_model.AccessTokenScopeWriteRepository)
	owner := getUserToken(t, "user2", auth_model.AccessTokenScopeWriteRepository, auth_model.AccessTokenScopeWriteUser)
	drive := "/api/v1/repos/user2/repo1/drive"
	storage := drive + "/storage"
	get := func(token string) *api.DriveStorage {
		return DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", storage).AddTokenAuth(token), http.StatusOK), &api.DriveStorage{})
	}

	assert.Equal(t, &api.DriveStorage{Kind: "server", CanManage: true}, get(owner))
	mine := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", "/api/v1/user/drive/storage").AddTokenAuth(owner), http.StatusOK), &api.DriveStorage{})
	assert.Equal(t, "server", mine.Kind)

	opt := api.DriveStorageOption{Kind: "folder", Address: t.TempDir()}
	MakeRequest(t, NewRequestWithJSON(t, "POST", storage+"/test", opt).AddTokenAuth(owner), http.StatusForbidden)
	MakeRequest(t, NewRequestWithJSON(t, "POST", storage+"/test", api.DriveStorageOption{Kind: "folder", Address: "relative"}).AddTokenAuth(admin), http.StatusUnprocessableEntity)
	MakeRequest(t, NewRequestWithJSON(t, "PUT", storage, opt).AddTokenAuth(admin), http.StatusConflict)
	tested := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", storage+"/test", opt).AddTokenAuth(admin), http.StatusOK), &api.DriveStorageTest{})
	assert.True(t, tested.Reached && tested.CanWrite, tested.Message)
	connected := DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", storage, opt).AddTokenAuth(admin), http.StatusOK), &api.DriveStorage{})
	assert.Equal(t, "folder", connected.Kind)
	assert.Equal(t, opt.Address, connected.Address)
	read := get(owner)
	assert.False(t, read.CanManage, "set by a site admin")
	assert.Equal(t, "ok", read.State)
	assert.Empty(t, read.Address, "a folder on the server is shown to site admins only")

	require.NoError(t, os.WriteFile(filepath.Join(opt.Address, "a.md"), []byte("on the share"), 0o644))
	require.NoError(t, os.Symlink("a.md", filepath.Join(opt.Address, "link.md")))
	top := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/folders").AddTokenAuth(owner), http.StatusOK), &api.DriveFolder{})
	require.Len(t, top.Files, 1)
	assert.True(t, top.Files[0].OnShare)
	assert.Equal(t, "folder", top.Files[0].Place)
	require.NotNil(t, top.Files[0].Outside)
	assert.Equal(t, "added", *top.Files[0].Outside)
	require.Len(t, top.Skipped, 1)
	assert.Equal(t, "link.md", top.Skipped[0].Path)
	raw := MakeRequest(t, NewRequest(t, "GET", drive+"/raw/a.md").AddTokenAuth(owner), http.StatusOK)
	assert.Equal(t, "on the share", raw.Body.String())

	require.NoError(t, os.WriteFile(filepath.Join(opt.Address, "a.md"), []byte("changed on the share"), 0o644))
	file := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/files/a.md").AddTokenAuth(owner), http.StatusOK), &api.DriveFile{})
	assert.Equal(t, 2, file.Revision)
	require.NotNil(t, file.Outside)
	assert.Equal(t, "changed", *file.Outside)
	require.Len(t, file.Revisions, 2)
	assert.True(t, file.Revisions[1].OnShare)
	MakeRequest(t, NewRequest(t, "GET", fmt.Sprintf("%s/raw/a.md?rev=%d", drive, file.Revisions[1].ID)).AddTokenAuth(owner), http.StatusNotFound)
	checked := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", storage+"/check").AddTokenAuth(owner), http.StatusOK), &api.DriveStorage{})
	assert.Equal(t, "ok", checked.State)

	onShare := func(p string) string {
		b, err := os.ReadFile(filepath.Join(opt.Address, filepath.FromSlash(p)))
		if os.IsNotExist(err) {
			return ""
		}
		require.NoError(t, err)
		return string(b)
	}
	created := DecodeJSON(t, MakeRequest(t, NewRequestWithBody(t, "PUT", drive+"/files/new.md?new=true", strings.NewReader("hello")).AddTokenAuth(owner), http.StatusCreated), &api.DriveFile{})
	assert.Equal(t, "hello", onShare("new.md"))
	MakeRequest(t, NewRequestWithBody(t, "PUT", drive+"/files/new.md?new=true", strings.NewReader("again")).AddTokenAuth(owner), http.StatusConflict)
	require.NoError(t, os.WriteFile(filepath.Join(opt.Address, "new.md"), []byte("outside"), 0o644))
	conflict := MakeRequest(t, NewRequestWithBody(t, "PUT", fmt.Sprintf("%s/files/new.md?base_revision=%d", drive, created.RevisionID), strings.NewReader("mine")).AddTokenAuth(owner), http.StatusConflict)
	assert.Contains(t, conflict.Body.String(), "Changed on the share since you opened it")
	assert.Equal(t, "outside", onShare("new.md"))
	MakeRequest(t, NewRequestWithBody(t, "PUT", drive+"/files/new.md", strings.NewReader("mine")).AddTokenAuth(owner), http.StatusOK)
	assert.Equal(t, "mine", onShare("new.md"))
	MakeRequest(t, NewRequestWithJSON(t, "PATCH", drive+"/files/new.md", api.MoveDriveOption{To: "Sub/new.md"}).AddTokenAuth(owner), http.StatusOK)
	assert.Equal(t, "mine", onShare("Sub/new.md"))
	made := DecodeJSON(t, MakeRequest(t, NewRequest(t, "POST", drive+"/folders/Empty").AddTokenAuth(owner), http.StatusCreated), &api.DriveFolder{})
	assert.Equal(t, "Empty", made.Path)
	assert.DirExists(t, filepath.Join(opt.Address, "Empty"))
	MakeRequest(t, NewRequest(t, "DELETE", drive+"/files/Sub/new.md").AddTokenAuth(owner), http.StatusNoContent)
	assert.Empty(t, onShare("Sub/new.md"))
	bin := DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/bin").AddTokenAuth(owner), http.StatusOK), &[]*api.DriveDeletedFile{})
	require.Len(t, *bin, 1, "its bytes were kept")
	require.NoError(t, os.WriteFile(filepath.Join(opt.Address, "Sub", "new.md"), []byte("taken"), 0o644))
	taken := MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/bin/%d/restore", drive, (*bin)[0].ID), api.RestoreDriveDeletedOption{}).AddTokenAuth(owner), http.StatusConflict)
	assert.Contains(t, taken.Body.String(), "A file with this name is on the share now")
	MakeRequest(t, NewRequestWithJSON(t, "POST", fmt.Sprintf("%s/bin/%d/restore", drive, (*bin)[0].ID), api.RestoreDriveDeletedOption{To: "back.md"}).AddTokenAuth(owner), http.StatusOK)
	assert.Equal(t, "mine", onShare("back.md"))
	MakeRequest(t, NewRequest(t, "DELETE", drive+"/files/back.md").AddTokenAuth(owner), http.StatusNoContent)
	MakeRequest(t, NewRequest(t, "DELETE", drive+"/folders/Sub").AddTokenAuth(owner), http.StatusNoContent)
	assert.Equal(t, "taken", onShare("Sub/new.md"), "the share's own file stays")
	MakeRequest(t, NewRequest(t, "DELETE", drive+"/bin").AddTokenAuth(owner), http.StatusNoContent)
	require.NoError(t, os.RemoveAll(filepath.Join(opt.Address, "Sub")))
	require.NoError(t, os.Remove(filepath.Join(opt.Address, "Empty")))
	require.NoError(t, os.Remove(filepath.Join(opt.Address, "a.md")))
	top = DecodeJSON(t, MakeRequest(t, NewRequest(t, "GET", drive+"/folders").AddTokenAuth(owner), http.StatusOK), &api.DriveFolder{})
	assert.Empty(t, top.Files)
	MakeRequest(t, NewRequest(t, "DELETE", storage).AddTokenAuth(owner), http.StatusForbidden)
	require.NoError(t, os.WriteFile(filepath.Join(opt.Address, "kept.md"), []byte("kept"), 0o644))
	back := DecodeJSON(t, MakeRequest(t, NewRequest(t, "DELETE", storage).AddTokenAuth(admin), http.StatusAccepted), &api.DriveStorage{})
	if back.Copy != nil { // else the background copy was done before the answer
		assert.Equal(t, "back", back.Copy.Direction)
	}
	require.Eventually(t, func() bool { return get(owner).Kind == "server" }, 10*time.Second, 20*time.Millisecond)
	MakeRequest(t, NewRequest(t, "GET", drive+"/files/kept.md").AddTokenAuth(owner), http.StatusOK)
	assert.FileExists(t, filepath.Join(opt.Address, "kept.md"), "the share is left as it is")
	MakeRequest(t, NewRequest(t, "POST", storage+"/copy/retry").AddTokenAuth(admin), http.StatusNotFound)

	keep := false
	opt.KeepBackup = &keep
	tested = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "POST", storage+"/test", opt).AddTokenAuth(admin), http.StatusOK), &api.DriveStorageTest{})
	require.Len(t, tested.Clashes, 1)
	assert.Equal(t, api.DriveClash{Name: "kept.md", As: "kept (from Anorak).md"}, *tested.Clashes[0])
	connected = DecodeJSON(t, MakeRequest(t, NewRequestWithJSON(t, "PUT", storage, opt).AddTokenAuth(admin), http.StatusOK), &api.DriveStorage{})
	if connected.Copy != nil {
		assert.Equal(t, "to_share", connected.Copy.Direction)
	}
	require.Eventually(t, func() bool { v := get(admin); return v.State == "ok" && v.Copy == nil }, 10*time.Second, 20*time.Millisecond)
	assert.Nil(t, get(admin).Backup, "deleted once every file was on the share")
	got, err := os.ReadFile(filepath.Join(opt.Address, "kept (from Anorak).md"))
	require.NoError(t, err)
	assert.Equal(t, "kept", string(got))
	MakeRequest(t, NewRequest(t, "DELETE", storage+"/backup").AddTokenAuth(admin), http.StatusNotFound)
	MakeRequest(t, NewRequest(t, "POST", storage+"/copy/cancel").AddTokenAuth(admin), http.StatusConflict)
}
