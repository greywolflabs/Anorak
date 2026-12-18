// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const saveToken = "anorak-save-1-secret"

func saveUpload(bundle io.Reader) *runner.SaveUpload {
	rc, ok := bundle.(io.ReadCloser)
	if !ok {
		rc = io.NopCloser(bundle)
	}
	return &runner.SaveUpload{
		Manifest: &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceBuild, Tasks: []int64{1}},
		Size:     5, Checksum: strings.Repeat("ab", 32), Bundle: rc,
	}
}

// within fails the test when fn doesn't return in time, instead of hanging it.
func within(t *testing.T, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the call didn't return")
		return nil
	}
}

// TestSaveCalls sends a save's tasks, upload and empty resolution with the host's credentials and the save token,
// the upload's manifest part before its bundle part, and an empty task list as one.
func TestSaveCalls(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "uuid", r.Header.Get(agent.RunnerUUIDHeader))
		assert.Equal(t, "Bearer token", r.Header.Get("Authorization"))
		assert.Equal(t, saveToken, r.Header.Get(agent.SaveTokenHeader))
		switch r.URL.Path {
		case agent.RunnerAPIPrefix + "/saves/op-1/tasks":
			b, _ := io.ReadAll(r.Body)
			got = append(got, r.Method+" tasks "+string(b))
			w.WriteHeader(http.StatusNoContent)
		case agent.RunnerAPIPrefix + "/saves/op-1/empty":
			got = append(got, r.Method+" empty")
			_ = json.NewEncoder(w).Encode(agent.SaveReceipt{Operation: "op-1", Empty: true})
		case agent.RunnerAPIPrefix + "/saves/op-1":
			assert.Equal(t, strings.Repeat("ab", 32), r.Header.Get(agent.SaveChecksumHeader))
			assert.Equal(t, "5", r.Header.Get(agent.SaveSizeHeader))
			mr, err := r.MultipartReader()
			require.NoError(t, err)
			for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
				b, _ := io.ReadAll(p)
				got = append(got, p.FormName()+" "+string(b))
			}
			_ = json.NewEncoder(w).Encode(agent.SaveReceipt{Operation: "op-1", SavedID: 3, Checksum: strings.Repeat("ab", 32)})
		}
	}))
	defer srv.Close()
	c := runner.NewClient(srv.URL, "uuid", "token")
	require.NoError(t, c.FreezeSaveTasks(t.Context(), "op-1", saveToken, nil))
	require.NoError(t, c.FreezeSaveTasks(t.Context(), "op-1", saveToken, []int64{1, 2}))
	receipt, err := c.UploadSave(t.Context(), "op-1", saveToken, saveUpload(strings.NewReader("hello")))
	require.NoError(t, err)
	assert.Equal(t, agent.SaveReceipt{Operation: "op-1", SavedID: 3, Checksum: strings.Repeat("ab", 32)}, *receipt)
	receipt, err = c.EmptySave(t.Context(), "op-1", saveToken)
	require.NoError(t, err)
	assert.Equal(t, agent.SaveReceipt{Operation: "op-1", Empty: true}, *receipt)
	assert.Equal(t, []string{
		`PUT tasks {"tasks":[]}`, `PUT tasks {"tasks":[1,2]}`,
		`manifest {"version":1,"kind":"build","refs":null,"tasks":[1]}`, "bundle hello",
		"POST empty",
	}, got)
}

// endless is a bundle that never ends, so only the server's answer can end its upload.
type endless struct{}

func (endless) Read(p []byte) (int, error) { return len(p), nil }

// failing is a bundle that fails after its first bytes, once after is closed when it is set.
type failing struct {
	sent  bool
	after chan struct{}
}

func (f *failing) Read(p []byte) (int, error) {
	if f.sent {
		if f.after != nil {
			<-f.after
		}
		return 0, runner.ErrArtifactChanged
	}
	f.sent = true
	return copy(p, "hel"), nil
}

// stuck is a bundle whose read after its first bytes returns only once it is released.
type stuck struct {
	sent                     bool
	reading, release, closed chan struct{}
}

func (s *stuck) Read(p []byte) (int, error) {
	if s.sent {
		close(s.reading)
		<-s.release
		return 0, io.ErrUnexpectedEOF
	}
	s.sent = true
	return copy(p, "hel"), nil
}

