// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// savedBundle is a bundle of work the mirror doesn't have, made in a repository of its own as a host exports one,
// holding the refs refs names there, and the save the server would answer for it. unsafe adds a tree entry named
// .git, which no worktree can hold.
func savedBundle(t *testing.T, id int64, unsafe bool) ([]byte, agent.SavedWorkMetadata) {
	t.Helper()
	dir := t.TempDir()
	sh(t, dir, "git", "init", "--quiet", "-b", "main")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "saved.txt"), []byte("saved on the server as "+strconv.FormatInt(id, 10)+"\n"), 0o644))
	sh(t, dir, "git", "add", "saved.txt")
	sh(t, dir, "git", "commit", "--quiet", "-m", "saved")
	head := sh(t, dir, "git", "rev-parse", "HEAD")
	sh(t, dir, "git", "update-ref", "refs/anorak/saved/task-3/1", head)
	sh(t, dir, "git", "update-ref", "refs/heads/topic", head)
	names := []string{"refs/heads/topic", "refs/anorak/saved/task-3/1"}
	if unsafe {
		blob := sh(t, dir, "git", "rev-parse", "HEAD:saved.txt")
		raw, err := hex.DecodeString(blob)
		require.NoError(t, err)
		tree := filepath.Join(dir, "tree")
		require.NoError(t, os.WriteFile(tree, append([]byte("100644 .git\x00"), raw...), 0o644))
		evil := sh(t, dir, "git", "hash-object", "-t", "tree", "--literally", "-w", tree)
		sh(t, dir, "git", "update-ref", "refs/heads/topic", sh(t, dir, "git", "commit-tree", "-m", "evil", evil))
	}
	sh(t, dir, "git", "-c", "pack.allowPackReuse=false", "bundle", "create", "--quiet", "b", names[0], names[1])
	bundle, err := os.ReadFile(filepath.Join(dir, "b"))
	require.NoError(t, err)
	sum := sha256.Sum256(bundle)
	m := &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror}
	for _, name := range names {
		m.Refs = append(m.Refs, agent.SavedRef{Name: name, SHA: sh(t, dir, "git", "rev-parse", name)})
	}
	return bundle, agent.SavedWorkMetadata{
		SavedWork: agent.SavedWork{ID: id, Person: 2, Kind: agent.WorkspaceMirror, Reason: agent.SaveRetired, Tasks: []int64{3}, Size: int64(len(bundle)), Checksum: hex.EncodeToString(sum[:])},
		Manifest:  m,
	}
}

func importInput(t *testing.T, repo int64, meta agent.SavedWorkMetadata, bundle []byte) []byte {
	t.Helper()
	line, err := json.Marshal(ImportRequest{Repo: repo, Saved: &meta})
	require.NoError(t, err)
	return append(append(line, '\n'), bundle...)
}

