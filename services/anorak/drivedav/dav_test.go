// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	"gitea.dev/modules/test"
	anorak_service "gitea.dev/services/anorak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/net/webdav"
)

type cutReader struct{ sent bool }

func (c *cutReader) Read(p []byte) (int, error) {
	if c.sent {
		return 0, errors.New("connection reset")
	}
	c.sent = true
	return copy(p, "half a file"), nil
}

type davStep struct {
	name    string
	as      int64 // user 2 when 0
	access  func(*Access)
	before  func(t *testing.T)
	method  string
	path    string
	hdr     []string // pairs; "{name}" is the lock token or ETag saved as name
	body    string
	reader  io.Reader
	chunked bool
	want    int
	save    string // keeps the response's Lock-Token, else its ETag, as this name
	check   func(t *testing.T, w *httptest.ResponseRecorder)
}

const lockInfo = `<?xml version="1.0" encoding="utf-8"?><D:lockinfo xmlns:D="DAV:"><D:lockscope><D:exclusive/></D:lockscope><D:locktype><D:write/></D:locktype><D:owner>me</D:owner></D:lockinfo>`

func propPatch(set bool, name string) string {
	op := "remove"
	if set {
		op = "set"
	}
	return `<?xml version="1.0"?><D:propertyupdate xmlns:D="DAV:" xmlns:Z="urn:schemas-microsoft-com:"><D:` + op + `><D:prop>` + name + `</D:prop></D:` + op + `></D:propertyupdate>`
}

const quotaFind = `<?xml version="1.0"?><D:propfind xmlns:D="DAV:"><D:prop><D:quota-used-bytes/><D:quota-available-bytes/></D:prop></D:propfind>`