func (s *stuck) Close() error {
	close(s.closed)
	return nil
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type onClose struct {
	io.ReadCloser
	fn func()
}

func (b onClose) Close() error {
	defer b.fn()
	return b.ReadCloser.Close()
}

// TestSaveCallsRefused answers the server's refusal of an upload nobody reads, fails with the bundle's own error when
// the bundle can't be read, even after the server answered, follows no redirect with the token, takes no answer the
// protocol doesn't give, and stops an upload at its bound or cancellation even while a bundle read hangs; no error
// holds the token.
func TestSaveCallsRefused(t *testing.T) {
	var redirected atomic.Bool
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected.Store(true) }))
	defer elsewhere.Close()
	// toBundle reads an upload up to its bundle's first bytes, which the client sent and flushed
	toBundle := func(r *http.Request) {
		if mr, err := r.MultipartReader(); assert.NoError(t, err) {
			for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
				if p.FormName() == agent.SavePartBundle {
					_, _ = io.ReadFull(p, make([]byte, 3))
					return
				}
				_, _ = io.ReadAll(p)
			}
		}
	}
	bundleStarted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch op, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix+"/saves/"), "/"); op {
		case "hung":
			toBundle(r)
			close(bundleStarted)
			_, _ = io.Copy(io.Discard, r.Body)
		case "answered":
			toBundle(r)
			assert.NoError(t, http.NewResponseController(w).EnableFullDuplex())
			_ = json.NewEncoder(w).Encode(agent.SaveReceipt{Operation: "answered", SavedID: 9, Checksum: strings.Repeat("ab", 32)})
		case "early":
			toBundle(r)
			assert.NoError(t, http.NewResponseController(w).EnableFullDuplex()) // answer without draining the upload first
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(agent.ProtocolError{Code: "invalid_token", Message: "expired"})
		case "redirect":
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		case "login":
			_, _ = io.WriteString(w, "<html>sign in</html>")
		case "padded":
			_ = json.NewEncoder(w).Encode(agent.SaveReceipt{Operation: "padded", Empty: true})
			_, _ = io.WriteString(w, strings.Repeat(" ", 1024*1024)) // bounded, so a client reading it all can't take the host's memory
			panic(http.ErrAbortHandler)                              // and cut, so one reading past its bound fails another way
		case "slow":
			_, _ = io.Copy(io.Discard, r.Body)
		default:
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusUnprocessableEntity)
			_ = json.NewEncoder(w).Encode(agent.ProtocolError{Code: "invalid", Message: "the bundle was cut short"})
		}
	}))
	defer srv.Close()
	upload := func(c *runner.Client, operation string, bundle io.Reader) error {
		_, err := c.UploadSave(t.Context(), operation, saveToken, saveUpload(bundle))
		if err != nil {
			assert.NotContains(t, err.Error(), saveToken)
		}
		return err
	}
	c := runner.NewClient(srv.URL, "uuid", "token")

	// a transport may close the body it never read only later, here once the test ends
	busy := runner.NewClient(srv.URL, "uuid", "token")
	runner.SetSaveTransport(busy, roundTrip(func(r *http.Request) (*http.Response, error) {
		t.Cleanup(func() { r.Body.Close() })
		body := `{"error":"busy","message":"try again later"}`
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}))
	err := within(t, func() error { return upload(busy, "busy", endless{}) })
	e, ok := errors.AsType[*runner.APIError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, http.StatusServiceUnavailable, e.Status)
	assert.Equal(t, "busy", e.Code)

	require.ErrorIs(t, upload(c, "cut", &failing{}), runner.ErrArtifactChanged, "the bundle's own error, not the server's answer")
	read := make(chan struct{})
	early := runner.NewClient(srv.URL, "uuid", "token")
	runner.SetSaveTransport(early, roundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil {
			resp.Body = onClose{resp.Body, func() { close(read) }}
		}
		return resp, err
	}))
	require.ErrorIs(t, upload(early, "early", &failing{after: read}), runner.ErrArtifactChanged, "also once the server's answer was read")

	_, err = c.EmptySave(t.Context(), "redirect", saveToken)
	e, ok = errors.AsType[*runner.APIError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, http.StatusTemporaryRedirect, e.Status)
	err = c.FreezeSaveTasks(t.Context(), "redirect", saveToken, nil)
	e, ok = errors.AsType[*runner.APIError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, http.StatusTemporaryRedirect, e.Status)
	assert.False(t, redirected.Load(), "the token never follows a redirect")

	require.ErrorIs(t, c.FreezeSaveTasks(t.Context(), "login", saveToken, nil), runner.ErrUnexpectedAnswer, "a 200, not the 204")
	_, err = c.EmptySave(t.Context(), "login", saveToken)
	require.ErrorIs(t, err, runner.ErrUnexpectedAnswer, "a page, not a receipt")
	_, err = c.EmptySave(t.Context(), "padded", saveToken)
	require.ErrorIs(t, err, runner.ErrUnexpectedAnswer, "a receipt with more after it")

	hung := &stuck{reading: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(t.Context())
	go func() {
		<-hung.reading
		<-bundleStarted // the transport waits on the bundle's next bytes
		cancel()
	}()
	err = within(t, func() error { _, err := c.UploadSave(ctx, "hung", saveToken, saveUpload(hung)); return err })
	require.ErrorIs(t, err, context.Canceled)
	close(hung.release)
	require.NoError(t, within(t, func() error { <-hung.closed; return nil }), "closed once its read returned")

	// the server's receipt came first, as for an upload it already has, and then the bundle's read hangs
	stuckAfter := &stuck{reading: make(chan struct{}), release: make(chan struct{}), closed: make(chan struct{})}
	answeredRead := make(chan struct{})
	receiptFirst := runner.NewClient(srv.URL, "uuid", "token")
	runner.SetSaveTransport(receiptFirst, roundTrip(func(r *http.Request) (*http.Response, error) {
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err == nil {
			resp.Body = onClose{resp.Body, func() { close(answeredRead) }}
		}
		return resp, err
	}))
	ended, end := context.WithCancel(t.Context())
	go func() {
		<-answeredRead
		end()
	}()
	err = within(t, func() error {
		_, err := receiptFirst.UploadSave(ended, "answered", saveToken, saveUpload(stuckAfter))
		return err
	})
	require.ErrorIs(t, err, context.Canceled, "no receipt for an upload its cancellation cut short")
	close(stuckAfter.release)

	defer runner.SetSaveTimeouts(time.Second, 200*time.Millisecond)()
	require.ErrorIs(t, upload(c, "slow", endless{}), context.DeadlineExceeded)
}

