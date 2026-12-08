// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func savesOf(t *testing.T, u *UnixUser) []runner.BoundSave {
	saves, err := u.Saves()
	require.NoError(t, err)
	return saves
}

// TestDrainSave freezes a workspace save's tasks only once the programs started in its folder are confirmed gone, and
// then lets them be sent; a launcher that died leaves the folder for the host's admin, and a step for another
// operation changes nothing.
func TestDrainSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", "echo started; exec sleep 300")
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "started\n", line)
	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.BindSave(t.Context(), instruction(build, "op-1")))
	build = entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	assert.Equal(t, []runner.BoundSave{{InventoryEntry: build, Reason: agent.SaveRemoved}}, savesOf(t, u))

	drained, err := u.DrainSave(t.Context(), build)
	require.NoError(t, err)
	assert.False(t, drained, "its program still runs")
	require.ErrorIs(t, u.SentTasks(t.Context(), build), runner.ErrSaveNotReady, "nothing frozen to send")
	other := build
	other.Operation = "op-2"
	_, err = u.DrainSave(t.Context(), other)
	require.ErrorIs(t, err, runner.ErrSaveNotReady)

	require.NoError(t, p.Stop())
	_ = p.Wait()
	drained, err = u.DrainSave(t.Context(), build)
	require.NoError(t, err)
	assert.True(t, drained)
	saves := savesOf(t, u)
	require.Len(t, saves, 1)
	assert.Equal(t, []int64{1}, saves[0].Tasks)
	assert.True(t, saves[0].TasksFrozen)
	assert.False(t, saves[0].TasksSent)
	ended, end := context.WithCancel(t.Context())
	end()
	require.ErrorIs(t, u.SentTasks(ended, build), context.Canceled)
	assert.False(t, savesOf(t, u)[0].TasksSent, "not once the step ended")
	require.NoError(t, u.SentTasks(t.Context(), build))
	require.NoError(t, u.SentTasks(t.Context(), build), "the acknowledgement again")
	assert.True(t, savesOf(t, u)[0].TasksSent)

	u2, c := testSandbox(t, nil)
	prepare(t, u2, lease(cloneURL, base, true))
	held := entry(t, u2, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	rec, _, err := u2.records.load(entryKey(held))
	require.NoError(t, err)
	killed := strings.Repeat("0f", 16)
	execs := c.layout(c.Users["2"]).execDir()
	require.NoError(t, os.MkdirAll(execs, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(execs, killed+".lock"), []byte("running "+killed+"\n"), 0o600))
	require.NoError(t, u2.addExec(rec.Key, rec.Gen, rec.Attempt, killed))
	require.ErrorIs(t, u2.BindSave(ended, instruction(held, "op-1")), context.Canceled)
	rec, _, err = u2.records.load(rec.Key)
	require.NoError(t, err)
	assert.Nil(t, rec.Save, "no binding once the instruction ended")
	require.NoError(t, u2.BindSave(t.Context(), instruction(held, "op-1")))
	held.Operation, held.State = "op-1", string(SavePhaseDraining)
	drained, err = u2.DrainSave(t.Context(), held)
	require.NoError(t, err)
	assert.False(t, drained)
	rec, _, err = u2.records.load(rec.Key)
	require.NoError(t, err)
	assert.Equal(t, StateRecoveryRequired, rec.State)
	assert.False(t, rec.Save.TasksFrozen)
}