// TestDriveDAV drives the mount through x/net's real webdav.Handler, one request per row, in order.
func TestDriveDAV(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
	defer test.MockVariableValue(&rootPageSize, 3)()
	defer test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, int64(1024*1024))()
	now := time.Now()
	s := newStore(func() time.Time { return now })
	users := map[int64]*user_model.User{
		2: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}),
		4: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}),
	}
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	drive, mine := anorak_service.RepoDrive(repo1), anorak_service.PersonalDrive(users[2])
	seed := func(d anorak_service.Drive, p, content string) *anorak_model.Doc {
		doc, _, err := anorak_service.PutDoc(ctx, d, anorak_service.DocWriter{Doer: users[2]}, anorak_service.PutDocOptions{Path: p, Content: strings.NewReader(content), Size: -1})
		require.NoError(t, err)
		return doc
	}
	get := func(d anorak_service.Drive, p string) *anorak_model.Doc {
		doc, err := anorak_service.GetDocByPath(ctx, d, docs.KindDoc, 0, p)
		if errors.Is(err, anorak_service.ErrDocNotExist) {
			return nil
		}
		require.NoError(t, err)
		return doc
	}
	read := func(d anorak_service.Drive, p string) string {
		doc := get(d, p)
		require.NotNil(t, doc, p)
		_, obj, err := anorak_service.OpenDocRevision(ctx, doc, doc.LatestRevisionID)
		require.NoError(t, err)
		defer obj.Close()
		b, err := io.ReadAll(obj)
		require.NoError(t, err)
		return string(b)
	}
	revisions := func(d anorak_service.Drive, p string) []*anorak_model.DocRevision {
		list, err := anorak_service.ListDocRevisions(ctx, get(d, p))
		require.NoError(t, err)
		return list
	}
	blobs := func() int {
		n := 0
		require.NoError(t, storage.AnorakDocs.IterateObjects("", func(path string, _ storage.Object) error {
			if !strings.HasPrefix(path, "tmp/") {
				n++
			}
			return nil
		}))
		return n
	}
	saved := map[string]string{}
	var ids [2]int64
	var blobCount int
	var held func()
	contains := func(parts ...string) func(t *testing.T, w *httptest.ResponseRecorder) {
		return func(t *testing.T, w *httptest.ResponseRecorder) {
			for _, p := range parts {
				if not, ok := strings.CutPrefix(p, "!"); ok {
					assert.NotContains(t, w.Body.String(), not)
				} else {
					assert.Contains(t, w.Body.String(), p)
				}
			}
		}
	}
	readOnly := func(a *Access) { a.Write = false }
	publicOnly := func(a *Access) { a.PublicOnly, a.MyDrive = true, false }

	steps := []davStep{
		// listing
		{
			name: "the top lists My Drive and owners over several pages", method: "PROPFIND", path: "", hdr: []string{"Depth", "1"}, want: 207,
			check: contains("/-/drive/My%20Drive/", "/-/drive/user2/", "/-/drive/org3/"),
		},
		{
			name: "an owner lists its repos", method: "PROPFIND", path: "/user2", hdr: []string{"Depth", "1"}, want: 207,
			check: contains("/-/drive/user2/repo1/", "/-/drive/user2/repo2/"),
		},
		{
			name: "the top refuses a list over the cap", method: "PROPFIND", path: "", hdr: []string{"Depth", "1"}, want: 507,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&maxChildren, 1)) },
		},
		{
			name: "an owner refuses a list over the cap", method: "PROPFIND", path: "/user2", hdr: []string{"Depth", "1"}, want: 507,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&maxChildren, 1)) },
		},
		{
			name: "a public-only token sees no private repo and no own Drive", access: publicOnly, method: "PROPFIND", path: "/user2", hdr: []string{"Depth", "1"}, want: 207,
			check: contains("/-/drive/user2/repo1/", "!/-/drive/user2/repo2/"),
		},
		{name: "a public-only token has no My Drive", access: publicOnly, method: "PROPFIND", path: "/My%20Drive", hdr: []string{"Depth", "0"}, want: 404},
		{name: "a public-only token can't open a private repo", access: publicOnly, method: "PROPFIND", path: "/user2/repo2", hdr: []string{"Depth", "0"}, want: 404},
		{name: "someone else's private repo is not there", as: 4, method: "PROPFIND", path: "/user2/repo2", hdr: []string{"Depth", "0"}, want: 404},
		{name: "Depth infinity is refused", method: "PROPFIND", path: "/user2/repo1", want: 403, check: contains("propfind-finite-depth")},
		{name: "POST is refused", method: "POST", path: "/user2/repo1/a.txt", body: "x", want: 405},

		// paths
		{name: "dot-dot", method: "PUT", path: "/user2/repo1/a/../b.txt", body: "x", want: 400},
		{name: "NUL", method: "PUT", path: "/user2/repo1/a%00b.txt", body: "x", want: 400},
		{name: "an encoded slash is a folder, which isn't there", method: "PUT", path: "/user2/repo1/nowhere%2Fb.txt", body: "x", want: 409},

		// writes
		{name: "a reader can't write", as: 4, method: "PUT", path: "/user2/repo1/r.txt", body: "x", want: 403},
		{name: "a read-only token can't write", access: readOnly, method: "PUT", path: "/user2/repo1/r.txt", body: "x", want: 403},
		{
			name: "an archived repo is read-only", method: "PUT", path: "/user2/repo1/r.txt", body: "x", want: 403,
			before: func(t *testing.T) { require.NoError(t, repo_model.SetArchiveRepoState(ctx, repo1, true)) },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				require.NoError(t, repo_model.SetArchiveRepoState(ctx, repo1, false))
			},
		},
		{
			name: "PUT stores a revision by the person", method: "PUT", path: "/user2/repo1/notes.md", body: "# Notes", want: 201,
			check: func(t *testing.T, w *httptest.ResponseRecorder) {
				revs := revisions(drive, "notes.md")
				require.Len(t, revs, 1)
				assert.EqualValues(t, 2, revs[0].DoerID)
				assert.Equal(t, docETag(get(drive, "notes.md")), w.Header().Get("ETag"))
			},
		},
		{
			name: "a chunked PUT over the quota leaves nothing", method: "PUT", path: "/user2/repo1/big.txt", body: strings.Repeat("x", 40), chunked: true, want: 507,
			before: func(t *testing.T) {
				blobCount = blobs()
				t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, int64(20)))
			},
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Nil(t, get(drive, "big.txt"))
				assert.Equal(t, blobCount, blobs())
			},
		},
		{
			name: "a chunked PUT over MAX_FILE_SIZE", method: "PUT", path: "/user2/repo1/big.txt", body: strings.Repeat("x", 40), chunked: true, want: 413,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxFileSize, int64(20))) },
		},
		{
			name: "a body cut short commits nothing", method: "PUT", path: "/user2/repo1/cut.txt", reader: &cutReader{}, chunked: true, want: 400,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) { assert.Nil(t, get(drive, "cut.txt")) },
		},
		{
			name: "a body shorter than its Content-Length commits nothing", method: "PUT", path: "/user2/repo1/cut.txt", hdr: []string{"X-Length", "100"}, body: "short", want: 400,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) { assert.Nil(t, get(drive, "cut.txt")) },
		},

		// the empty first save
		{name: "an empty first PUT", method: "PUT", path: "/user2/repo1/ph.txt", want: 201},
		{
			name: "the content after it replaces the placeholder", method: "PUT", path: "/user2/repo1/ph.txt", body: "content", want: 201,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				revs := revisions(drive, "ph.txt")
				require.Len(t, revs, 1)
				assert.Equal(t, 2, revs[0].Number)
				assert.Equal(t, "content", read(drive, "ph.txt"))
			},
		},
		{
			name: "an empty file from the Drive tab stays in history", method: "PUT", path: "/user2/repo1/tab.txt", body: "content", want: 201,
			before: func(t *testing.T) { seed(drive, "tab.txt", "") },
			check:  func(t *testing.T, _ *httptest.ResponseRecorder) { assert.Len(t, revisions(drive, "tab.txt"), 2) },
		},
		{name: "LOCK creates an empty file", method: "LOCK", path: "/user2/repo1/locked.txt", body: lockInfo, want: 201, save: "new"},
		{
			name: "the content under that lock replaces it", method: "PUT", path: "/user2/repo1/locked.txt", hdr: []string{"If", "(<{new}>)"}, body: "content", want: 201,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				revs := revisions(drive, "locked.txt")
				require.Len(t, revs, 1)
				assert.Equal(t, "content", read(drive, "locked.txt"))
			},
		},

		// ETags and preconditions
		{name: "ETag of A", method: "PUT", path: "/user2/repo1/e.txt", body: "A", want: 201, save: "a"},
		{name: "ETag of B", method: "PUT", path: "/user2/repo1/e.txt", body: "B", want: 201, save: "b"},
		{
			name: "ETag of A again differs", method: "PUT", path: "/user2/repo1/e.txt", body: "A", want: 201, save: "a2",
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.NotEqual(t, saved["a"], saved["b"])
				assert.NotEqual(t, saved["a"], saved["a2"])
				assert.NotEqual(t, saved["b"], saved["a2"])
			},
		},
		{name: "If-Match with an old ETag", method: "PUT", path: "/user2/repo1/e.txt", hdr: []string{"If-Match", "{a}"}, body: "C", want: 412},
		{name: "If-None-Match * on a file that is there", method: "PUT", path: "/user2/repo1/e.txt", hdr: []string{"If-None-Match", "*"}, body: "C", want: 412},
		{name: "If-Match with the current ETag", method: "PUT", path: "/user2/repo1/e.txt", hdr: []string{"If-Match", "{a2}"}, body: "C", want: 201},

		// COPY and MOVE
		{
			name: "COPY over a file keeps its id and adds a revision", method: "COPY", path: "/user2/repo1/notes.md", hdr: []string{"Destination", "/-/drive/user2/repo1/e.txt", "Overwrite", "T"}, want: 204,
			before: func(t *testing.T) { ids[0] = get(drive, "e.txt").ID },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Equal(t, ids[0], get(drive, "e.txt").ID)
				assert.Equal(t, "# Notes", read(drive, "e.txt"))
				assert.Equal(t, "# Notes", read(drive, "notes.md"))
			},
		},
		{
			name: "a destination moved during the copy refuses it", method: "COPY", path: "/user2/repo1/ph.txt", hdr: []string{"Destination", "/-/drive/user2/repo1/e.txt", "Overwrite", "T"}, want: 412,
			before: func(t *testing.T) {
				s.testHook = func() {
					_, err := anorak_service.MoveDoc(ctx, drive, anorak_service.DocWriter{Doer: users[2]}, get(drive, "e.txt").ID, "moved.txt")
					require.NoError(t, err)
				}
			},
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				s.testHook = nil
				assert.Equal(t, "# Notes", read(drive, "moved.txt"))
				assert.Equal(t, "content", read(drive, "ph.txt"))
			},
		},
		{
			name: "a destination edited during the copy refuses it", method: "COPY", path: "/user2/repo1/ph.txt", hdr: []string{"Destination", "/-/drive/user2/repo1/moved.txt", "Overwrite", "T"}, want: 412,
			before: func(t *testing.T) { s.testHook = func() { seed(drive, "moved.txt", "edited") } },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				s.testHook = nil
				assert.Equal(t, "edited", read(drive, "moved.txt"))
			},
		},
		{name: "Overwrite F", method: "COPY", path: "/user2/repo1/ph.txt", hdr: []string{"Destination", "/-/drive/user2/repo1/moved.txt", "Overwrite", "F"}, want: 412},
		{name: "a destination on another host", method: "MOVE", path: "/user2/repo1/ph.txt", hdr: []string{"Destination", "http://elsewhere.example/-/drive/user2/repo1/x.txt"}, want: 502},
		{
			name: "a folder onto a folder with files", method: "MOVE", path: "/user2/repo1/f1", hdr: []string{"Destination", "/-/drive/user2/repo1/f2", "Overwrite", "T"}, want: 412,
			before: func(t *testing.T) { seed(drive, "f1/a.txt", "1"); seed(drive, "f2/b.txt", "2") },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.NotNil(t, get(drive, "f1/a.txt"))
				assert.NotNil(t, get(drive, "f2/b.txt"))
				assert.Nil(t, get(drive, "f2/a.txt"))
			},
		},
		{
			name: "a folder move between Drives stops where the quota runs out", method: "MOVE", path: "/user2/repo1/big", hdr: []string{"Destination", "/-/drive/My%20Drive/big"}, want: 507,
			before: func(t *testing.T) {
				seed(drive, "big/a.txt", "aaaaa")
				seed(drive, "big/b.txt", "bbbbbbbbbb")
				seed(drive, "big/c.txt", "c")
				t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxPersonalSize, int64(12)))
			},
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Equal(t, "aaaaa", read(mine, "big/a.txt"))
				assert.Nil(t, get(drive, "big/a.txt"))
				assert.NotNil(t, get(drive, "big/b.txt"))
				assert.NotNil(t, get(drive, "big/c.txt"))
				assert.Nil(t, get(mine, "big/b.txt"))
			},
		},
		{
			name: "MKCOL keeps an empty folder", method: "MKCOL", path: "/user2/repo1/tree/empty", want: 201,
			before: func(t *testing.T) { seed(drive, "tree/sub/n.txt", "n") },
		},
		{name: "a prop on a nested file", method: "PROPPATCH", path: "/user2/repo1/tree/sub/n.txt", body: propPatch(true, "<Z:Win32FileAttributes>00000020</Z:Win32FileAttributes>"), want: 207},
		{name: "a prop on the empty folder", method: "PROPPATCH", path: "/user2/repo1/tree/empty", body: propPatch(true, "<Z:Win32FileAttributes>00000010</Z:Win32FileAttributes>"), want: 207},
		{
			name: "COPY a folder", method: "COPY", path: "/user2/repo1/tree", hdr: []string{"Destination", "/-/drive/user2/repo1/tree2/"}, want: 201,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Equal(t, "n", read(drive, "tree2/sub/n.txt"))
				assert.Equal(t, "n", read(drive, "tree/sub/n.txt"))
			},
		},
		{name: "the copy has the empty folder", method: "PROPFIND", path: "/user2/repo1/tree2", hdr: []string{"Depth", "1"}, want: 207, check: contains("/-/drive/user2/repo1/tree2/empty/")},
		{name: "the copy has the nested file's prop", method: "PROPFIND", path: "/user2/repo1/tree2/sub/n.txt", hdr: []string{"Depth", "0"}, want: 207, check: contains("00000020")},
		{
			name: "MOVE a folder in its Drive", method: "MOVE", path: "/user2/repo1/tree2", hdr: []string{"Destination", "/-/drive/user2/repo1/tree3"}, want: 201,
			before: func(t *testing.T) { ids[1] = get(drive, "tree2/sub/n.txt").ID },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Equal(t, ids[1], get(drive, "tree3/sub/n.txt").ID, "a move in one Drive keeps the doc")
				assert.Nil(t, get(drive, "tree2/sub/n.txt"))
			},
		},
		{name: "the props moved with it", method: "PROPFIND", path: "/user2/repo1/tree3/empty", hdr: []string{"Depth", "0"}, want: 207, check: contains("00000010")},
		{name: "and left the old place", method: "PROPFIND", path: "/user2/repo1/tree2/empty", hdr: []string{"Depth", "0"}, want: 404},

		// locks
		{
			name: "LOCK a file", method: "LOCK", path: "/user2/repo1/lockme/f.txt", body: lockInfo, hdr: []string{"Timeout", "Infinite"}, want: 200, save: "f",
			before: func(t *testing.T) { seed(drive, "lockme/f.txt", "f") }, check: contains("Second-3600"),
		},
		{name: "someone else can't unlock it", as: 4, method: "UNLOCK", path: "/user2/repo1/lockme/f.txt", hdr: []string{"Lock-Token", "<{f}>"}, want: 403},
		{name: "or write with its token", as: 4, method: "PUT", path: "/user2/repo1/lockme/f.txt", hdr: []string{"If", "(<{f}>)"}, body: "x", want: 412},
		{name: "the same person's other client is held off", method: "PUT", path: "/user2/repo1/lockme/f.txt", body: "x", want: 423},
		{name: "a case variant is the same lock", method: "PUT", path: "/USER2/Repo1/LOCKME/F.TXT", body: "x", want: 423},
		{name: "a move onto it", method: "MOVE", path: "/user2/repo1/notes.md", hdr: []string{"Destination", "/-/drive/user2/repo1/lockme/f.txt", "Overwrite", "T"}, want: 423},
		{name: "a delete of its folder", method: "DELETE", path: "/user2/repo1/lockme", want: 423},
		{name: "with the token it writes", method: "PUT", path: "/user2/repo1/lockme/f.txt", hdr: []string{"If", "(<{f}>)"}, body: "mine", want: 201},
		{
			name: "a Depth infinity lock on a folder", method: "LOCK", path: "/user2/repo1/lockdir", body: lockInfo, want: 200,
			before: func(t *testing.T) { seed(drive, "lockdir/x.txt", "x") },
		},
		{name: "holds off a write inside it", method: "PUT", path: "/user2/repo1/lockdir/y.txt", body: "y", want: 423},
		{
			name: "a lock past its hour holds nothing", method: "PUT", path: "/user2/repo1/lockme/f.txt", body: "later", want: 201,
			before: func(t *testing.T) { now = now.Add(61 * time.Minute) },
		},

		// props, junk and memory
		{name: "quota can't be set", method: "PROPPATCH", path: "/user2/repo1/tree", body: propPatch(true, "<D:quota-used-bytes>1</D:quota-used-bytes>"), want: 207, check: contains("cannot-modify-protected-property")},
		{
			name: "available never goes below zero", method: "PROPFIND", path: "/user2/repo1", hdr: []string{"Depth", "0"}, body: quotaFind, want: 207,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, int64(1))) },
			check:  contains("<D:quota-available-bytes>0</D:quota-available-bytes>"),
		},
		{
			name: "available is left out without a limit", method: "PROPFIND", path: "/user2/repo1", hdr: []string{"Depth", "0"}, body: quotaFind, want: 207,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&setting.AnorakDocs.MaxDocsSize, int64(-1))) },
			check:  contains("<D:quota-used-bytes>", "HTTP/1.1 404"),
		},
		{name: "Finder's junk", method: "PUT", path: "/user2/repo1/._notes.md", body: "resource fork", want: 201},
		{
			name: "Finder's folder file", method: "PUT", path: "/user2/repo1/.DS_Store", body: "ds", want: 201,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				assert.Nil(t, get(drive, "._notes.md"))
				assert.Nil(t, get(drive, ".DS_Store"))
			},
		},
		{name: "junk shows to its person", method: "PROPFIND", path: "/user2/repo1", hdr: []string{"Depth", "1"}, want: 207, check: contains("/-/drive/user2/repo1/._notes.md")},
		{name: "and nobody else", as: 4, method: "PROPFIND", path: "/user2/repo1", hdr: []string{"Depth", "1"}, want: 207, check: contains("!._notes.md", "/-/drive/user2/repo1/notes.md")},
		{
			name: "junk over its cap", method: "PUT", path: "/user2/repo1/._big", body: "0123456789", want: 507,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&maxJunkFileSize, 4)) },
		},

		// uploads in flight
		{
			name: "uploads beyond the cap wait", method: "PUT", path: "/user2/repo1/u.txt", body: "u", want: 429,
			before: func(t *testing.T) {
				t.Cleanup(test.MockVariableValue(&maxUploadsTotal, 1))
				var err error
				held, err = s.acquireUpload(4)
				require.NoError(t, err)
			},
			check: func(t *testing.T, w *httptest.ResponseRecorder) {
				assert.NotEmpty(t, w.Header().Get("Retry-After"))
				held()
			},
		},
		{
			name: "and pass once one ends", method: "PUT", path: "/user2/repo1/u.txt", body: "u", want: 201,
			before: func(t *testing.T) { t.Cleanup(test.MockVariableValue(&maxUploadsTotal, 1)) },
			check: func(t *testing.T, _ *httptest.ResponseRecorder) {
				s.mu.Lock()
				defer s.mu.Unlock()
				assert.Zero(t, s.uploads, "every upload gives its slot back")
			},
		},

		// reading
		{
			name: "GET serves a download", method: "GET", path: "/user2/repo1/notes.md", want: 200,
			check: func(t *testing.T, w *httptest.ResponseRecorder) {
				assert.Equal(t, "# Notes", w.Body.String())
				assert.Equal(t, "application/octet-stream", w.Header().Get("Content-Type"))
				assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
				assert.Equal(t, downloadCSP, w.Header().Get("Content-Security-Policy"))
			},
		},
		{
			name: "GET of a folder goes to its Drive tab page", method: "GET", path: "/user2/repo1/tree", want: 303,
			check: func(t *testing.T, w *httptest.ResponseRecorder) {
				assert.Equal(t, "/user2/repo1/drive/tree", w.Header().Get("Location"))
			},
		},
		{
			name: "DELETE keeps the emptied folder", method: "DELETE", path: "/user2/repo1/f1/a.txt", want: 204,
			check: func(t *testing.T, _ *httptest.ResponseRecorder) { assert.Nil(t, get(drive, "f1/a.txt")) },
		},
		{name: "the emptied folder is still there", method: "PROPFIND", path: "/user2/repo1/f1", hdr: []string{"Depth", "0"}, want: 207},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			if st.before != nil {
				st.before(t)
			}
			body := st.reader
			if body == nil {
				body = strings.NewReader(st.body)
			}
			r := httptest.NewRequest(st.method, "/-/drive"+st.path, body)
			if st.chunked {
				r.ContentLength = -1
			}
			for i := 0; i+1 < len(st.hdr); i += 2 {
				v := st.hdr[i+1]
				for k, saved := range saved {
					v = strings.ReplaceAll(v, "{"+k+"}", saved)
				}
				if st.hdr[i] == "X-Length" {
					r.ContentLength = 100
					continue
				}
				r.Header.Set(st.hdr[i], v)
			}
			a := Access{
				Doer: users[max(st.as, 2)], Write: true, MyDrive: true, Prefix: "/-/drive",
				RepoDenied: func(_ context.Context, repo *repo_model.Repository) bool { return repo.IsPrivate },
			}
			if st.access != nil {
				st.access(&a)
			}
			w := httptest.NewRecorder()
			serve(s, w, r, a)
			require.Equal(t, st.want, w.Code, w.Body.String())
			if st.save != "" {
				if token := w.Header().Get("Lock-Token"); token != "" {
					saved[st.save] = strings.Trim(token, "<>")
				} else {
					saved[st.save] = w.Header().Get("ETag")
				}
			}
			if st.check != nil {
				st.check(t, w)
			}
		})
	}
}

