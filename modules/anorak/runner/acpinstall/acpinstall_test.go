// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlatform(t *testing.T) {
	assert.Equal(t, "linux-x86_64", platform("linux", "amd64", false))
	assert.Equal(t, "linux-aarch64-musl", platform("linux", "arm64", true))
	assert.Equal(t, "darwin-aarch64", platform("darwin", "arm64", true))
	assert.Empty(t, platform("linux", "riscv64", false))
	assert.Empty(t, platform("freebsd", "amd64", false))
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestDownload(t *testing.T) {
	body := []byte("the agent")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			_, _ = w.Write(body)
		case "/plain":
			http.Redirect(w, r, "http://example.invalid/x", http.StatusFound)
		case "/chunked":
			_ = http.NewResponseController(w).Flush() // sends no length
			_, _ = w.Write(bytes.Repeat([]byte("x"), 64))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c := srv.Client()
	c.CheckRedirect = Client().CheckRedirect
	dst := filepath.Join(t.TempDir(), "dl")

	require.NoError(t, Download(t.Context(), c, srv.URL+"/ok", sum(body), dst, 1024))
	got, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, body, got)
	require.NoError(t, os.Remove(dst))

	gone := func() {
		t.Helper()
		_, statErr := os.Stat(dst)
		assert.ErrorIs(t, statErr, fs.ErrNotExist)
	}
	err = Download(t.Context(), c, srv.URL+"/ok", sum([]byte("other")), dst, 1024)
	require.ErrorIs(t, err, ErrMismatch)
	gone()
	err = Download(t.Context(), c, srv.URL+"/ok", sum(body), dst, 4)
	require.ErrorIs(t, err, ErrTooBig)
	gone()
	err = Download(t.Context(), c, srv.URL+"/chunked", sum(body), dst, 16)
	require.ErrorIs(t, err, ErrTooBig)
	gone()
	require.ErrorContains(t, Download(t.Context(), c, srv.URL+"/plain", sum(body), dst, 1024), "not https")
	require.ErrorContains(t, Download(t.Context(), srv.Client(), srv.URL+"/plain", sum(body), dst, 1024), "not https", "also with a client that checks no redirect")
	require.ErrorContains(t, Download(t.Context(), c, srv.URL+"/missing", sum(body), dst, 1024), "404")
	require.Error(t, Download(t.Context(), c, "http://example.invalid/x", sum(body), dst, 1024))
	require.Error(t, Download(t.Context(), c, srv.URL+"/ok", "ABC", dst, 1024))
}

type tarEntry struct {
	name, link string
	typ        byte
	mode       int64
	body       string
}

func tarGz(t *testing.T, entries ...tarEntry) string {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body))}
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag != tar.TypeReg {
			h.Size = 0
		}
		require.NoError(t, tw.WriteHeader(h))
		_, err := tw.Write([]byte(e.body)[:h.Size])
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return writeTemp(t, buf.Bytes())
}

func writeTemp(t *testing.T, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "archive")
	require.NoError(t, os.WriteFile(p, b, 0o600))
	return p
}

func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	st, err := os.Lstat(p)
	require.NoError(t, err)
	return st.Mode()
}

func TestExtractAndVerify(t *testing.T) {
	archive := tarGz(t,
		tarEntry{name: "./pkg/", typ: tar.TypeDir, mode: 0o700},
		tarEntry{name: "pkg/goose", mode: 0o4750, body: "#!/bin/sh\n"},
		tarEntry{name: "pkg/README", mode: 0o600, body: "hello"},
		tarEntry{name: "pkg/lib/x.js", mode: 0o666, body: "x"},
		tarEntry{name: "bin/goose", typ: tar.TypeSymlink, link: "../pkg/goose"},
	)
	dir := t.TempDir()
	require.NoError(t, Extract(archive, dir, "./bin/goose", DefaultLimits))
	assert.Equal(t, fs.FileMode(0o755), mode(t, filepath.Join(dir, "pkg/goose")))
	assert.Equal(t, fs.FileMode(0o644), mode(t, filepath.Join(dir, "pkg/README")))
	assert.Equal(t, fs.FileMode(0o644), mode(t, filepath.Join(dir, "pkg/lib/x.js")))
	assert.Equal(t, fs.ModeDir|0o755, mode(t, filepath.Join(dir, "pkg")))
	assert.Equal(t, fs.ModeSymlink, mode(t, filepath.Join(dir, "bin/goose")).Type())

	m, err := Build(dir, 100)
	require.NoError(t, err)
	assert.Len(t, m, 7)
	require.NoError(t, Verify(dir, m))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/README"), []byte("HELLO"), 0o644))
	require.ErrorIs(t, Verify(dir, m), ErrChanged)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/README"), []byte("hello"), 0o644))
	require.NoError(t, Verify(dir, m))

	require.NoError(t, os.Chmod(filepath.Join(dir, "pkg/README"), 0o664))
	require.ErrorIs(t, Verify(dir, m), ErrChanged)
	require.NoError(t, os.Chmod(filepath.Join(dir, "pkg/README"), 0o644))

	require.NoError(t, os.WriteFile(filepath.Join(dir, "pkg/extra"), nil, 0o644))
	require.ErrorIs(t, Verify(dir, m), ErrChanged)
	require.NoError(t, os.Remove(filepath.Join(dir, "pkg/extra")))

	require.NoError(t, os.Remove(filepath.Join(dir, "bin/goose")))
	require.NoError(t, os.Symlink("../pkg/README", filepath.Join(dir, "bin/goose")))
	require.ErrorIs(t, Verify(dir, m), ErrChanged)
	require.NoError(t, os.Remove(filepath.Join(dir, "bin/goose")))
	require.ErrorIs(t, Verify(dir, m), ErrChanged)
}