// TestDrainSaveBlocked keeps a save's tasks unfrozen while more tasks used the folder than a save names, and while its
// OS user is gone or another account's, clearing that once the account is back; no tasks is a frozen empty list.
func TestDrainSaveBlocked(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	build, _ := boundBuild(t, u, cloneURL, base)
	key := entryKey(build)
	update := func(fn func(*Record)) {
		rec, _, err := u.records.load(key)
		require.NoError(t, err)
		fn(rec)
		require.NoError(t, u.records.save(rec))
	}
	update(func(r *Record) {
		r.Save.Tasks, r.Save.TasksFrozen, r.Save.TasksSent, r.Tasks = nil, false, false, nil
		for i := range agent.MaxSaveTasks + 1 {
			r.Tasks = append(r.Tasks, int64(i+1))
		}
	})
	drained, err := u.DrainSave(t.Context(), build)
	require.NoError(t, err)
	assert.False(t, drained)
	save, blocker := bindingOf(t, u)
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerTooMany, blocker.Code)
	assert.False(t, save.TasksFrozen)

	update(func(r *Record) { r.Tasks, r.Blocker = nil, nil })
	restore := test.MockVariableValue(&lookupUser, func(string) (*user.User, error) { return nil, user.UnknownUserError("gone") })
	drained, err = u.DrainSave(t.Context(), build)
	require.NoError(t, err)
	assert.False(t, drained)
	save, blocker = bindingOf(t, u)
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerAccountUnavailable, blocker.Code)
	assert.False(t, save.TasksFrozen)

	restore()
	drained, err = u.DrainSave(t.Context(), build)
	require.NoError(t, err)
	assert.True(t, drained)
	save, blocker = bindingOf(t, u)
	assert.Nil(t, blocker, "cleared once the account is back")
	assert.Empty(t, save.Tasks)
	assert.True(t, save.TasksFrozen, "an empty list, frozen")
}

// TestDrainMirrorSave freezes a mirror save's tasks only once no workspace or quarantined folder of its scope is left,
// whoever's, showing quarantined while one is.
func TestDrainMirrorSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	mirror := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	require.NoError(t, u.BindSave(t.Context(), instruction(mirror, "op-m")))
	mirror.Operation, mirror.State = "op-m", string(SavePhaseDraining)
	drain := func() (bool, *agent.Blocker) {
		drained, err := u.DrainSave(t.Context(), mirror)
		require.NoError(t, err)
		m, _, err := u.records.loadMirror(entryKey(mirror).Mirror())
		require.NoError(t, err)
		return drained, m.Blocker
	}
	drained, blocker := drain()
	assert.False(t, drained, "its build folder is still there")
	assert.Nil(t, blocker)

	build := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.Remove(t.Context(), build))
	others := Key{Person: 9, OSUser: mirror.OSUser, UID: mirror.OSUID + 1, Repo: mirror.Repo, Kind: agent.WorkspaceBuild, Task: 9}
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: others, Gen: 90, Path: "/quarantined/9"}))
	drained, blocker = drain()
	assert.False(t, drained, "someone else's quarantined folder shares its paths")
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerQuarantined, blocker.Code)
	assert.Contains(t, blocker.Detail, "/quarantined/9")

	require.NoError(t, u.records.removeDamaged(others.Person, others.OSUser, others.UID, others.Repo, ""))
	require.NoError(t, u.records.save(&Record{Key: others, Gen: 91, State: StateReady}))
	drained, blocker = drain()
	assert.False(t, drained, "nor someone else's workspace")
	assert.Nil(t, blocker, "no longer quarantined")

	require.NoError(t, u.records.remove(others))
	ended, end := context.WithCancel(t.Context())
	end()
	_, err := u.DrainSave(ended, mirror)
	require.ErrorIs(t, err, context.Canceled)
	ending, endNow := context.WithCancel(t.Context())
	restore := test.MockVariableValue(&lookupUser, func(name string) (*user.User, error) {
		endNow() // the gate closes while the drain checks the account
		return user.Lookup(name)
	})
	_, err = u.DrainSave(ending, mirror)
	restore()
	require.ErrorIs(t, err, context.Canceled)
	m, _, err := u.records.loadMirror(entryKey(mirror).Mirror())
	require.NoError(t, err)
	assert.False(t, m.Save.TasksFrozen, "nothing frozen once the step ended")
	drained, _ = drain()
	assert.True(t, drained)
	saves := savesOf(t, u)
	require.Len(t, saves, 1)
	assert.Equal(t, agent.WorkspaceMirror, saves[0].Kind)
	assert.Equal(t, []int64{1}, saves[0].Tasks)
	require.NoError(t, u.SentTasks(t.Context(), mirror))
}

