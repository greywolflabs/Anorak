// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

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
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/tests"

	"github.com/PuerkitoBio/goquery"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func prepareAnorakDocs(t *testing.T) {
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.Doc), new(anorak_model.DocRevision), new(anorak_model.DocText), new(anorak_model.DocTextPart), new(anorak_model.DocSearch)))
	require.NoError(t, storage.Clean(storage.AnorakDocs))
}

type docsUploadAnswer struct {
	Link         string `json:"link"`
	ErrorMessage string `json:"errorMessage"`
	Exists       struct {
		Base int64 `json:"base"`
	} `json:"exists"`
}

func docsUpload(t *testing.T, sess *TestSession, repoLink, folder, name string, content []byte, base int64, status int) *docsUploadAnswer {
	body := &bytes.Buffer{}
	w := multipart.NewWriter(body)
	require.NoError(t, w.WriteField("folder", folder))
	if base != 0 {
		require.NoError(t, w.WriteField("replace_base", strconv.FormatInt(base, 10)))
	}
	part, err := w.CreateFormFile("file", name)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, w.Close())
	req := NewRequestWithBody(t, "POST", repoLink+"/drive/-/upload", body)
	req.Header.Add("Content-Type", w.FormDataContentType())
	resp := sess.MakeRequest(t, req, status)
	if status == http.StatusNotFound {
		return nil
	}
	return DecodeJSON(t, resp, &docsUploadAnswer{})
}

func docsRead(t *testing.T, repoID int64, path string) (*anorak_model.Doc, string) {
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
	doc, err := anorak_service.GetDocByPath(t.Context(), anorak_service.RepoDrive(repo), docs.KindDoc, 0, path)
	require.NoError(t, err)
	_, obj, err := anorak_service.OpenDocRevision(t.Context(), doc, doc.LatestRevisionID)
	require.NoError(t, err)
	defer obj.Close()
	var b bytes.Buffer
	_, err = b.ReadFrom(obj)
	require.NoError(t, err)
	return doc, b.String()
}

func docsID(t *testing.T, repoID int64, path string) int64 {
	doc, _ := docsRead(t, repoID, path)
	return doc.ID
}

