// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testLimits = agent.SaveLimits{MaxSize: 64 * 1024 * 1024, MaxObjectSize: 64 * 1024 * 1024}

// boundBuild prepares task 1's build folder, binds a save to it and marks its tasks sent, as part C does after the
// folder is drained, and answers its inventory entry.
func boundBuild(t *testing.T, u *UnixUser, cloneURL, base string) (runner.InventoryEntry, string) {
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.Error(t, u.BindSave(t.Context(), instruction(build, "..")), "an operation names one directory of the spool")
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")))
	build = entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.binding(build, func(save *SaveBinding, _ **agent.Blocker) (bool, error) {
		save.Tasks, save.TasksFrozen, save.TasksSent = []int64{1}, true, true
		return true, nil
	}))
	return build, ws.Dir()
}

func spoolSandbox(t *testing.T) (*UnixUser, string) {
	u, _ := testSandbox(t, nil)
	dir := filepath.Join(t.TempDir(), "saved-work")
	u.KeepSavesIn(dir, 0, 0)
	return u, dir
}

func bindingOf(t *testing.T, u *UnixUser) (*SaveBinding, *agent.Blocker) {
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	return rec.Save, rec.Blocker
}

// TestExportSave publishes a drained save's bundle in the spool, synced, with its manifest and checksum on the record,
// and turns a save with nothing in it empty_pending; a save whose tasks aren't sent yet isn't exported.
func TestExportSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws := boundBuild(t, u, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	save, blocker := bindingOf(t, u)
	assert.Nil(t, blocker)
	assert.Equal(t, SavePhaseArtifactReady, save.Phase)
	require.NotNil(t, save.Artifact)
	b, err := os.ReadFile(filepath.Join(dir, save.Artifact.File))
	require.NoError(t, err)
	sum := sha256.Sum256(b)
	assert.Equal(t, hex.EncodeToString(sum[:]), save.Artifact.Checksum)
	assert.Equal(t, int64(len(b)), save.Artifact.Size)
	assert.Equal(t, []int64{1}, save.Artifact.Manifest.Tasks, "the manifest names the frozen tasks")
	checkBundle(t, b, save.Artifact.Manifest)
	require.ErrorIs(t, u.ExportSave(t.Context(), build, testLimits), errSaveNotReady, "a published save isn't exported again")

	u2, _ := spoolSandbox(t)
	clean, _ := boundBuild(t, u2, cloneURL, base)
	require.NoError(t, u2.ExportSave(t.Context(), clean, testLimits))
	save, _ = bindingOf(t, u2)
	assert.Equal(t, SavePhaseEmptyPending, save.Phase, "nothing to save")
	assert.Nil(t, save.Artifact)

	u4, dir4 := spoolSandbox(t)
	old, _ := boundBuild(t, u4, cloneURL, base)
	require.NoError(t, u4.binding(old, func(save *SaveBinding, _ **agent.Blocker) (bool, error) {
		save.Operation = ".." // as a record written before operations were checked
		return true, nil
	}))
	old.Operation = ".."
	require.Error(t, u4.ExportSave(t.Context(), old, testLimits), "no step of a save whose operation names no spool directory")
	assert.NoFileExists(t, filepath.Join(filepath.Dir(dir4), "bundle"))

	u3, _ := spoolSandbox(t)
	unsent, _ := boundBuild(t, u3, cloneURL, base)
	require.NoError(t, u3.binding(unsent, func(save *SaveBinding, _ **agent.Blocker) (bool, error) {
		save.TasksSent = false
		return true, nil
	}))
	require.ErrorIs(t, u3.ExportSave(t.Context(), unsent, testLimits), errSaveNotReady)
}

// TestExportSaveRefused blocks a save, keeping it where it stands and writing nothing, when the spool has no room,
// when the bundle or one of its objects is larger than the server takes, and admits exports against the same free
// space only one at a time.
func TestExportSaveRefused(t *testing.T) {
	cloneURL, base := gitServer(t)
	for name, c := range map[string]struct {
		free   int64
		max    int64
		limits agent.SaveLimits
		code   agent.BlockerCode
	}{
		"no free space":   {free: 100, limits: testLimits, code: agent.BlockerSpoolFull},
		"over the budget": {free: 1024 * 1024 * 1024 * 1024, max: 1000, limits: testLimits, code: agent.BlockerSpoolFull},
		"bundle too big":  {free: 1024 * 1024 * 1024 * 1024, limits: agent.SaveLimits{MaxSize: 100, MaxObjectSize: 1024 * 1024}, code: agent.BlockerOversized},
		"object too big":  {free: 1024 * 1024 * 1024 * 1024, limits: agent.SaveLimits{MaxSize: 1024 * 1024 * 1024, MaxObjectSize: 10}, code: agent.BlockerOversized},
	} {
		t.Run(name, func(t *testing.T) {
			u, dir := spoolSandbox(t)
			u.saves.max = c.max
			u.saves.free = func(string) (int64, error) { return c.free, nil }
			build, ws := boundBuild(t, u, cloneURL, base)
			require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
			require.NoError(t, u.ExportSave(t.Context(), build, c.limits))
			save, blocker := bindingOf(t, u)
			require.NotNil(t, blocker)
			assert.Equal(t, c.code, blocker.Code)
			assert.Equal(t, SavePhaseDraining, save.Phase)
			files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
			assert.Empty(t, files, "nothing is left in the spool")
		})
	}

	u, _ := spoolSandbox(t)
	u.saves.reserve = 10
	u.saves.free = func(string) (int64, error) { return 10 + 150, nil }
	release, err := u.saves.admit(100)
	require.NoError(t, err)
	_, err = u.saves.admit(100)
	require.ErrorIs(t, err, errSpoolFull, "a second export can't count on the first one's room")
	release()
	_, err = u.saves.admit(100)
	require.NoError(t, err)
}