// TestImportSaved imports a save into the person's mirror under its own refs, all at once, without touching the
// workspace or leaving anything behind; again changes nothing, and a ref already there at another commit refuses it.
func TestImportSaved(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	l := c.layout(c.Users["2"])
	mirror := l.mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	imported := func() string {
		return git("for-each-ref", "--format=%(objectname) %(refname)", "refs/anorak/saved/server/")
	}
	head, status := sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), sh(t, ws.Dir(), "git", "status", "--porcelain")
	bundle, meta := savedBundle(t, 42, false)
	importSave := func(input []byte) (*ImportResponse, error) {
		out, err := run(u.command(t.Context(), c.Users["2"], 2, "import"), input)
		if err != nil {
			return nil, err
		}
		var resp ImportResponse
		require.NoError(t, json.Unmarshal(out, &resp))
		return &resp, nil
	}

	resp, err := importSave(importInput(t, 7, meta, bundle))
	require.NoError(t, err)
	want := []agent.SavedRef{
		{Name: "refs/anorak/saved/server/42/heads/topic", SHA: meta.Manifest.Refs[0].SHA},
		{Name: "refs/anorak/saved/server/42/anorak/saved/task-3/1", SHA: meta.Manifest.Refs[1].SHA},
	}
	assert.Equal(t, want, resp.Refs)
	assert.Equal(t, want[1].SHA+" "+want[1].Name+"\n"+want[0].SHA+" "+want[0].Name, imported())
	assert.Equal(t, "saved on the server as 42", git("show", want[0].Name+":saved.txt"))
	assert.Equal(t, head, sh(t, ws.Dir(), "git", "rev-parse", "HEAD"), "no checkout")
	assert.Equal(t, status, sh(t, ws.Dir(), "git", "status", "--porcelain"))
	left, _ := filepath.Glob(filepath.Join(l.root, "run", "import-*"))
	assert.Empty(t, left)
	tmp, _ := filepath.Glob(filepath.Join(mirror, "objects", "pack", "tmp_*"))
	assert.Empty(t, tmp, "git wrote the pack in the import's own directory")

	again, err := importSave(importInput(t, 7, meta, bundle))
	require.NoError(t, err)
	assert.Equal(t, want, again.Refs, "the same save again changes nothing")
	// refs the mirror has without their objects: the import brings the objects and keeps the refs
	lost, lostMeta := savedBundle(t, 44, false)
	for _, r := range lostMeta.Manifest.Refs {
		path := filepath.Join(mirror, filepath.FromSlash(ImportedRefPrefix(44)+strings.TrimPrefix(r.Name, "refs/")))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(r.SHA+"\n"), 0o600))
	}
	_, err = importSave(importInput(t, 7, lostMeta, lost))
	require.NoError(t, err)
	assert.Equal(t, "saved on the server as 44", git("show", "refs/anorak/saved/server/44/heads/topic:saved.txt"))

	git("update-ref", want[0].Name, base)
	before := imported()
	_, err = importSave(importInput(t, 7, meta, bundle))
	assert.ErrorContains(t, err, "isn't the save's; nothing is imported")
	assert.Equal(t, before, imported())
}