// TestAnorakDocs walks the Docs tab: upload with a name clash, the list, a Markdown doc's links, safe serving, the
// editor and its conflict warning, history and restore, moves and deletes.
func TestAnorakDocs(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	sess := loginUser(t, "user2")
	page := func(link string, status int) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", link), status).Body)
	}

	empty := page("/user2/repo1/drive", http.StatusOK)
	assert.Equal(t, 1, empty.Find(`.overflow-menu-items a.active.item[href="/user2/repo1/drive"]`).Length(), "the Drive tab")
	assert.Equal(t, 1, empty.Find(".docs-empty").Length())

	setup := "# Setup\n\nSee [intro](../intro.md).\n\n![flow](flow.png)\n"
	docsUpload(t, sess, "/user2/repo1", "guides", "setup.md", []byte("first"), 0, http.StatusOK)
	docsUpload(t, sess, "/user2/repo1", "guides/", "flow.png", testGeneratePngBytes(), 0, http.StatusOK)
	docsUpload(t, sess, "/user2/repo1", "", "intro.md", []byte("intro"), 0, http.StatusOK)
	clash := docsUpload(t, sess, "/user2/repo1", "guides", "setup.md", []byte(setup), 0, http.StatusConflict)
	docsUpload(t, sess, "/user2/repo1", "guides", "setup.md", []byte(setup), clash.Exists.Base, http.StatusOK)

	list := page("/user2/repo1/drive", http.StatusOK)
	var names []string
	list.Find(".docs-row .docs-name-text > a, .docs-row .docs-name-line > a").Each(func(_ int, s *goquery.Selection) { names = append(names, s.Text()) })
	assert.Equal(t, []string{"guides", "intro.md"}, names, "folders first")
	assert.Contains(t, list.Find(".docs-row").Eq(1).Find(".docs-size").Text(), "2 files")

	view := page("/user2/repo1/drive/guides/setup.md", http.StatusOK)
	assert.Equal(t, 1, view.Find(`.markup a[href="/user2/repo1/drive/intro.md"]`).Length(), "a relative link to another doc")
	assert.Equal(t, 1, view.Find(`.markup img[src="/user2/repo1/drive/guides/flow.png?inline=1"]`).Length())

	defer test.MockVariableValue(&setting.MimeTypeMap.Enabled, true)()
	defer test.MockVariableValue(&setting.MimeTypeMap.Map, map[string]string{".md": "text/html"})()
	raw := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/guides/setup.md?inline"), http.StatusOK)
	assert.Equal(t, "text/plain; charset=utf-8", raw.Header().Get("Content-Type"), "never a page, whatever the MIME map says")
	assert.Equal(t, "nosniff", raw.Header().Get("X-Content-Type-Options"))
	assert.Contains(t, raw.Header().Get("Content-Security-Policy"), "sandbox")
	png := sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/guides/flow.png?raw"), http.StatusOK)
	assert.Equal(t, "image/png", png.Header().Get("Content-Type"))
	assert.Contains(t, png.Header().Get("Content-Disposition"), "attachment")

	edit := page("/user2/repo1/drive/guides/setup.md?edit", http.StatusOK)
	id, _ := edit.Find(`#docs-edit-form input[name="id"]`).Attr("value")
	base, _ := edit.Find(`#docs-edit-form input[name="base_revision"]`).Attr("value")
	save := func(values map[string]string, status int) *HTMLDoc {
		return NewHTMLParser(t, sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/save", values), status).Body)
	}
	save(map[string]string{"id": id, "base_revision": base, "content": "mine\r\n"}, http.StatusSeeOther)
	_, content := docsRead(t, 1, "guides/setup.md")
	assert.Equal(t, "mine\n", content)
	conflict := save(map[string]string{"id": id, "base_revision": base, "content": "stale"}, http.StatusOK)
	assert.Equal(t, 1, conflict.Find(".docs-conflict").Length(), "someone saved first")
	assert.Equal(t, "stale", conflict.Find(`textarea[name="content"]`).Text(), "the person's text is kept")
	theirs, _ := conflict.Find(`button[name="force_base"]`).Attr("value")
	badPath := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move", map[string]string{"id": id, "path": "guides/../moved.md"}), http.StatusBadRequest)
	assert.Contains(t, badPath.Body.String(), "invalid file path")
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move", map[string]string{"id": id, "path": "guides/moved.md"}), http.StatusOK)
	docsUpload(t, sess, "/user2/repo1", "guides", "setup.md", []byte("a new doc on the old path"), 0, http.StatusOK)
	save(map[string]string{"id": id, "base_revision": base, "force_base": theirs, "content": "stale"}, http.StatusSeeOther)
	_, content = docsRead(t, 1, "guides/moved.md")
	assert.Equal(t, "stale", content, "a save follows its doc, not the path it had")
	_, content = docsRead(t, 1, "guides/setup.md")
	assert.Equal(t, "a new doc on the old path", content)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": strconv.FormatInt(docsID(t, 1, "guides/setup.md"), 10)}), http.StatusOK)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move", map[string]string{"id": id, "path": "guides/setup.md"}), http.StatusOK)

	history := page("/user2/repo1/drive/guides/setup.md?history", http.StatusOK)
	assert.Equal(t, 4, history.Find(".docs-history .docs-row:not(.docs-head)").Length(), "Markdown keeps its history on local storage")
	assert.Contains(t, history.Find(".docs-info").Text(), "The last 10 revisions of a Markdown or text file are kept.")
	doc, _ := docsRead(t, 1, "guides/setup.md")
	revisions, err := anorak_service.ListDocRevisions(t.Context(), doc)
	require.NoError(t, err)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/restore", map[string]string{
		"id": id, "revision": strconv.FormatInt(revisions[3].ID, 10), "base": strconv.FormatInt(doc.LatestRevisionID, 10),
	}), http.StatusOK)
	_, content = docsRead(t, 1, "guides/setup.md")
	assert.Equal(t, "first", content)
	pngHistory := page("/user2/repo1/drive/guides/flow.png?history", http.StatusOK)
	assert.Contains(t, pngHistory.Find(".docs-info").Text(), "No older revisions")

	preview := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/preview", map[string]string{"text": "[b](b.md)", "context": "guides/new.md"}), http.StatusOK)
	assert.Contains(t, preview.Body.String(), `href="/user2/repo1/drive/guides/b.md"`)

	page("/user2/repo1/drive/-/new?folder=guides", http.StatusOK)
	save(map[string]string{"path": "guides/notes", "content": "# Notes"}, http.StatusSeeOther)
	docsRead(t, 1, "guides/notes.md")

	nothing := page("/user2/repo1/drive/onboarding", http.StatusNotFound)
	assert.Equal(t, 1, nothing.Find(".docs-empty .docs-upload-button").Length(), "a writer can fill an empty path")
	page("/user2/repo1/drive/..%2fsecret", http.StatusNotFound)

	moved := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move", map[string]string{"id": id, "path": "manual/setup.md"}), http.StatusOK)
	assert.Contains(t, moved.Body.String(), "/user2/repo1/drive/manual/setup.md")
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move-folder", map[string]string{"folder": "guides", "to": "archive"}), http.StatusOK)
	docsRead(t, 1, "archive/flow.png")
	deleted := sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete-folder", map[string]string{"folder": "archive"}), http.StatusOK)
	var to struct{ Redirect string }
	DecodeJSON(t, deleted, &to)
	require.Contains(t, to.Redirect, "?deleted=")
	undo := page(to.Redirect, http.StatusOK).Find("form.docs-undo")
	assert.Contains(t, undo.Text(), "Moved archive to Deleted files")
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/bin/restore", map[string]string{
		"id": undo.Find(`input[name="id"]`).AttrOr("value", ""), "group": "true",
	}), http.StatusOK)
	docsRead(t, 1, "archive/flow.png")
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete-folder", map[string]string{"folder": "archive"}), http.StatusOK)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": id}), http.StatusOK)
	unittest.AssertCount(t, &anorak_model.Doc{RepoID: 1, Kind: docs.KindDoc}, 1) // intro.md
	bin := page("/user2/repo1/drive/-/bin", http.StatusOK)
	assert.Equal(t, 3, bin.Find(".docs-bin-group").Length(), "the old setup.md, the folder and the doc, each its own delete")
	assert.Equal(t, 1, bin.Find(".docs-bin-head").Length())
	assert.Contains(t, bin.Find(".docs-switch-count").Text(), strconv.Itoa(bin.Find(".docs-bin-row").Length()))
	sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/bin/"+id), http.StatusOK)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/bin/delete", map[string]string{"id": id}), http.StatusOK)
	sess.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/bin/empty", nil), http.StatusOK)
	unittest.AssertCount(t, &anorak_model.Doc{RepoID: 1}, 1)
	rescued := save(map[string]string{"id": id, "base_revision": base, "doc_path": "manual/setup.md", "content": "rescued"}, http.StatusOK)
	assert.Equal(t, "rescued", rescued.Find(`textarea[name="content"]`).Text(), "a deleted doc's editor keeps the text")
	assert.Equal(t, "manual/setup.md", rescued.Find(`input[name="path"]`).AttrOr("value", ""))
}