func TestExtractRefuses(t *testing.T) {
	for name, entries := range map[string][]tarEntry{
		"parent":           {{name: "../evil", body: "x"}},
		"nested parent":    {{name: "a/../../evil", body: "x"}},
		"absolute":         {{name: "/etc/evil", body: "x"}},
		"link out":         {{name: "l", typ: tar.TypeSymlink, link: "../outside"}},
		"absolute link":    {{name: "l", typ: tar.TypeSymlink, link: "/etc"}},
		"through a link":   {{name: "l", typ: tar.TypeSymlink, link: "."}, {name: "l/../../evil", body: "x"}},
		"hard link":        {{name: "a", body: "x"}, {name: "b", typ: tar.TypeLink, link: "a"}},
		"device":           {{name: "d", typ: tar.TypeChar}},
		"duplicate":        {{name: "a", body: "x"}, {name: "a", body: "y"}},
		"backslash":        {{name: `a\..\..\evil`, body: "x"}},
		"file over folder": {{name: "a", body: "x"}, {name: "a/b", body: "y"}},
	} {
		t.Run(name, func(t *testing.T) {
			parent := t.TempDir()
			dir := filepath.Join(parent, "in")
			require.NoError(t, os.Mkdir(dir, 0o755))
			require.Error(t, Extract(tarGz(t, entries...), dir, "a", DefaultLimits))
			_, err := os.Lstat(filepath.Join(parent, "evil"))
			assert.ErrorIs(t, err, fs.ErrNotExist)
		})
	}
	t.Run("too many entries", func(t *testing.T) {
		archive := tarGz(t, tarEntry{name: "a", body: "x"}, tarEntry{name: "b", body: "x"})
		require.ErrorContains(t, Extract(archive, t.TempDir(), "a", Limits{Extracted: 100, Files: 1}), "more than 1 entries")
	})
	t.Run("too many bytes", func(t *testing.T) {
		archive := tarGz(t, tarEntry{name: "a", body: "12345"}, tarEntry{name: "b", body: "67890"})
		require.ErrorContains(t, Extract(archive, t.TempDir(), "a", Limits{Extracted: 8, Files: 10}), "more than 8 bytes")
	})
}

func TestExtractZipBzip2AndBare(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	h := &zip.FileHeader{Name: "goose-package/goose"}
	h.SetMode(0o755)
	w, err := zw.CreateHeader(h)
	require.NoError(t, err)
	_, _ = w.Write([]byte("#!/bin/sh\n"))
	l := &zip.FileHeader{Name: "goose"}
	l.SetMode(fs.ModeSymlink | 0o777)
	w, err = zw.CreateHeader(l)
	require.NoError(t, err)
	_, _ = w.Write([]byte("goose-package/goose"))
	out := &zip.FileHeader{Name: "out"}
	out.SetMode(fs.ModeSymlink | 0o777)
	require.NoError(t, zw.Close())
	dir := t.TempDir()
	require.NoError(t, Extract(writeTemp(t, buf.Bytes()), dir, "./goose", DefaultLimits))
	assert.Equal(t, fs.FileMode(0o755), mode(t, filepath.Join(dir, "goose-package/goose")))
	target, err := os.Readlink(filepath.Join(dir, "goose"))
	require.NoError(t, err)
	assert.Equal(t, "goose-package/goose", target)

	buf.Reset()
	zw = zip.NewWriter(&buf)
	w, err = zw.CreateHeader(out)
	require.NoError(t, err)
	_, _ = w.Write([]byte("../../etc/passwd"))
	require.NoError(t, zw.Close())
	require.ErrorContains(t, Extract(writeTemp(t, buf.Bytes()), t.TempDir(), "out", DefaultLimits), "outside its folder")

	bz, err := base64.StdEncoding.DecodeString("QlpoOTFBWSZTWXE82EEAAHh7gMqQQABoANKAACB66d4ACAggAFRGqehANAHqAeKCSo0GmjQANNBpKFxOhBXQhCH94NGObUgRMEIMI5Szjjo4TaCBIYI8cNUhA4yDcep8013Vn6irzKVqvmACL8XckU4UJBxPNhBA")
	require.NoError(t, err)
	dir = t.TempDir()
	require.NoError(t, Extract(writeTemp(t, bz), dir, "./pkg/run", DefaultLimits))
	assert.Equal(t, fs.FileMode(0o755), mode(t, filepath.Join(dir, "pkg/run")))

	dir = t.TempDir()
	require.NoError(t, Extract(writeTemp(t, []byte("\x7fELF bare program")), dir, "./bin/sigit-linux-amd64", DefaultLimits))
	assert.Equal(t, fs.FileMode(0o755), mode(t, filepath.Join(dir, "bin/sigit-linux-amd64")))
	require.Error(t, Extract(writeTemp(t, []byte("\x7fELF")), t.TempDir(), "./", DefaultLimits))
}
