// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func names(list []Entry) []string {
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Name)
	}
	return out
}

// TestFolderPlace: writes are whole or not at all, CreateOnly and tokens guard every change, and nothing reaches
// outside the folder.
func TestFolderPlace(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	p, err := OpenFolder(dir, []string{"/etc"})
	require.NoError(t, err)
	defer p.Close()

	e, err := p.Write(ctx, "a.txt", strings.NewReader("one"), 10, CreateOnly, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(3), e.Token.Size)
	assert.NotEmpty(t, e.Token.FileID)
	_, err = p.Write(ctx, "a.txt", strings.NewReader("two"), 10, CreateOnly, nil)
	assert.ErrorIs(t, err, ErrExists)

	e2, err := p.Write(ctx, "a.txt", strings.NewReader("two!"), 10, Replace, &e.Token)
	require.NoError(t, err)
	assert.NotEqual(t, e.Token, e2.Token, "a write changes the token")
	_, err = p.Write(ctx, "a.txt", strings.NewReader("three"), 10, Replace, &e.Token)
	assert.ErrorIs(t, err, ErrChanged, "a stale token")
	assert.ErrorIs(t, p.Remove(ctx, "a.txt", &e.Token), ErrChanged)
	assert.ErrorIs(t, p.Rename(ctx, "a.txt", "b.txt", CreateOnly, &e.Token), ErrChanged)
	_, err = p.Write(ctx, "a.txt", strings.NewReader("three"), 10, Replace, nil)
	assert.ErrorIs(t, err, ErrOther, "a replace needs a version")
	assert.ErrorIs(t, p.Remove(ctx, "a.txt", nil), ErrOther)
	assert.ErrorIs(t, p.Rename(ctx, "a.txt", "b.txt", CreateOnly, nil), ErrOther)

	_, err = p.Write(ctx, "big.txt", strings.NewReader("12345"), 3, CreateOnly, nil)
	assert.ErrorIs(t, err, ErrTooLarge)
	list, err := p.List(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, []string{"a.txt"}, names(list), "no temp file is left")

	require.NoError(t, p.Mkdir(ctx, "docs"))
	assert.ErrorIs(t, p.Mkdir(ctx, "docs"), ErrExists)
	b, err := p.Write(ctx, "docs/b.txt", strings.NewReader("b"), -1, CreateOnly, nil)
	require.NoError(t, err)
	assert.ErrorIs(t, p.Rename(ctx, "a.txt", "docs/b.txt", CreateOnly, &e2.Token), ErrExists)
	assert.Equal(t, "b", readAll(t, p, "docs/b.txt"), "a refused rename keeps the target")
	require.NoError(t, p.Rename(ctx, "a.txt", "docs/a.txt", CreateOnly, &e2.Token))
	assert.Equal(t, "two!", readAll(t, p, "docs/a.txt"))
	assert.ErrorIs(t, p.RemoveDir(ctx, "docs"), ErrOther, "not empty")
	moved, err := p.Stat(ctx, "docs/a.txt")
	require.NoError(t, err)
	require.NoError(t, p.Remove(ctx, "docs/a.txt", &moved.Token))
	require.NoError(t, p.Remove(ctx, "docs/b.txt", &b.Token))
	require.NoError(t, p.RemoveDir(ctx, "docs"))

	_, err = p.List(ctx, "missing")
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = p.Stat(ctx, "../x")
	assert.ErrorIs(t, err, ErrOther)

	outside := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "secret"), []byte("s"), 0o600))
	require.NoError(t, os.Symlink(filepath.Join(outside, "secret"), filepath.Join(dir, "link")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "out")))
	link, err := p.Stat(ctx, "link")
	require.NoError(t, err)
	assert.Equal(t, KindLink, link.Kind)
	_, _, err = p.Open(ctx, "link")
	assert.ErrorIs(t, err, ErrNotFound, "a link isn't opened")
	_, err = p.List(ctx, "out")
	require.Error(t, err, "a link out of the folder isn't followed")
	_, _, err = p.Open(ctx, "out/secret")
	require.Error(t, err)
	_, err = p.Write(ctx, "out/new", strings.NewReader("x"), -1, CreateOnly, nil)
	require.Error(t, err)
	_, err = os.Stat(filepath.Join(outside, "new"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	c, err := p.Write(ctx, "c.txt", strings.NewReader("c"), -1, CreateOnly, nil)
	require.NoError(t, err)
	require.Error(t, p.Rename(ctx, "c.txt", "out/c.txt", CreateOnly, &c.Token), "a link folder as the target")
	_, err = os.Stat(filepath.Join(outside, "c.txt"))
	assert.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, p.Remove(ctx, "c.txt", &c.Token))

	r := Test(ctx, p)
	require.NoError(t, r.Err)
	assert.True(t, r.Reached)
	assert.True(t, r.CanWrite)
	assert.Zero(t, r.Files+r.Folders, "links are neither files nor folders")
	list, err = p.List(ctx, "")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"link", "out"}, names(list), "the test file is gone")
}

func readAll(t *testing.T, p Place, name string) string {
	f, _, err := p.Open(t.Context(), name)
	require.NoError(t, err)
	defer f.Close()
	b, err := io.ReadAll(f)
	require.NoError(t, err)
	return string(b)
}

// TestCheckFolder: a folder on the server is absolute, exists, and neither is in nor holds a protected path, links
// resolved; "/" only refuses itself.
func TestCheckFolder(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	require.NoError(t, os.MkdirAll(filepath.Join(data, "x"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "nas"), 0o755))
	require.NoError(t, os.Symlink(data, filepath.Join(dir, "alias")))
	protected := []string{"/", data}

	for _, bad := range []string{dir, data, filepath.Join(data, "x"), filepath.Join(dir, "alias"), "relative/path", filepath.Join(dir, "missing"), "/"} {
		_, err := CheckFolder(bad, protected)
		assert.Error(t, err, bad)
	}
	_, err := CheckFolder(filepath.Join(dir, "missing"), protected)
	assert.ErrorContains(t, err, " on "+ServerName()+", the machine Anorak runs on", "a VM's admin sees which machine to mount on")
	resolved, err := CheckFolder(filepath.Join(dir, "nas"), protected)
	require.NoError(t, err)
	assert.Equal(t, "nas", filepath.Base(resolved))
	_, err = OpenFolder(filepath.Join(dir, "alias"), protected)
	assert.ErrorIs(t, err, ErrOther, "opening checks again")
	assert.NotEmpty(t, ProtectedPaths())
}