// TestAnorakDocsAccess: readers read, writers write, nobody writes through another repo's or an artifact's ID, nor in
// an archived repo, nor from another site.
func TestAnorakDocsAccess(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	owner := loginUser(t, "user2")
	docsUpload(t, owner, "/user2/repo1", "", "intro.md", []byte("intro"), 0, http.StatusOK)
	docsUpload(t, owner, "/user2/repo2", "", "private.md", []byte("private"), 0, http.StatusOK)
	intro, _ := docsRead(t, 1, "intro.md")
	private, _ := docsRead(t, 2, "private.md")

	reader := loginUser(t, "user4")
	readerList := NewHTMLParser(t, reader.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive"), http.StatusOK).Body)
	assert.Zero(t, readerList.Find(".docs-upload-button").Length())
	reader.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/intro.md?history"), http.StatusOK)
	docsUpload(t, reader, "/user2/repo1", "", "x.md", []byte("x"), 0, http.StatusNotFound)
	reader.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": strconv.FormatInt(intro.ID, 10)}), http.StatusNotFound)

	anon := emptyTestSession(t)
	anon.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/intro.md"), http.StatusOK)
	anon.MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/drive"), http.StatusNotFound)
	anon.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": strconv.FormatInt(intro.ID, 10)}), http.StatusSeeOther)

	owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": strconv.FormatInt(private.ID, 10)}), http.StatusNotFound)
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	index, err := anorak_model.NextAgentTaskIndex(t.Context(), 1)
	require.NoError(t, err)
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2}
	require.NoError(t, db.Insert(t.Context(), task))
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	artifact, _, err := anorak_service.PutArtifact(t.Context(), repo1, anorak_service.DocWriter{Doer: doer, Task: task}, anorak_service.PutDocOptions{Path: "report.md", Content: strings.NewReader("r"), Size: -1})
	require.NoError(t, err)
	owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/move", map[string]string{"id": strconv.FormatInt(artifact.ID, 10), "path": "taken.md"}), http.StatusNotFound)

	owner.MakeRequest(t, NewRequestWithValues(t, "POST", "/user2/repo1/drive/-/delete", map[string]string{"id": strconv.FormatInt(intro.ID, 10)}).SetHeader("Sec-Fetch-Site", "cross-site"), http.StatusForbidden)

	require.NoError(t, repo_model.SetArchiveRepoState(t.Context(), repo1, true))
	archived := NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive"), http.StatusOK).Body)
	assert.Zero(t, archived.Find(".docs-upload-button").Length())
	docsUpload(t, owner, "/user2/repo1", "", "y.md", []byte("y"), 0, http.StatusNotFound)
	unittest.AssertCount(t, &anorak_model.Doc{RepoID: 1, Kind: docs.KindDoc}, 1)
}