// TestImportRefused refuses a request, bundle or save the mirror can't take, and imports nothing of it: the bundle
// must be exactly the save's bytes and refs, its objects safe for a worktree, the mirror the person's, and only for
// the person the config maps now.
func TestImportRefused(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	mirror := c.layout(c.Users["2"]).mirror(7)
	bundle, meta := savedBundle(t, 43, false)
	unsafeBundle, unsafeMeta := savedBundle(t, 43, true)
	otherSum := sha256.Sum256([]byte("other"))
	for name, tc := range map[string]struct {
		input []byte
		err   string
	}{
		"checksum": {importInput(t, 7, func() agent.SavedWorkMetadata {
			m := meta
			m.Checksum = hex.EncodeToString(otherSum[:])
			return m
		}(), bundle), "its checksum differs"},
		"short": {importInput(t, 7, meta, bundle[:len(bundle)-10]), "the bundle ended after"},
		"extra": {importInput(t, 7, meta, append(bytes.Clone(bundle), 'x')), "more than the bundle follows"},
		"refs": {importInput(t, 7, func() agent.SavedWorkMetadata {
			m := meta
			m.Manifest = &agent.SaveManifest{Version: agent.SaveManifestVersion, Kind: agent.WorkspaceMirror, Refs: []agent.SavedRef{{Name: "refs/heads/other", SHA: meta.Manifest.Refs[0].SHA}, meta.Manifest.Refs[1]}}
			return m
		}(), bundle), "aren't its manifest's"},
		"manifest": {importInput(t, 7, func() agent.SavedWorkMetadata {
			m := meta
			m.Manifest = &agent.SaveManifest{Version: 9, Kind: agent.WorkspaceMirror, Refs: meta.Manifest.Refs}
			return m
		}(), bundle), "the save's manifest"},
		"no mirror":   {importInput(t, 8, meta, bundle), "no mirror of the repo"},
		"unsafe tree": {importInput(t, 7, unsafeMeta, unsafeBundle), "the save's objects"},
		"too long":    {bytes.Repeat([]byte("a"), agent.MaxSavedWorkMetadataBytes+128*1024), "too long"},
	} {
		_, err := run(u.command(t.Context(), c.Users["2"], 2, "import"), tc.input)
		assert.ErrorContains(t, err, tc.err, name)
	}
	assert.Empty(t, sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref", "refs/anorak/saved/server/"), "nothing is imported")

	me, err := user.Current()
	require.NoError(t, err)
	uid, err := strconv.Atoi(me.Uid)
	require.NoError(t, err)
	_, err = run(u.historical(t.Context(), me.Username, uid, "import"), importInput(t, 7, meta, bundle))
	assert.ErrorContains(t, err, "only for probe, settle, export, remove, added, inventory, terminal-close, processes, app-forget and app-output", "never for an OS user a record names")
	assert.NotContains(t, sh(t, mirror, "git", "--git-dir="+mirror, "for-each-ref"), "server/43")
}

// TestUnixUserImportSavedWork fetches a save into the spool, under its reservation, and imports it for the lease
// whose workspace is ready; a lease the workspace isn't held for is refused before anything is fetched, and neither a
// failed fetch nor a refused reservation imports anything or leaves the spool's copy.
func TestUnixUserImportSavedWork(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, c := testSandbox(t, nil)
	spool := filepath.Join(t.TempDir(), "spool")
	u.KeepSavesIn(spool, 0, 0)
	l := lease(cloneURL, base, true)
	l.Attempt, l.Gen = "01a1eb52-d2a5-71c2-82d5-86848515dcd9", 3
	prepare(t, u, l)
	mirror := c.layout(c.Users["2"]).mirror(7)
	bundle, meta := savedBundle(t, 45, false)
	fetches := 0
	fetch := func(w io.Writer) (*agent.SavedWorkMetadata, error) {
		fetches++
		if d, ok := w.(runner.SizeDeclared); ok {
			if err := d.Declared(meta.Size); err != nil {
				return nil, err
			}
		}
		if _, err := w.Write(bundle); err != nil {
			return nil, err
		}
		return &meta, nil
	}
	staged := func() []os.DirEntry {
		entries, _ := os.ReadDir(filepath.Join(spool, "imports"))
		return entries
	}

	refs, err := u.ImportSavedWork(t.Context(), l, fetch)
	require.NoError(t, err)
	assert.Len(t, refs, 2)
	assert.Equal(t, "saved on the server as 45", sh(t, mirror, "git", "--git-dir="+mirror, "show", ImportedRefPrefix(45)+"heads/topic:saved.txt"))
	assert.Empty(t, staged())

	stale := *l
	stale.Gen = 4
	_, err = u.ImportSavedWork(t.Context(), &stale, fetch)
	require.ErrorContains(t, err, "isn't ready for it")
	assert.Equal(t, 1, fetches, "refused before fetching")

	// an import waiting for the mirror's lock stops with its attempt, and holds no spool room meanwhile
	release := u.lockOf(exportLock{OSUser: c.Users["2"], Repo: 7})
	ctx, cancel := context.WithCancel(t.Context())
	fetched, done := make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := u.ImportSavedWork(ctx, l, func(w io.Writer) (*agent.SavedWorkMetadata, error) {
			defer close(fetched)
			return fetch(w)
		})
		done <- err
	}()
	<-fetched
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(10 * time.Second):
		require.FailNow(t, "the import waited on after it was stopped")
	}
	assert.Empty(t, staged())
	u.saves.mu.Lock()
	assert.Zero(t, u.saves.reserved, "its reservation went with it")
	u.saves.mu.Unlock()
	release()

	cut := errors.New("cut before its end")
	_, err = u.ImportSavedWork(t.Context(), l, func(w io.Writer) (*agent.SavedWorkMetadata, error) { return nil, cut })
	require.ErrorIs(t, err, cut)
	u.saves.free = func(string) (int64, error) { return 10, nil }
	_, err = u.ImportSavedWork(t.Context(), l, fetch)
	require.ErrorIs(t, err, errSpoolFull)
	assert.Empty(t, staged())
}
