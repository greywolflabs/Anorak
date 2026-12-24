// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/anorak/driveplace/placetest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// flipPlace is a fake share whose file changes right after it is opened, as many times as flips says.
type flipPlace struct {
	*placetest.Fake
	flips map[string]int
}

func (f *flipPlace) Open(ctx context.Context, p string) (driveplace.File, driveplace.Entry, error) {
	file, e, err := f.Fake.Open(ctx, p)
	if err == nil && f.flips[p] > 0 {
		f.flips[p]--
		f.Put(p, append(f.Data(p), '!'))
	}
	return file, e, err
}

// sideReader runs fn once its body is first read: something happening while an upload arrives.
type sideReader struct {
	r  io.Reader
	fn func()
}

func (s *sideReader) Read(p []byte) (int, error) {
	if s.fn != nil {
		s.fn()
		s.fn = nil
	}
	return s.r.Read(p)
}

// TestDriveDAVShare drives the mount on a Drive on a share: writes land there bound to what the mount saw, an outside
// change is never overwritten unseen, statuses say what the share refused, folders are made and removed there, moves
// keep one copy, the quota is the share's free space, and reads serve one version.
func TestDriveDAVShare(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	beans := []any{new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch), new(anorak_model.DriveStorage), new(anorak_model.DriveChange)}
	require.NoError(t, db.TruncateBeans(ctx, beans...))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	t.Cleanup(func() { _ = db.TruncateBeans(ctx, beans...) })
	fake := &flipPlace{Fake: placetest.New(), flips: map[string]int{}}
	t.Cleanup(anorak_service.MockSharePlace(fake))
	require.NoError(t, anorak_model.InsertDriveStorage(ctx, &anorak_model.DriveStorage{
		OwnerID: 2, RepoID: 1, Kind: anorak_model.DriveStorageFolder, Address: "/srv/share", ConnectedByID: 2, Version: 1, State: anorak_model.DriveStorageOK,
	}))
	s := newStore(time.Now)
	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	drive := anorak_service.RepoDrive(unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}))
	other := anorak_service.RepoDrive(unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}))
	do := func(method, p string, body io.Reader, hdr ...string) *httptest.ResponseRecorder {
		t.Helper()
		if body == nil {
			body = http.NoBody
		}
		if !strings.HasPrefix(p, "/-/") {
			p = "/-/drive/user2/repo1" + p
		}
		r := httptest.NewRequest(method, p, body)
		for i := 0; i+1 < len(hdr); i += 2 {
			r.Header.Set(hdr[i], hdr[i+1])
		}
		w := httptest.NewRecorder()
		serve(s, w, r, Access{Doer: user, Write: true, MyDrive: true, Prefix: "/-/drive"})
		return w
	}
	doc := func(d anorak_service.Drive, p string) *anorak_model.Doc {
		t.Helper()
		got, err := anorak_service.GetDocByPath(ctx, d, docs.KindDoc, 0, p)
		require.NoError(t, err)
		return got
	}
	revisions := func(p string) []*anorak_model.DocRevision {
		t.Helper()
		list, err := anorak_service.ListDocRevisions(ctx, doc(drive, p))
		require.NoError(t, err)
		return list
	}
	data := func(p string) string { return string(fake.Data(p)) }

	// writes land on the share; the ETag carries the share's version
	w := do("PUT", "/a.txt", strings.NewReader("one"))
	require.Equal(t, 201, w.Code, w.Body.String())
	assert.Equal(t, "one", data("a.txt"))
	etag := w.Header().Get("ETag")
	assert.Equal(t, docETag(doc(drive, "a.txt")), etag)
	assert.Equal(t, 2, strings.Count(etag, "-"), "doc, revision and share version")

	// an outside change: a stale If-Match is 412, a PUT naming no version 409 until someone opened it
	fake.Put("a.txt", []byte("two"))
	w = do("PROPFIND", "/a.txt", nil, "Depth", "0")
	require.Equal(t, 207, w.Code)
	assert.NotContains(t, w.Body.String(), strings.Trim(etag, `"`))
	w = do("PUT", "/a.txt", strings.NewReader("mine"), "If-Match", etag)
	assert.Equal(t, 412, w.Code)
	w = do("PUT", "/a.txt", strings.NewReader("mine"))
	assert.Equal(t, 409, w.Code)
	assert.Equal(t, "Changed on the share since you opened it.", w.Body.String())
	assert.Equal(t, "two", data("a.txt"))
	assert.True(t, revisions("a.txt")[0].Stored(), "the outside version kept")
	w = do("GET", "/a.txt", nil)
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "two", w.Body.String())
	w = do("PUT", "/a.txt", strings.NewReader("three"))
	assert.Equal(t, 201, w.Code, "opened since")
	assert.Equal(t, "three", data("a.txt"))

	// a change while the upload arrives refuses it and keeps that version; a conditional create is 412
	w = do("PUT", "/a.txt", &sideReader{r: strings.NewReader("four"), fn: func() { fake.Put("a.txt", []byte("outside")) }})
	assert.Equal(t, 409, w.Code)
	assert.Equal(t, "outside", data("a.txt"))
	assert.True(t, revisions("a.txt")[0].Stored())
	w = do("PUT", "/new.txt", &sideReader{r: strings.NewReader("n"), fn: func() { fake.Put("new.txt", []byte("theirs")) }}, "If-None-Match", "*")
	assert.Equal(t, 412, w.Code)
	assert.Equal(t, "theirs", data("new.txt"))

	// a LOCK's empty file is dropped by the content under it, but not once another computer wrote over it
	w = do("LOCK", "/p1.txt", strings.NewReader(lockInfo))
	require.Equal(t, 201, w.Code)
	w = do("PUT", "/p1.txt", strings.NewReader("content"), "If", "(<"+strings.Trim(w.Header().Get("Lock-Token"), "<>")+">)")
	require.Equal(t, 201, w.Code, w.Body.String())
	assert.Len(t, revisions("p1.txt"), 1)
	w = do("LOCK", "/p2.txt", strings.NewReader(lockInfo))
	require.Equal(t, 201, w.Code)
	fake.Put("p2.txt", []byte("written elsewhere under the lock"))
	w = do("PUT", "/p2.txt", strings.NewReader("content"), "If", "(<"+strings.Trim(w.Header().Get("Lock-Token"), "<>")+">)")
	assert.Equal(t, 409, w.Code, "a lock is the mount's own: other computers write anyway")
	assert.Len(t, revisions("p2.txt"), 2)

	// client junk stays off the share; folders are made and removed there
	assert.Equal(t, 201, do("PUT", "/._a.txt", strings.NewReader("fork")).Code)
	assert.Nil(t, fake.Data("._a.txt"))
	assert.Equal(t, 201, do("MKCOL", "/made", nil).Code)
	e, err := fake.Stat(ctx, "made")
	require.NoError(t, err)
	assert.True(t, e.Dir)
	assert.Equal(t, 204, do("DELETE", "/made", nil).Code)
	_, err = fake.Stat(ctx, "made")
	assert.Error(t, err)

	// MOVE onto a name taken on the share: refused without Overwrite, replaced with it (its version kept)
	fake.Put("taken.txt", []byte("t"))
	w = do("MOVE", "/a.txt", nil, "Destination", "/-/drive/user2/repo1/taken.txt", "Overwrite", "F")
	assert.Equal(t, 412, w.Code)
	assert.Equal(t, "outside", data("a.txt"))
	assert.Equal(t, "t", data("taken.txt"))
	w = do("MOVE", "/a.txt", nil, "Destination", "/-/drive/user2/repo1/taken.txt", "Overwrite", "T")
	assert.Equal(t, 204, w.Code, w.Body.String())
	assert.Nil(t, fake.Data("a.txt"))
	assert.Equal(t, "outside", data("taken.txt"))
	assert.Len(t, revisions("taken.txt"), 2)

	// a move to another Drive leaves no copy behind, in Deleted files neither
	require.Equal(t, 201, do("PUT", "/x.txt", strings.NewReader("x")).Code)
	w = do("MOVE", "/x.txt", nil, "Destination", "/-/drive/user2/repo2/x.txt")
	assert.Equal(t, 201, w.Code, w.Body.String())
	assert.Nil(t, fake.Data("x.txt"))
	assert.NotNil(t, doc(other, "x.txt"))
	bin, err := anorak_service.ListBin(ctx, drive)
	require.NoError(t, err)
	for _, b := range bin {
		assert.NotEqual(t, "x.txt", b.Name)
	}

	// a folder moved to another Drive leaves nothing on the share, an empty one neither, and keeps its empty folders
	fake.Put("fold/f.txt", []byte("f"))
	require.NoError(t, fake.Mkdir(ctx, "fold/sub"))
	require.NoError(t, fake.Mkdir(ctx, "fold/sub/deeper"))
	require.Equal(t, 201, do("MKCOL", "/emptyf", nil).Code)
	for _, name := range []string{"fold", "emptyf"} {
		w = do("MOVE", "/"+name, nil, "Destination", "/-/drive/user2/repo2/"+name)
		assert.Equal(t, 201, w.Code, w.Body.String())
		_, err = fake.Stat(ctx, name)
		assert.Error(t, err, name)
	}
	assert.NotNil(t, doc(other, "fold/f.txt"))
	assert.Equal(t, 207, do("PROPFIND", "/-/drive/user2/repo2/fold/sub/deeper", nil, "Depth", "0").Code)

	// a file the share got while its folder moved stays there, never deleted unmoved
	fake.Put("busy/a.txt", []byte("a"))
	s.testHook = func() {
		fake.Put("busy/new.txt", []byte("new"))
		_, err := anorak_service.ListDriveFolder(ctx, drive, "busy")
		assert.NoError(t, err)
	}
	w = do("MOVE", "/busy", nil, "Destination", "/-/drive/user2/repo2/busy")
	s.testHook = nil
	assert.Equal(t, 409, w.Code, w.Body.String())
	assert.NotNil(t, doc(other, "busy/a.txt"))
	assert.NotNil(t, doc(drive, "busy/new.txt"))
	_, err = fake.Stat(ctx, "busy/new.txt")
	assert.NoError(t, err)
	fake.Put("busy2/a.txt", []byte("a"))
	require.NoError(t, fake.Mkdir(ctx, "busy2/seen"))
	s.testHook = func() { assert.NoError(t, fake.Mkdir(ctx, "busy2/seen/newdir")) }
	w = do("MOVE", "/busy2", nil, "Destination", "/-/drive/user2/repo2/busy2")
	s.testHook = nil
	assert.Equal(t, 409, w.Code, "a folder made meanwhile stays too")
	assert.Equal(t, []string{"busy2", "busy2/seen", "busy2/seen/newdir"}, slices.DeleteFunc(fake.Names(), func(n string) bool { return !strings.HasPrefix(n, "busy2") }))

	// the quota is the share's free space, left out when unknown; never used bytes
	fake.SetFree(1234)
	w = do("PROPFIND", "", strings.NewReader(quotaFind), "Depth", "0")
	assert.Contains(t, w.Body.String(), "<D:quota-available-bytes>1234</D:quota-available-bytes>")
	assert.Contains(t, w.Body.String(), "HTTP/1.1 404", "no used bytes")
	fake.SetFree(-1)
	w = do("PROPFIND", "", strings.NewReader(quotaFind), "Depth", "0")
	assert.NotContains(t, w.Body.String(), "1234")
	assert.NotContains(t, w.Body.String(), "HTTP/1.1 200", "neither property")

	// a name the share spells in NFD, as macOS writes it, shows once in NFC; a client's NFD address opens it too
	fake.Put("Cafe\u0301/re\u0301sume\u0301.txt", []byte("nfd"))
	w = do("PROPFIND", "", nil, "Depth", "1")
	require.Equal(t, 207, w.Code)
	assert.Equal(t, 1, strings.Count(w.Body.String(), "/Caf%C3%A9/</D:href>"), w.Body.String())
	assert.NotContains(t, w.Body.String(), "Cafe%CC%81")
	w = do("GET", "/Caf%C3%A9/r%C3%A9sum%C3%A9.txt", nil)
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "nfd", w.Body.String())
	assert.Equal(t, 200, do("GET", "/Cafe%CC%81/re%CC%81sume%CC%81.txt", nil).Code)
	w = do("PUT", "/Caf%C3%A9/r%C3%A9sum%C3%A9.txt", strings.NewReader("salut"))
	require.Equal(t, 201, w.Code, w.Body.String())
	assert.Equal(t, "salut", data("Cafe\u0301/re\u0301sume\u0301.txt"))

	// a read is one version: once more when the file changed while read, then 503; a large one ends short
	fake.Put("r.txt", []byte("read me"))
	fake.flips["r.txt"] = 1
	w = do("GET", "/r.txt", nil)
	require.Equal(t, 200, w.Code)
	assert.Equal(t, "read me!", w.Body.String())
	assert.Equal(t, docETag(doc(drive, "r.txt")), w.Header().Get("ETag"), "the ETag of the version sent")
	fake.flips["r.txt"] = 2
	w = do("GET", "/r.txt", nil)
	assert.Equal(t, 503, w.Code)
	assert.Equal(t, "This file is being changed on the share; try again.", w.Body.String())
	defer test.MockVariableValue(&shareReadWhole, int64(2))()
	fake.Put("s.txt", []byte("ab"))
	require.Equal(t, 207, do("PROPFIND", "/s.txt", nil, "Depth", "0").Code)
	fake.ChangeBetween("s.txt") // right after the GET's look at it: grown past what is read whole
	assert.Equal(t, 503, do("GET", "/s.txt", nil).Code)
	fake.Put("s.txt", []byte("0123456789"))
	require.Equal(t, 207, do("PROPFIND", "/s.txt", nil, "Depth", "0").Code)
	fake.ChangeBetween("s.txt")
	assert.Equal(t, 503, do("GET", "/s.txt", nil).Code, "never a newer version under the size listed")
	fake.flips["r.txt"] = 1
	w = do("GET", "/r.txt", nil)
	assert.Less(t, w.Body.Len(), len("read me!!!!"), "never the whole length of a changed file")

	// a full share, then one that doesn't answer
	fake.SetFree(2)
	w = do("PUT", "/big.txt", strings.NewReader("more than two"))
	assert.Equal(t, 507, w.Code)
	assert.Equal(t, "The share has 2 B free.", w.Body.String())
	fake.SetFree(-1)
	fake.Fail(placetest.OpList, driveplace.ErrUnreachable, 1)
	w = do("PROPFIND", "", nil, "Depth", "1")
	assert.Equal(t, 503, w.Code)
	assert.Equal(t, "10", w.Header().Get("Retry-After"))
	assert.Equal(t, 503, do("GET", "/taken.txt", nil).Code, "fails fast meanwhile")
	assert.Equal(t, 503, do("PUT", "/taken.txt", strings.NewReader("z")).Code)
}