// TestAnorakDocsAnyFile: the Drive takes any file, shows only what is safe to show, plays audio and video with
// seeking, and downloads the rest; an artifact's page and drawing keep their sandbox.
func TestAnorakDocsAnyFile(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	sess := loginUser(t, "user2")
	get := func(link string, header ...string) *httptest.ResponseRecorder {
		req := NewRequest(t, "GET", link)
		for i := 0; i < len(header); i += 2 {
			req.Header.Set(header[i], header[i+1])
		}
		return sess.MakeRequest(t, req, NoExpectedStatus)
	}
	view := func(link string) *HTMLDoc {
		resp := get(link)
		require.Equal(t, http.StatusOK, resp.Code)
		return NewHTMLParser(t, resp.Body)
	}
	assertDownload := func(resp *httptest.ResponseRecorder) {
		t.Helper()
		assert.Equal(t, http.StatusOK, resp.Code)
		assert.Equal(t, "application/octet-stream", resp.Header().Get("Content-Type"))
		assert.True(t, strings.HasPrefix(resp.Header().Get("Content-Disposition"), "attachment"))
		assert.Equal(t, "nosniff", resp.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, "sandbox; default-src 'none'", resp.Header().Get("Content-Security-Policy"))
		assert.Equal(t, "no-referrer", resp.Header().Get("Referrer-Policy"))
	}

	var docx bytes.Buffer
	zw := zip.NewWriter(&docx)
	for _, name := range []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml"} {
		f, err := zw.Create(name)
		require.NoError(t, err)
		_, err = f.Write([]byte("<x/>"))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	mp3 := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x00"), bytes.Repeat([]byte{0xff, 0xfb, 0x90, 0x64, 0x00}, 40)...)
	mp4 := []byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom\x00\x00\x00\x08free")
	mov := []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  \x00\x00\x00\x08free")
	for name, content := range map[string][]byte{
		"report.docx": docx.Bytes(), "song.mp3": mp3, "clip.mp4": mp4, "phone.mov": mov,
		"page.html": []byte("<!doctype html><script>alert(1)</script>"), "logo.svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg>`),
	} {
		docsUpload(t, sess, "/user2/repo1", "", name, content, 0, http.StatusOK)
	}

	list := view("/user2/repo1/drive")
	for icon, n := range map[string]int{"octicon-note": 1, "octicon-unmute": 1, "octicon-video": 2, "octicon-globe": 1, "octicon-file-media": 1} {
		assert.Equal(t, n, list.Find(".docs-row .docs-icon ."+icon).Length(), icon)
	}
	assert.Contains(t, view("/user2/repo1/drive/report.docx").Find(".docs-view-meta").Text(), "Word document")
	assert.Equal(t, 1, view("/user2/repo1/drive/report.docx").Find(".docs-view-body .docs-too-large").Length(), "download only")
	assertDownload(get("/user2/repo1/drive/report.docx?inline"))
	assertDownload(get("/user2/repo1/drive/page.html?inline"))
	assertDownload(get("/user2/repo1/drive/logo.svg?inline"))
	assert.Equal(t, 1, view("/user2/repo1/drive/clip.mp4").Find(`video.docs-player[src="/user2/repo1/drive/clip.mp4?inline"]`).Length())
	assert.Equal(t, 1, view("/user2/repo1/drive/phone.mov").Find(`video.docs-player[src="/user2/repo1/drive/phone.mov?inline"]`).Length())
	assert.Equal(t, "video/mp4", get("/user2/repo1/drive/phone.mov?inline").Header().Get("Content-Type"), "Firefox plays a MOV only as MP4")
	assert.Equal(t, "video/quicktime", get("/user2/repo1/drive/phone.mov?raw").Header().Get("Content-Type"), "a download keeps its type")

	assert.Equal(t, 1, view("/user2/repo1/drive/song.mp3").Find(`audio.docs-player[src="/user2/repo1/drive/song.mp3?inline"]`).Length())
	song := get("/user2/repo1/drive/song.mp3?inline")
	assert.Equal(t, "audio/mpeg", song.Header().Get("Content-Type"))
	assert.True(t, strings.HasPrefix(song.Header().Get("Content-Disposition"), "inline"))
	seek := get("/user2/repo1/drive/song.mp3?inline", "Range", "bytes=10-19", "Accept-Encoding", "gzip")
	assert.Equal(t, http.StatusPartialContent, seek.Code)
	assert.Equal(t, "bytes 10-19/"+strconv.Itoa(len(mp3)), seek.Header().Get("Content-Range"))
	assert.Empty(t, seek.Header().Get("Content-Encoding"))
	assert.Equal(t, mp3[10:20], seek.Body.Bytes())

	defer test.MockVariableValue(&setting.AnorakDocs.AllowedTypes, []string{"text/markdown"})()
	blobs := func() (n int) {
		require.NoError(t, storage.AnorakDocs.IterateObjects("", func(string, storage.Object) error { n++; return nil }))
		return n
	}
	before := blobs()
	refused := docsUpload(t, sess, "/user2/repo1", "", "flow.png", testGeneratePngBytes(), 0, http.StatusBadRequest)
	assert.Contains(t, refused.ErrorMessage, "isn't allowed")
	refused = docsUpload(t, sess, "/user2/repo1", "", "more.docx", docx.Bytes(), 0, http.StatusBadRequest)
	assert.Contains(t, refused.ErrorMessage, "isn't allowed", "refused once its parts make it Word")
	assert.Equal(t, before, blobs(), "a refused file leaves no blob")

	require.NoError(t, anorak_model.SetAgentsEnabled(t.Context(), true))
	defer func() { require.NoError(t, anorak_model.SetAgentsEnabled(t.Context(), false)) }()
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	index, err := anorak_model.NextAgentTaskIndex(t.Context(), 1)
	require.NoError(t, err)
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2}
	require.NoError(t, db.Insert(t.Context(), task))
	writer := anorak_service.DocWriter{Doer: unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), Task: task}
	for _, a := range []struct{ path, content string }{
		{"page.html", "<!doctype html><p>first</p>"},
		{"page.html", "<!doctype html><p>second</p>"},
		{"logo.svg", `<svg xmlns="http://www.w3.org/2000/svg"></svg>`},
		{"font.woff2", "wOF2\x00\x01\x00\x00"},
	} {
		_, _, err := anorak_service.PutArtifact(t.Context(), repo1, writer, anorak_service.PutDocOptions{Path: a.path, Content: strings.NewReader(a.content), Size: -1})
		require.NoError(t, err)
	}
	artifacts := fmt.Sprintf("/user2/repo1/drive/-/artifacts/%d/", index)
	page := get(artifacts + "page.html?inline")
	assert.Equal(t, "text/html; charset=utf-8", page.Header().Get("Content-Type"))
	assert.True(t, strings.HasPrefix(page.Header().Get("Content-Security-Policy"), "sandbox allow-scripts;"))
	assert.Contains(t, page.Body.String(), "second")
	pageDoc, err := anorak_service.GetDocByPath(t.Context(), anorak_service.RepoDrive(repo1), docs.KindArtifact, task.ID, "page.html")
	require.NoError(t, err)
	revisions, err := anorak_service.ListDocRevisions(t.Context(), pageDoc)
	require.NoError(t, err)
	src, _ := view(artifacts + "page.html?rev=" + strconv.FormatInt(revisions[1].ID, 10)).Find(".docs-artifact-sandbox iframe").Attr("src")
	assert.Contains(t, get(src).Body.String(), "first", "the revision shown")
	assertDownload(get(artifacts + "page.html?raw"))
	drawing := get(artifacts + "logo.svg?inline")
	assert.Equal(t, "image/svg+xml", drawing.Header().Get("Content-Type"))
	assert.True(t, strings.HasPrefix(drawing.Header().Get("Content-Security-Policy"), "sandbox;"))
	assert.Contains(t, view(artifacts+"font.woff2").Find(".docs-view-meta").Text(), "font/woff2", "an unknown type keeps its media type")
}