type failingWriter struct{ err error }

func (w failingWriter) Write([]byte) (int, error) { return 0, w.err }

// writeSaved answers a fetch of saved work, cut before its closing boundary unless closed.
func writeSaved(w http.ResponseWriter, meta agent.SavedWorkMetadata, bundle []byte, closed bool) {
	mw := multipart.NewWriter(w)
	w.Header().Set("Content-Type", mw.FormDataContentType())
	w.Header().Set(agent.SaveSizeHeader, strconv.FormatInt(meta.Size, 10))
	w.Header().Set(agent.SaveChecksumHeader, meta.Checksum)
	p, _ := mw.CreateFormField(agent.SavePartMetadata)
	_ = json.NewEncoder(p).Encode(meta)
	p, _ = mw.CreateFormFile(agent.SavePartBundle, "saved.bundle")
	_, _ = p.Write(bundle)
	if closed {
		_ = mw.Close()
	}
}

// TestSavedWorkCalls lists saved work and fetches one through a lease, answering a fetched bundle only when it is
// whole: the declared bytes and checksum, the declared save's metadata, and the closing boundary.
func TestSavedWorkCalls(t *testing.T) {
	good := []byte("bundle bytes")
	sum := sha256.Sum256(good)
	meta := func(id int64) agent.SavedWorkMetadata {
		return agent.SavedWorkMetadata{
			SavedWork: agent.SavedWork{ID: id, Person: 2, Kind: agent.WorkspaceBuild, Reason: agent.SaveRetired, Tasks: []int64{3}, Size: int64(len(good)), Checksum: hex.EncodeToString(sum[:])},
			Manifest:  &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceBuild, Refs: []agent.SavedRef{{Name: "refs/heads/main", SHA: strings.Repeat("a", 40)}}},
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer token", r.Header.Get("Authorization"))
		assert.Equal(t, "7", r.URL.Query().Get("gen"))
		switch strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix+"/leases/att/saved") {
		case "":
			assert.Equal(t, "9", r.URL.Query().Get("before"))
			assert.Equal(t, "2", r.URL.Query().Get("limit"))
			_ = json.NewEncoder(w).Encode(agent.SavedWorkPage{Saves: []agent.SavedWork{meta(1).SavedWork}, Next: 1})
		case "/1":
			writeSaved(w, meta(1), good, true)
		case "/2":
			writeSaved(w, meta(2), []byte("bundle bytez"), true) // the declared size, other bytes
		case "/3":
			writeSaved(w, meta(3), good, false)
		case "/4":
			writeSaved(w, meta(4), good[:5], true)
		case "/5":
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(agent.ProtocolError{Code: "fenced", Message: "lost"})
		case "/6":
			writeSaved(w, meta(1), good, true) // another save's metadata
		case "/7":
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}
	}))
	defer srv.Close()
	c := runner.NewClient(srv.URL, "uuid", "token")
	ctx := t.Context()

	page, err := c.ListSavedWork(ctx, "att", 7, 9, 2)
	require.NoError(t, err)
	assert.Equal(t, &agent.SavedWorkPage{Saves: []agent.SavedWork{meta(1).SavedWork}, Next: 1}, page)
	var dst bytes.Buffer
	got, err := c.FetchSavedWork(ctx, "att", 7, 1, &dst)
	require.NoError(t, err)
	want := meta(1)
	assert.Equal(t, &want, got)
	assert.Equal(t, good, dst.Bytes())

	for id, wantErr := range map[int64]error{2: runner.ErrSavedWorkIntegrity, 3: runner.ErrUnexpectedAnswer, 4: runner.ErrSavedWorkIntegrity, 6: runner.ErrUnexpectedAnswer} {
		_, err := c.FetchSavedWork(ctx, "att", 7, id, io.Discard)
		assert.ErrorIs(t, err, wantErr, "save %d", id)
	}
	_, err = c.FetchSavedWork(ctx, "att", 7, 5, io.Discard)
	assert.True(t, runner.IsFenced(err), "%v", err)
	_, err = c.FetchSavedWork(ctx, "att", 7, 7, io.Discard)
	e, ok := errors.AsType[*runner.APIError](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, http.StatusTemporaryRedirect, e.Status, "a redirect isn't followed")
	full := errors.New("disk full")
	_, err = c.FetchSavedWork(ctx, "att", 7, 1, failingWriter{full})
	assert.ErrorIs(t, err, full)

	declared := &declaringWriter{}
	_, err = c.FetchSavedWork(ctx, "att", 7, 1, declared)
	require.NoError(t, err)
	assert.Equal(t, int64(len(good)), declared.size, "told the size before the bytes")
	refused := &declaringWriter{refuse: errors.New("no room")}
	_, err = c.FetchSavedWork(ctx, "att", 7, 1, refused)
	require.ErrorIs(t, err, refused.refuse)
	assert.Zero(t, refused.Len(), "nothing written once the size is refused")
}