// TestStoreRefusalKeepsOld checks a replacement refused by a global cap leaves the old props and junk in place.
func TestStoreRefusalKeepsOld(t *testing.T) {
	s := newStore(time.Now)
	name := xml.Name{Space: "urn:x", Local: "a"}
	require.NoError(t, s.with(2, func(p *person) error {
		require.NoError(t, s.setProps(p, "/f", map[xml.Name]webdav.Property{name: {XMLName: name, InnerXML: []byte("old")}}))
		require.NoError(t, s.putJunk(p, "/.DS_Store", ".DS_Store", []byte("old")))
		return nil
	}))
	defer test.MockVariableValue(&maxPropBytesTotal, s.propBytes)()
	defer test.MockVariableValue(&maxJunkTotal, s.junkBytes)()
	require.NoError(t, s.with(2, func(p *person) error {
		assert.ErrorIs(t, s.setProps(p, "/f", map[xml.Name]webdav.Property{name: {XMLName: name, InnerXML: []byte("much longer")}}), errMemoryFull)
		assert.Equal(t, "old", string(p.props["/f"].props[name].InnerXML))
		assert.ErrorIs(t, s.putJunk(p, "/.DS_Store", ".DS_Store", []byte("much longer")), errMemoryFull)
		assert.Equal(t, "old", string(p.junk["/.DS_Store"].data))
		return nil
	}))
}