func TestAnorakDocsSearch(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.Eventually(t, func() bool {
		_, err := anorak_service.SearchDrive(t.Context(), anorak_service.RepoDrive(repo), anorak_service.DriveReader{}, "x", 1)
		return !errors.Is(err, anorak_service.ErrDocsSearchNotReady)
	}, 10*time.Second, 20*time.Millisecond, "the index opens at start")
	sess := loginUser(t, "user2")
	docsUpload(t, sess, "/user2/repo1", "guides", "setup.md", []byte("If the check stays red, start the <b>rollback</b>."), 0, http.StatusOK)
	docsUpload(t, sess, "/user2/repo1", "", "rollback-flow.png", testGeneratePngBytes(), 0, http.StatusOK)

	list := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive"), http.StatusOK).Body)
	assert.Equal(t, "/user2/repo1/drive/-/search", list.Find("form.docs-search").AttrOr("action", ""))

	res := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=rollback"), http.StatusOK).Body)
	assert.Equal(t, 1, res.Find(`.docs-result a[href="/user2/repo1/drive/guides/setup.md"]`).Length())
	assert.Equal(t, "rollback", res.Find(".docs-snip mark").Text())
	assert.Contains(t, res.Find(".docs-snip-text").Text(), "<b>", "text from the file is escaped, never HTML")
	assert.Equal(t, 1, res.Find(".docs-result .docs-namehit").Length(), "the PNG matches by name")
	past := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=rollback&page=5"), http.StatusOK).Body)
	assert.Equal(t, 2, past.Find(".docs-result").Length(), "a page past the end shows the last page")

	none := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=kubernetes"), http.StatusOK).Body)
	assert.Equal(t, 1, none.Find(".docs-empty").Length())
	sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search"), http.StatusSeeOther)

	emptyTestSession(t).MakeRequest(t, NewRequest(t, "GET", "/user2/repo2/drive/-/search?q=private"), http.StatusNotFound)

	// a task's artifact shows, with its task, to readers of tasks, and not while agents are off
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	index, err := anorak_model.NextAgentTaskIndex(t.Context(), 1)
	require.NoError(t, err)
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: 1, Index: index, Title: "Plan the rollback", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2}
	require.NoError(t, db.Insert(t.Context(), task))
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	page := "<html><body><p>The zebra rollout</p><script>giraffe()</script></body></html>"
	_, _, err = anorak_service.PutArtifact(t.Context(), repo, anorak_service.DocWriter{Doer: doer, Task: task}, anorak_service.PutDocOptions{Path: "out/page.html", Content: strings.NewReader(page), Size: -1})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		res, err := anorak_service.SearchDrive(t.Context(), anorak_service.RepoDrive(repo), anorak_service.DriveReader{Artifacts: true}, "zebra", 1)
		return err == nil && len(res.Files) == 1
	}, 10*time.Second, 20*time.Millisecond, "the worker indexes the artifact")
	found := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=zebra"), http.StatusOK).Body)
	link := fmt.Sprintf("/user2/repo1/drive/-/artifacts/%d/out/page.html", index)
	assert.Equal(t, 1, found.Find(`.docs-result a[href="`+link+`"]`).Length())
	assert.Equal(t, fmt.Sprintf("Artifact of #%d Plan the rollback", index), found.Find(".docs-result-meta .docs-result-task").Text())
	assert.Equal(t, 1, NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=giraffe"), http.StatusOK).Body).Find(".docs-empty").Length(), "a page's script isn't its text")
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(false))()
	off := NewHTMLParser(t, sess.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/drive/-/search?q=zebra"), http.StatusOK).Body)
	assert.Equal(t, 1, off.Find(".docs-empty").Length())
}