// TestReconcileSpool deletes, at startup, temporary files, a bundle exported but never published and the directories
// of operations no record names, keeps a published bundle and counts it, and blocks a save whose published bundle is
// gone or changed.
func TestReconcileSpool(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws := boundBuild(t, u, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	save, _ := bindingOf(t, u)
	write := func(rel, content string) {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, rel)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, rel), []byte(content), 0o600))
	}
	write("op-1/.tmp-123", "half")
	write("op-gone/bundle", "nobody's")
	_, err := u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir, "op-1/.tmp-123"))
	assert.NoDirExists(t, filepath.Join(dir, "op-gone"))
	assert.FileExists(t, filepath.Join(dir, save.Artifact.File))
	assert.Equal(t, save.Artifact.Size, u.saves.retained, "what is kept counts against the budget")
	_, blocker := bindingOf(t, u)
	assert.Nil(t, blocker)

	b, err := os.ReadFile(filepath.Join(dir, save.Artifact.File))
	require.NoError(t, err)
	b[len(b)/2] ^= 0xff // the same size, another checksum
	require.NoError(t, os.WriteFile(filepath.Join(dir, save.Artifact.File), b, 0o600))
	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	save, blocker = bindingOf(t, u)
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerArtifactMissing, blocker.Code)
	assert.Equal(t, SavePhaseArtifactReady, save.Phase, "never exported again")

	u2, dir2 := spoolSandbox(t)
	unpublished, ws2 := boundBuild(t, u2, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws2, "new.txt"), []byte("new"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(dir2, unpublished.Operation), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir2, unpublished.Operation, "bundle"), []byte("exported, never published"), 0o600))
	_, err = u2.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(dir2, unpublished.Operation, "bundle"), "nothing was promised: it goes")
	require.NoError(t, u2.ExportSave(t.Context(), unpublished, testLimits))
	save, _ = bindingOf(t, u2)
	assert.Equal(t, SavePhaseArtifactReady, save.Phase, "and is exported again")
}