// TestOpenSave opens a published bundle for its upload and checks it again while it is read: a bundle gone or of
// another size blocks the save with artifact_missing, and one whose bytes changed fails at its end.
func TestOpenSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws := boundBuild(t, u, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	_, err := u.OpenSave(t.Context(), build)
	require.ErrorIs(t, err, runner.ErrSaveNotReady, "nothing published yet")
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	save, _ := bindingOf(t, u)
	bundle := filepath.Join(dir, save.Artifact.File)
	published, err := os.ReadFile(bundle)
	require.NoError(t, err)

	up, err := u.OpenSave(t.Context(), build)
	require.NoError(t, err)
	assert.Equal(t, save.Artifact.Manifest, up.Manifest)
	assert.Equal(t, save.Artifact.Checksum, up.Checksum)
	assert.Equal(t, int64(len(published)), up.Size)
	read, err := io.ReadAll(up.Bundle)
	require.NoError(t, err)
	assert.Equal(t, published, read)
	require.NoError(t, up.Bundle.Close())

	changed := []byte(strings.Repeat("x", len(published)))
	require.NoError(t, os.WriteFile(bundle, changed, 0o600))
	up, err = u.OpenSave(t.Context(), build)
	require.NoError(t, err)
	_, err = io.ReadAll(up.Bundle)
	require.ErrorIs(t, err, runner.ErrArtifactChanged)
	require.NoError(t, up.Bundle.Close())

	require.NoError(t, os.WriteFile(bundle, published[:len(published)-1], 0o600))
	_, err = u.OpenSave(t.Context(), build)
	require.ErrorIs(t, err, runner.ErrSaveBlocked)
	_, blocker := bindingOf(t, u)
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerArtifactMissing, blocker.Code)

	require.NoError(t, os.Remove(bundle))
	ended, end := context.WithCancel(t.Context())
	end()
	_, err = u.OpenSave(ended, build)
	require.ErrorIs(t, err, context.Canceled)
	ending, endNow := context.WithCancel(t.Context())
	restore := test.MockVariableValue(&openBundle, func(name string) (*os.File, error) {
		endNow() // the gate closes while the bundle is looked at
		return os.Open(name)
	})
	_, err = u.OpenSave(ending, build)
	restore()
	require.ErrorIs(t, err, context.Canceled)
	_, blocker = bindingOf(t, u)
	assert.NotContains(t, blocker.Detail, "gone", "nothing recorded once the step ended")
	_, err = u.OpenSave(t.Context(), build)
	require.ErrorIs(t, err, runner.ErrSaveBlocked)
	save, blocker = bindingOf(t, u)
	assert.Contains(t, blocker.Detail, "gone")
	assert.Equal(t, SavePhaseArtifactReady, save.Phase, "where the save stands is kept")
}

// TestBlockSave records why a save waits for the host's admin, keeping when the same blocker began and the detail
// within its bound.
func TestBlockSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	build, _ := boundBuild(t, u, cloneURL, base)
	require.NoError(t, u.BlockSave(t.Context(), build, agent.BlockerUploadFailed, "save_conflict: one"))
	_, first := bindingOf(t, u)
	require.NotNil(t, first)
	update := func(since int64) {
		rec, _, err := u.records.load(entryKey(build))
		require.NoError(t, err)
		rec.Blocker.Since = since
		require.NoError(t, u.records.save(rec))
	}
	update(1)
	require.NoError(t, u.BlockSave(t.Context(), build, agent.BlockerUploadFailed, strings.Repeat("é", agent.MaxBlockerDetail)))
	_, again := bindingOf(t, u)
	assert.Equal(t, int64(1), again.Since, "the same blocker since it began")
	assert.LessOrEqual(t, len(again.Detail), agent.MaxBlockerDetail)
	assert.True(t, strings.HasPrefix(again.Detail, "é") && !strings.ContainsRune(again.Detail, '�'))
	ended, end := context.WithCancel(t.Context())
	end()
	require.ErrorIs(t, u.BlockSave(ended, build, agent.BlockerOversized, "too big"), context.Canceled)
	_, kept := bindingOf(t, u)
	assert.Equal(t, agent.BlockerUploadFailed, kept.Code, "nothing recorded once the step ended")
	require.NoError(t, u.BlockSave(t.Context(), build, agent.BlockerOversized, "too big"))
	_, other := bindingOf(t, u)
	assert.NotEqual(t, int64(1), other.Since, "another blocker begins now")
	gone := build
	gone.Gen++
	require.ErrorIs(t, u.BlockSave(t.Context(), gone, agent.BlockerOversized, "x"), runner.ErrSaveNotReady)
}