// TestAnorakDriveLimits: only site admins set Drive limits (site-wide, a repo's, a person's), the generic config form
// refuses them, and an upload meets the repo's override.
func TestAnorakDriveLimits(t *testing.T) {
	defer tests.PrepareTestEnv(t)()
	prepareAnorakDocs(t)
	require.NoError(t, db.TruncateBeans(t.Context(), new(anorak_model.DriveLimit)))
	defer func() { require.NoError(t, anorak_service.SetSiteDriveLimits(t.Context(), "", "", "")) }()
	admin, owner := loginUser(t, "user1"), loginUser(t, "user2")
	post := func(sess *TestSession, link string, values map[string]string, status int) {
		t.Helper()
		sess.MakeRequest(t, NewRequestWithValues(t, "POST", link, values), status)
	}

	post(owner, "/user2/repo1/settings", map[string]string{"action": "admin_drive", "drive_file": "1 TiB"}, http.StatusForbidden)
	post(owner, "/-/admin/config/drive", map[string]string{"file": "1 TiB"}, http.StatusForbidden)
	post(owner, "/-/admin/users/2/drive", map[string]string{"drive_file": "1 TiB"}, http.StatusForbidden)
	assert.Zero(t, unittest.GetCount(t, &anorak_model.DriveLimit{}))

	post(admin, "/-/admin/config", map[string]string{"key": "anorak_drive.max_file_size", "value": "0"}, http.StatusBadRequest)
	post(admin, "/-/admin/config", map[string]string{"key": "anorak_drive.shares_smb", "value": "false"}, http.StatusOK)
	assert.False(t, setting.Config().AnorakDrive.SharesSMB.Value(t.Context()), "the shares switches save from the generic form")
	shares := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/config/settings"), http.StatusOK).Body)
	assert.False(t, shares.Find(`input[data-config-dyn-key="anorak_drive.shares_smb"]`).Is(":checked"))
	assert.True(t, shares.Find(`input[data-config-dyn-key="anorak_drive.shares_folder"]`).Is(":checked"))
	assert.NotContains(t, shares.Find(".help").Text(), "Coming soon", "Drives on shares are on")
	post(admin, "/-/admin/config", map[string]string{"key": "anorak_drive.shares_smb", "value": "true"}, http.StatusOK)
	page := NewHTMLParser(t, admin.MakeRequest(t, NewRequestWithValues(t, "POST", "/-/admin/config/drive", map[string]string{"file": "2 KiB", "space": "lots"}), http.StatusOK).Body)
	assert.Contains(t, page.Find(".flash-error").Text(), "lots is not a size")
	assert.Equal(t, "2 KiB", page.Find("#drive-file").AttrOr("value", ""), "what was typed stays")
	assert.Equal(t, 1, page.Find(".field.error #drive-space").Length())
	assert.False(t, setting.Config().AnorakDrive.MaxFileSize.HasValue(t.Context()), "nothing saved")
	post(admin, "/-/admin/config/drive", map[string]string{"file": "2 KiB", "space": "-1", "personal": "3 KiB"}, http.StatusSeeOther)
	assert.EqualValues(t, 2048, setting.Config().AnorakDrive.MaxFileSize.Value(t.Context()))
	assert.Equal(t, "2 KiB", NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/-/admin/config/settings"), http.StatusOK).Body).Find("#drive-file").AttrOr("value", ""))

	post(admin, "/user2/repo1/settings", map[string]string{"action": "admin_drive", "drive_file": "5", "drive_space": ""}, http.StatusSeeOther)
	post(admin, "/-/admin/users/2/drive", map[string]string{"drive_file": "", "drive_space": "-1"}, http.StatusSeeOther)
	assert.Equal(t, 2, unittest.GetCount(t, &anorak_model.DriveLimit{}))
	settings := NewHTMLParser(t, admin.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body)
	assert.Equal(t, "5", settings.Find("#drive-file").AttrOr("value", ""))
	assert.Equal(t, "-1", settings.Find("#drive-space").AttrOr("placeholder", ""), "the site's, greyed")
	assert.Zero(t, NewHTMLParser(t, owner.MakeRequest(t, NewRequest(t, "GET", "/user2/repo1/settings"), http.StatusOK).Body).Find("#drive-file").Length(), "site admins only")

	refused := docsUpload(t, owner, "/user2/repo1", "", "big.txt", []byte("123456"), 0, http.StatusBadRequest)
	assert.Contains(t, refused.ErrorMessage, "5 B")
	docsUpload(t, owner, "/user2/repo1", "", "fits.txt", []byte("12345"), 0, http.StatusOK)
}