type declaringWriter struct {
	bytes.Buffer
	size   int64
	refuse error
}

func (w *declaringWriter) Declared(size int64) error {
	w.size = size
	return w.refuse
}

// TestFetchAttachment keeps an attachment only with exactly the size its message recorded, and answers its checksum.
func TestFetchAttachment(t *testing.T) {
	content := []byte("a logo")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(content)
	}))
	defer srv.Close()
	c := runner.NewClient(srv.URL, "uuid", "token")
	var dst bytes.Buffer
	sum, err := c.FetchAttachment(t.Context(), "att", 7, "u1", int64(len(content)), &dst)
	require.NoError(t, err)
	want := sha256.Sum256(content)
	assert.Equal(t, hex.EncodeToString(want[:]), sum)
	assert.Equal(t, content, dst.Bytes())
	for _, size := range []int64{0, 3, int64(len(content)) + 1} {
		_, err := c.FetchAttachment(t.Context(), "att", 7, "u1", size, io.Discard)
		assert.ErrorIs(t, err, runner.ErrUnexpectedAnswer, size)
	}
}

// TestFetchDriveFile keeps a Drive file only when it has exactly its declared bytes and checksum and the end the server
// writes after checking the attempt's access again.
func TestFetchDriveFile(t *testing.T) {
	content := []byte("%PDF a file")
	sum := sha256.Sum256(content)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, agent.RunnerAPIPrefix+"/leases/att/docs/file", r.URL.Path)
		body, end, checksum := content, agent.DriveFileEnd, hex.EncodeToString(sum[:])
		switch r.URL.Query().Get("path") {
		case "short.pdf":
			body = content[:4]
		case "long.pdf":
			body = append(append([]byte{}, content...), 'x')
		case "other.pdf":
			body = []byte("%PDF b file")
		case "revoked.pdf":
			end = ""
		case "gone.pdf":
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(agent.ProtocolError{Code: "not_found", Message: "no such file"})
			return
		}
		h := w.Header()
		h.Set(agent.DriveFileSizeHeader, strconv.Itoa(len(content)))
		h.Set(agent.DriveFileSHA256Header, checksum)
		h.Set(agent.DriveFileRevisionHeader, "4")
		h.Set(agent.DriveFileTypeHeader, "application/pdf")
		h.Set(agent.DriveFilePathHeader, "specs%2Fa%20b.pdf")
		_, _ = w.Write(append(body, end...))
	}))
	defer srv.Close()
	c := runner.NewClient(srv.URL, "uuid", "token")

	var dst bytes.Buffer
	meta, err := c.FetchDriveFile(t.Context(), "att", 7, 0, "a.pdf", &dst)
	require.NoError(t, err)
	assert.Equal(t, &agent.DriveFileMeta{Path: "specs/a b.pdf", MediaType: "application/pdf", Revision: 4, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}, meta)
	assert.Equal(t, content, dst.Bytes())
	for _, p := range []string{"short.pdf", "long.pdf", "other.pdf", "revoked.pdf"} {
		_, err := c.FetchDriveFile(t.Context(), "att", 7, 0, p, io.Discard)
		assert.ErrorIs(t, err, runner.ErrUnexpectedAnswer, p)
	}
	_, err = c.FetchDriveFile(t.Context(), "att", 7, 0, "gone.pdf", io.Discard)
	var refused *runner.APIError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, "not_found", refused.Code)
}