// waitingOnLock waits until a goroutine running fn blocks on one of the sandbox's locks.
func waitingOnLock(t *testing.T, fn string) {
	t.Helper()
	require.Eventually(t, func() bool {
		buf := make([]byte, 1024*1024)
		for g := range strings.SplitSeq(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "[chan send") && strings.Contains(g, ".lockOf(") && strings.Contains(g, "."+fn+"(") {
				return true
			}
		}
		return false
	}, 10*time.Second, time.Millisecond)
}

// TestSaveReceived keeps the server's receipt on a save's record only when it is the save's: a bundle's checksum the
// published one's, an empty one for a save with nothing in it. The same again changes nothing, another is refused,
// and a durable save's bundle stays in the spool across a start, counted.
func TestSaveReceived(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws := boundBuild(t, u, cloneURL, base)
	ended, end := context.WithCancel(t.Context())
	end()
	receipt := agent.SaveReceipt{Operation: "op-1", SavedID: 9}
	require.ErrorIs(t, u.SaveReceived(t.Context(), build, receipt), runner.ErrSaveNotReady, "nothing uploaded yet")
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	save, _ := bindingOf(t, u)
	receipt.Checksum = save.Artifact.Checksum

	for name, wrong := range map[string]agent.SaveReceipt{
		"another checksum":  {Operation: "op-1", SavedID: 9, Checksum: strings.Repeat("0", 64)},
		"another operation": {Operation: "op-2", SavedID: 9, Checksum: receipt.Checksum},
		"no saved work":     {Operation: "op-1", Checksum: receipt.Checksum},
		"empty":             {Operation: "op-1", Empty: true},
	} {
		require.ErrorIs(t, u.SaveReceived(t.Context(), build, wrong), runner.ErrUnexpectedAnswer, name)
	}
	require.ErrorIs(t, u.SaveReceived(ended, build, receipt), context.Canceled)
	ending, endNow := context.WithCancel(t.Context())
	unlock := u.lockScope(entryKey(build))
	result := make(chan error, 1)
	go func() { result <- u.SaveReceived(ending, build, receipt) }()
	waitingOnLock(t, "SaveReceived")
	endNow() // the gate closes while it waits for the folder's lock
	unlock()
	require.ErrorIs(t, <-result, context.Canceled)
	save, _ = bindingOf(t, u)
	assert.Equal(t, SavePhaseArtifactReady, save.Phase, "nothing kept")

	require.NoError(t, u.SaveReceived(t.Context(), build, receipt))
	require.NoError(t, u.SaveReceived(t.Context(), build, receipt), "the same again")
	require.ErrorIs(t, u.SaveReceived(t.Context(), build, agent.SaveReceipt{Operation: "op-1", SavedID: 10, Checksum: receipt.Checksum}), runner.ErrUnexpectedAnswer)
	save, _ = bindingOf(t, u)
	assert.Equal(t, SavePhaseReceiptDurable, save.Phase)
	assert.Equal(t, &receipt, save.Receipt)

	require.NoError(t, u.reconcileSpool())
	_, err := os.Stat(filepath.Join(dir, save.Artifact.File))
	require.NoError(t, err, "kept until the server says what it saved goes")
	assert.Equal(t, save.Artifact.Size, u.saves.retained)

	u2, _ := spoolSandbox(t)
	empty, _ := boundBuild(t, u2, cloneURL, base)
	require.NoError(t, u2.ExportSave(t.Context(), empty, testLimits))
	require.ErrorIs(t, u2.SaveReceived(t.Context(), empty, receipt), runner.ErrUnexpectedAnswer, "a bundle's receipt for nothing")
	require.ErrorIs(t, u2.SaveReceived(t.Context(), empty, agent.SaveReceipt{Operation: "op-1", Empty: true, SavedID: 9}), runner.ErrUnexpectedAnswer, "an empty one naming saved work")
	require.NoError(t, u2.SaveReceived(t.Context(), empty, agent.SaveReceipt{Operation: "op-1", Empty: true}))
	save, _ = bindingOf(t, u2)
	assert.Equal(t, SavePhaseEmptyDurable, save.Phase)
}