// TestExportSaveFailures blocks a save spool_full when free space falls during even a small export or the disk
// fills, keeping where it stands; lets one call export a save while another finds it busy and then published; clears
// an earlier blocker when it finds nothing to save; records nothing for an export cut short; resolves empty a folder
// a crash left being made; and starts cleanly with no spool yet.
func TestExportSaveFailures(t *testing.T) {
	cloneURL, base := gitServer(t)
	check := func(t *testing.T, u *UnixUser, dir string) {
		save, blocker := bindingOf(t, u)
		require.NotNil(t, blocker)
		assert.Equal(t, agent.BlockerSpoolFull, blocker.Code)
		assert.Equal(t, SavePhaseDraining, save.Phase)
		files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
		assert.Empty(t, files)
	}
	t.Run("FreeSpaceFalls", func(t *testing.T) {
		u, dir := spoolSandbox(t)
		calls := 0
		u.saves.free = func(string) (int64, error) {
			calls++
			if calls == 1 {
				return 1024 * 1024 * 1024 * 1024, nil // room at admission
			}
			return 0, nil // taken by someone else since
		}
		build, ws := boundBuild(t, u, cloneURL, base)
		require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
		require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
		check(t, u, dir)
	})
	t.Run("DiskFull", func(t *testing.T) {
		u, dir := spoolSandbox(t)
		u.saves.free = func(string) (int64, error) { return 1024 * 1024 * 1024 * 1024, nil }
		defer test.MockVariableValue(&spoolWrite, func(*os.File, []byte) (int, error) { return 0, syscall.ENOSPC })()
		build, ws := boundBuild(t, u, cloneURL, base)
		require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
		require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
		check(t, u, dir)
	})
	t.Run("Overlapping", func(t *testing.T) {
		u, _ := spoolSandbox(t)
		build, ws := boundBuild(t, u, cloneURL, base)
		require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
		var second error
		defer test.MockVariableValue(&beforeExportAdmit, func() {
			beforeExportAdmit = nil
			second = u.ExportSave(t.Context(), build, testLimits)
		})()
		require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
		require.ErrorIs(t, second, errExportBusy, "a call while another exports finds it busy")
		require.ErrorIs(t, u.ExportSave(t.Context(), build, testLimits), errSaveNotReady, "and once published, not ready")
		assert.Equal(t, u.saves.retained, mustBinding(t, u).Artifact.Size, "counted once")
	})
	t.Run("EmptyClearsBlocker", func(t *testing.T) {
		u, _ := spoolSandbox(t)
		build, _ := boundBuild(t, u, cloneURL, base)
		require.NoError(t, u.block(t.Context(), build, agent.BlockerSpoolFull, "earlier"))
		require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
		save, blocker := bindingOf(t, u)
		assert.Equal(t, SavePhaseEmptyPending, save.Phase)
		assert.Nil(t, blocker)
	})
	t.Run("Cancelled", func(t *testing.T) {
		u, dir := spoolSandbox(t)
		build, ws := boundBuild(t, u, cloneURL, base)
		require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
		ctx, cancel := context.WithCancel(t.Context())
		defer test.MockVariableValue(&afterExportCheck, func() { cancel() })()
		require.ErrorIs(t, u.ExportSave(ctx, build, testLimits), context.Canceled)
		save, blocker := bindingOf(t, u)
		assert.Nil(t, blocker, "an export cut short blames nothing")
		assert.Equal(t, SavePhaseDraining, save.Phase, "and publishes nothing")
		files, _ := filepath.Glob(filepath.Join(dir, "*", "*"))
		assert.Empty(t, files)
	})
	t.Run("Creating", func(t *testing.T) {
		u, _ := spoolSandbox(t)
		ws, _ := prepare(t, u, lease(cloneURL, base, true))
		rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
		require.NoError(t, err)
		rec.State = StateCreating
		require.NoError(t, u.records.save(rec))
		require.NoError(t, os.RemoveAll(ws.Dir()))
		build := func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }
		require.NoError(t, u.BindSave(t.Context(), instruction(entry(t, u, build), "op-1")))
		e := entry(t, u, build)
		drained, err := u.DrainSave(t.Context(), e)
		require.NoError(t, err)
		require.True(t, drained, "a crash left it being made: nothing runs in it")
		require.NoError(t, u.SentTasks(t.Context(), e))
		ended, end := context.WithCancel(t.Context())
		end()
		require.ErrorIs(t, u.ExportSave(ended, e, testLimits), context.Canceled)
		save, _ := bindingOf(t, u)
		assert.Equal(t, SavePhaseDraining, save.Phase, "nothing resolved once the step ended")
		require.NoError(t, u.ExportSave(t.Context(), e, testLimits))
		save, blocker := bindingOf(t, u)
		assert.Equal(t, SavePhaseEmptyPending, save.Phase, "and nothing of the person's reached it")
		assert.Nil(t, blocker)
	})
	t.Run("NoSpoolYet", func(t *testing.T) {
		u, _ := spoolSandbox(t)
		_, err := u.Reconcile(t.Context())
		require.NoError(t, err)
	})
}

func mustBinding(t *testing.T, u *UnixUser) *SaveBinding {
	save, _ := bindingOf(t, u)
	return save
}

// TestSpoolDurability syncs an operation's directory into the spool, and the spool into its parent, on every export,
// so one whose sync failed before is synced again before anything is published; and checks free space and writes
// for one export at a time, so two never cut into the reserve together.
func TestSpoolDurability(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	build, ws := boundBuild(t, u, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	failed := errors.New("sync failed")
	var synced []string
	defer test.MockVariableValue(&syncParent, func(dir string) error {
		synced = append(synced, dir)
		if len(synced) == 1 {
			return failed
		}
		return syncDir(dir)
	})()
	require.ErrorIs(t, u.ExportSave(t.Context(), build, testLimits), failed)
	assert.Equal(t, SavePhaseDraining, mustBinding(t, u).Phase, "nothing is published")
	synced = synced[:1]
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	assert.Equal(t, []string{filepath.Dir(u.saves.dir), filepath.Dir(u.saves.dir), u.saves.dir}, synced,
		"the next export syncs the spool into its parent again, then the operation's directory into the spool")

	// two exports' writers on one spool: each write's check and the write itself run under the spool's lock, and the
	// room one write takes is gone for the next
	s := &saveSpool{dir: t.TempDir(), reserve: 10}
	room := int64(18)
	unlocked := func() bool {
		if s.mu.TryLock() {
			s.mu.Unlock()
			return true
		}
		return false
	}
	s.free = func(string) (int64, error) {
		assert.False(t, unlocked(), "free space is checked under the spool's lock")
		return room, nil
	}
	defer test.MockVariableValue(&spoolWrite, func(f *os.File, p []byte) (int, error) {
		assert.False(t, unlocked(), "the write happens under the same lock as its check")
		room -= int64(len(p))
		return f.Write(p)
	})()
	writer := func() *spoolWriter {
		f, err := os.CreateTemp(s.dir, "w")
		require.NoError(t, err)
		return &spoolWriter{f: f, s: s, limit: 1024, hash: sha256.New()}
	}
	first, second := writer(), writer()
	_, err := first.Write([]byte("chunk"))
	require.NoError(t, err)
	_, err = second.Write([]byte("chunk"))
	require.ErrorIs(t, err, errSpoolFull, "the second write would cross the reserve the first left")
	assert.Equal(t, int64(13), room)
}
