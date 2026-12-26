// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package previewbrowser

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBoxFiles(t *testing.T) {
	work := t.TempDir()
	require.NoError(t, makeFileDirs(work))
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	require.NoError(t, err)
	conn := func(fd int) *net.UnixConn {
		f := os.NewFile(uintptr(fd), "files")
		defer f.Close()
		c, err := net.FileConn(f)
		require.NoError(t, err)
		uc, ok := c.(*net.UnixConn)
		require.True(t, ok)
		return uc
	}
	go ServeFiles(conn(fds[0]), work)
	files := &BoxFiles{Work: work, conn: conn(fds[1])}
	defer files.Close()

	guid := "0b7e4a52-6f5e-4a7c-9d0e-3f1c2b4a5d6e"
	require.NoError(t, os.WriteFile(filepath.Join(files.DownloadDir(), guid), []byte("a,b\n"), 0o600))
	f, err := files.Read(guid)
	require.NoError(t, err)
	b, err := io.ReadAll(f)
	f.Close()
	require.NoError(t, err)
	assert.Equal(t, "a,b\n", string(b))

	outside := filepath.Join(work, "secret")
	require.NoError(t, os.WriteFile(outside, []byte("no"), 0o600))
	link := "1b7e4a52-6f5e-4a7c-9d0e-3f1c2b4a5d6e"
	require.NoError(t, os.Symlink(outside, filepath.Join(files.DownloadDir(), link)))
	for _, g := range []string{link, "../secret", "nope", "2b7e4a52-6f5e-4a7c-9d0e-3f1c2b4a5d6e"} {
		_, err := files.Read(g)
		assert.ErrorIs(t, err, ErrNoFile, g)
	}

	dir := strings.Repeat("a", 32)
	f, err = files.Create(dir, "users.csv")
	require.NoError(t, err)
	_, err = f.WriteString("x")
	require.NoError(t, err)
	f.Close()
	got, err := os.ReadFile(files.UploadPath(dir, "users.csv"))
	require.NoError(t, err)
	assert.Equal(t, "x", string(got))
	for _, bad := range [][2]string{{dir, "users.csv"}, {dir, "../x"}, {dir, ".."}, {"../" + dir[3:], "x"}, {"A" + dir[1:], "x"}} {
		_, err := files.Create(bad[0], bad[1])
		assert.ErrorIs(t, err, ErrNoFile, bad)
	}
	require.NoError(t, os.Symlink(outside, filepath.Join(work, uploadsDir, dir, "linked")))
	_, err = files.Create(dir, "linked")
	assert.ErrorIs(t, err, ErrNoFile)

	require.NoError(t, files.RemoveUploads(dir))
	assert.NoDirExists(t, filepath.Join(work, uploadsDir, dir))
	require.NoError(t, files.RemoveDownload(guid))
	assert.NoFileExists(t, filepath.Join(files.DownloadDir(), guid))
	assert.FileExists(t, outside)
}
