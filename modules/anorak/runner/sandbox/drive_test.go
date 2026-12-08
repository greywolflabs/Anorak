// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDrivePut: a fetched Drive file goes into its workspace's Drive folder beside the workspace, exactly its declared
// bytes or nothing, replacing an earlier fetch, never through a link or outside the folder; the folders of gone
// workspaces are swept.
func TestDrivePut(t *testing.T) {
	l := layout{root: t.TempDir()}
	ws := l.workspace(7, agent.WorkspaceBuild, 3)
	require.NoError(t, os.MkdirAll(ws, 0o700))
	put := func(path, content string, opts ...func(*DrivePutRequest)) (*DrivePutResponse, error) {
		sum := sha256.Sum256([]byte(content))
		req := &DrivePutRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 3, Path: path, Size: int64(len(content)), SHA256: hex.EncodeToString(sum[:])}
		for _, o := range opts {
			o(req)
		}
		return l.drivePut(req, strings.NewReader(content))
	}

	resp, err := put("specs/api.pdf", "%PDF one")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(l.root, "drive", "7", "3", "specs", "api.pdf"), resp.Path)
	assert.False(t, strings.HasPrefix(resp.Path, ws+"/"), "outside the checkout")
	_, err = put("specs/api.pdf", "%PDF two")
	require.NoError(t, err)
	got, err := os.ReadFile(resp.Path)
	require.NoError(t, err)
	assert.Equal(t, "%PDF two", string(got))
	fi, err := os.Stat(resp.Path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	_, err = put("empty.txt", "")
	require.NoError(t, err)

	for _, p := range []string{"../x", "a/../../x", "/abs", "a//b", "a\\b", ""} {
		_, err := put(p, "x")
		assert.Error(t, err, p)
	}
	_, err = put("short.txt", "abc", func(r *DrivePutRequest) { r.Size = 4 })
	assert.Error(t, err, "fewer bytes than declared")
	_, err = put("bad.txt", "abc", func(r *DrivePutRequest) { r.SHA256 = strings.Repeat("0", 64) })
	assert.Error(t, err, "another checksum")
	assert.NoFileExists(t, filepath.Join(l.root, "drive", "7", "3", "bad.txt"), "nothing kept")
	_, err = put("x.txt", "x", func(r *DrivePutRequest) { r.Task = 4 })
	assert.Error(t, err, "a workspace that isn't here")

	outside := t.TempDir()
	require.NoError(t, os.Symlink(outside, filepath.Join(l.root, "drive", "7", "3", "linked")))
	_, err = put("linked/x.txt", "x")
	assert.Error(t, err, "never through a link")
	assert.NoFileExists(t, filepath.Join(outside, "x.txt"))

	// a workspace made again drops what was fetched for the one before, before any engine starts
	require.NoError(t, l.removeDriveOf(ws))
	assert.NoDirExists(t, l.driveDirOf(ws))
	_, err = put("specs/api.pdf", "%PDF three")
	require.NoError(t, err)

	// a linked repo folder is nothing the sweep goes into
	elsewhere := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(elsewhere, "5"), 0o700))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(l.root, "drive", "9")))

	plan := l.workspace(7, agent.WorkspacePlan, 3)
	require.NoError(t, os.MkdirAll(l.driveDirOf(plan), 0o700))
	l.sweepDriveDirs()
	assert.DirExists(t, l.driveDirOf(plan), "a gone workspace's recent folder may still race its remaking")
	old := time.Now().Add(-driveDirMaxAge - time.Hour)
	require.NoError(t, os.Chtimes(l.driveDirOf(plan), old, old))
	require.NoError(t, os.Chtimes(l.driveDirOf(ws), old, old))
	l.sweepDriveDirs()
	assert.DirExists(t, l.driveDirOf(ws), "its workspace is there")
	assert.NoDirExists(t, l.driveDirOf(plan), "its workspace is gone, long since")
	require.NoError(t, os.RemoveAll(ws))
	l.sweepDriveDirs()
	assert.NoDirExists(t, filepath.Join(l.root, "drive", "7"))
	assert.DirExists(t, filepath.Join(elsewhere, "5"), "the sweep didn't follow the link")
	assert.Empty(t, l.driveDirOf(filepath.Join(l.root, "elsewhere")))
}
