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
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// exportedBuild is task 1's build folder with something new in it, bound to a save whose bundle is published, and the
// receipt the server gives for it.
func exportedBuild(t *testing.T, u *UnixUser, cloneURL, base string) (runner.InventoryEntry, string, agent.SaveReceipt) {
	build, ws := boundBuild(t, u, cloneURL, base)
	require.NoError(t, os.WriteFile(filepath.Join(ws, "new.txt"), []byte("new"), 0o644))
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	save, _ := bindingOf(t, u)
	return build, ws, agent.SaveReceipt{Operation: "op-1", SavedID: 9, Checksum: save.Artifact.Checksum}
}

func savedRemoval(e runner.InventoryEntry, receipt agent.SaveReceipt) runner.RemovalInstruction {
	return runner.RemovalInstruction{Subject: e, Reason: agent.RemovalSaved, Operation: receipt.Operation, Disposition: &receipt}
}

func removalOf(t *testing.T, u *UnixUser) *Removal {
	rec, _, err := u.records.load(buildKey(t, agent.WorkspaceBuild, 1))
	require.NoError(t, err)
	return rec.Removal
}

// TestAuthorizeRemoval keeps the server's word to remove a saved folder only for its save's receipt, standing in for
// one the host lost when it matches the published bundle and blocking the save when it doesn't; a deleted repo's word
// replaces a save's, and a quarantined folder goes only for its deleted repo.
func TestAuthorizeRemoval(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	build, _, receipt := exportedBuild(t, u, cloneURL, base)
	ended, end := context.WithCancel(t.Context())
	end()
	require.ErrorIs(t, u.AuthorizeRemoval(ended, savedRemoval(build, receipt)), context.Canceled)
	assert.Nil(t, removalOf(t, u))

	other := receipt
	other.Checksum = strings.Repeat("0", 64)
	require.ErrorIs(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, other)), runner.ErrUnexpectedAnswer)
	save, blocker := bindingOf(t, u)
	require.NotNil(t, blocker)
	assert.Equal(t, agent.BlockerUploadFailed, blocker.Code)
	assert.Equal(t, SavePhaseArtifactReady, save.Phase)
	assert.Nil(t, removalOf(t, u))

	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, receipt)), "the receipt the host lost")
	save, _ = bindingOf(t, u)
	assert.Equal(t, SavePhaseReceiptDurable, save.Phase)
	assert.Equal(t, &receipt, save.Receipt)
	assert.Equal(t, &Removal{Reason: agent.RemovalSaved, Operation: "op-1", Disposition: &receipt}, removalOf(t, u))
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, receipt)), "the same word again")
	another := receipt
	another.SavedID = 10
	require.ErrorIs(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, another)), errOtherRemoval)
	assert.Equal(t, string(StateRemoving), entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild }).State)

	require.NoError(t, u.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: build, Reason: agent.RemovalRepoDeleted}))
	assert.Equal(t, agent.RemovalRepoDeleted, removalOf(t, u).Reason, "a deleted repo's word replaces a save's")
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, receipt)))
	assert.Equal(t, agent.RemovalRepoDeleted, removalOf(t, u).Reason, "and stays")

	damaged := filepath.Join(testLayout(u).root, "worktrees", ".damaged", "7-9-4")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	held := receipt
	held.Operation = "op-q"
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: buildKey(t, agent.WorkspaceBuild, 9), Gen: 4, Path: damaged, Save: &SaveBinding{
		Operation: "op-q", Phase: SavePhaseReceiptDurable, Receipt: &held,
	}}))
	quarantine := entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })
	require.Error(t, u.AuthorizeRemoval(t.Context(), savedRemoval(quarantine, held)), "a quarantined folder goes only for its deleted repo")
	_, d, err := u.records.loadDamaged(quarantine.Quarantine)
	require.NoError(t, err)
	assert.Nil(t, d.Removal)

	u2, _ := spoolSandbox(t)
	empty, _ := boundBuild(t, u2, cloneURL, base)
	nothing := agent.SaveReceipt{Operation: "op-1", Empty: true}
	require.ErrorIs(t, u2.AuthorizeRemoval(t.Context(), savedRemoval(empty, nothing)), runner.ErrSaveNotReady, "nothing sent yet")
	require.NoError(t, u2.ExportSave(t.Context(), empty, testLimits))
	require.NoError(t, u2.AuthorizeRemoval(t.Context(), savedRemoval(empty, nothing)))
	save, _ = bindingOf(t, u2)
	assert.Equal(t, SavePhaseEmptyDurable, save.Phase)
}

// TestFinishRemoval removes a folder only on the word its record keeps, once its OS user is still that account and its
// programs are gone, also after a crash removed the folder but not its record, and its save's bundle with it; a
// mirror goes once no workspace or quarantined folder of its scope is left. A start leaves the word to its removal.
func TestFinishRemoval(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws, receipt := exportedBuild(t, u, cloneURL, base)
	journalDir := filepath.Join(t.TempDir(), "retirement")
	require.NoError(t, u.JournalRetirement(journalDir)) // a retiring host's account of what goes
	assert.DirExists(t, filepath.Join(journalDir, "gone"), "made before anything goes")
	require.NoError(t, u.SaveReceived(t.Context(), build, receipt))
	require.ErrorIs(t, u.FinishRemoval(t.Context(), build), runner.ErrSaveNotReady, "no word yet")
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(build, receipt)))
	save, _ := bindingOf(t, u)
	retained := u.saves.retained
	require.Positive(t, retained)

	l := testLayout(u)
	damaged := filepath.Join(l.root, "worktrees", ".damaged", "7-9-4")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	require.NoError(t, u.records.saveDamaged(&Damaged{Key: buildKey(t, agent.WorkspaceBuild, 9), Gen: 4, Path: damaged}))
	quarantine := entry(t, u, func(e runner.InventoryEntry) bool { return e.Quarantine != "" })
	mirror := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	require.NoError(t, u.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: mirror, Reason: agent.RemovalRepoDeleted}))
	require.NoError(t, u.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: quarantine, Reason: agent.RemovalRepoDeleted}))
	removals, err := u.Removals()
	require.NoError(t, err)
	assert.Len(t, removals, 3)
	require.ErrorIs(t, u.FinishRemoval(t.Context(), mirror), runner.ErrSaveNotReady, "its workspace and quarantined folder are left")

	_, err = u.Reconcile(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, removalOf(t, u), "a start leaves it to its removal")

	restore := test.MockVariableValue(&lookupUser, func(string) (*user.User, error) { return nil, user.UnknownUserError("gone") })
	require.ErrorIs(t, u.FinishRemoval(t.Context(), build), runner.ErrSaveNotReady)
	restore()
	rec, _, err := u.records.load(entryKey(build))
	require.NoError(t, err)
	assert.Equal(t, agent.BlockerAccountUnavailable, rec.Blocker.Code)
	assert.DirExists(t, ws, "kept while its account is gone")

	require.NoError(t, os.RemoveAll(ws)) // as a crash after the launcher removed it leaves it
	require.NoError(t, u.FinishRemoval(t.Context(), build))
	_, has, err := u.records.load(entryKey(build))
	require.NoError(t, err)
	assert.False(t, has)
	assert.NoDirExists(t, filepath.Join(dir, save.Operation))
	assert.Equal(t, retained-save.Artifact.Size, u.saves.retained, "its bundle off the budget")

	require.NoError(t, u.FinishRemoval(t.Context(), quarantine))
	assert.NoDirExists(t, damaged)
	require.NoError(t, u.FinishRemoval(t.Context(), mirror))
	assert.NoDirExists(t, l.mirror(7))
	entries, err := u.Inventory()
	require.NoError(t, err)
	assert.Empty(t, entries)

	tombstones, err := u.Tombstones()
	require.NoError(t, err)
	byIdentity := map[agent.InventoryIdentity]runner.Tombstone{}
	for _, ts := range tombstones {
		byIdentity[ts.Entry.Identity()] = ts
	}
	require.Len(t, byIdentity, 3, "each record that went left its tombstone")
	assert.Equal(t, agent.BasisSaved, byIdentity[build.Identity()].Basis)
	assert.Equal(t, &receipt, byIdentity[build.Identity()].Disposition, "with the receipt it went on")
	assert.Equal(t, agent.BasisRepoDeleted, byIdentity[quarantine.Identity()].Basis)
	assert.Equal(t, agent.BasisRepoDeleted, byIdentity[mirror.Identity()].Basis)
	accounts, err := (&journal{dir: journalDir}).accounts()
	require.NoError(t, err)
	assert.Contains(t, accounts, build.OSUser, "its account is remembered for the last survey")
	for id := range byIdentity {
		require.NoError(t, u.DropTombstone(id))
	}
	tombstones, err = u.Tombstones()
	require.NoError(t, err)
	assert.Empty(t, tombstones)

	u2, _ := testSandbox(t, nil)
	running, _ := prepare(t, u2, lease(cloneURL, base, true))
	p, err := running.Start(t.Context(), io.Discard, "sh", "-c", "echo started; exec sleep 300")
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "started\n", line)
	held := entry(t, u2, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u2.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: held, Reason: agent.RemovalRepoDeleted}))
	require.ErrorIs(t, u2.FinishRemoval(t.Context(), held), runner.ErrSaveNotReady, "its program still runs")
	require.NoError(t, p.Stop())
	_ = p.Wait()
	require.NoError(t, u2.FinishRemoval(t.Context(), held))
	assert.NoDirExists(t, running.Dir())
}

// TestCleanupRepoDeletedBound keeps a deleted repo's word on a bound folder's record for its removal, which takes the
// save's bundle along, and a deleted repo's last workspace takes its quarantined folders' bundles along.
func TestCleanupRepoDeletedBound(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, dir := spoolSandbox(t)
	build, ws, _ := exportedBuild(t, u, cloneURL, base)
	saved, err := u.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: build.WorkspaceReport, Reason: agent.RemovalRepoDeleted})
	require.NoError(t, err)
	assert.Empty(t, saved)
	assert.DirExists(t, ws, "removed by its kept word, beside the save's steps")
	assert.Equal(t, &Removal{Reason: agent.RemovalRepoDeleted}, removalOf(t, u))
	require.NoError(t, u.FinishRemoval(t.Context(), build))
	assert.NoDirExists(t, ws)
	assert.NoDirExists(t, filepath.Join(dir, "op-1"))
	assert.Zero(t, u.saves.retained)

	u2, dir2 := spoolSandbox(t)
	prepare(t, u2, lease(cloneURL, base, true))
	l := testLayout(u2)
	damaged := filepath.Join(l.root, "worktrees", ".damaged", "7-9-4")
	require.NoError(t, os.MkdirAll(damaged, 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(dir2, "op-q"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir2, "op-q", "bundle"), []byte("abc"), 0o600))
	u2.saves.keep(3)
	require.NoError(t, u2.records.saveDamaged(&Damaged{Key: buildKey(t, agent.WorkspaceBuild, 9), Gen: 4, Path: damaged, Save: &SaveBinding{
		Operation: "op-q", Phase: SavePhaseArtifactReady, Artifact: &SaveArtifact{File: filepath.Join("op-q", "bundle"), Size: 3},
	}}))
	last := entry(t, u2, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u2.JournalRetirement(filepath.Join(t.TempDir(), "retirement")))
	_, err = u2.Cleanup(t.Context(), agent.WorkspaceRemoval{WorkspaceReport: last.WorkspaceReport, Reason: agent.RemovalRepoDeleted})
	require.NoError(t, err)
	assert.NoDirExists(t, damaged)
	assert.NoDirExists(t, filepath.Join(dir2, "op-q"))
	assert.Zero(t, u2.saves.retained)
	tombstones, err := u2.Tombstones()
	require.NoError(t, err)
	require.Len(t, tombstones, 3, "the workspace, its quarantined folder and the mirror")
	for _, ts := range tombstones {
		assert.Equal(t, agent.BasisRepoDeleted, ts.Basis, "what goes with a deleted repo's last workspace goes as the repo's, a pending save or not")
	}
}

// TestJournalAttachesBetweenRemovals never lets a record go while the journal attaches: either it went before, and the
// journal never knew it, or after, with its tombstone.
func TestJournalAttachesBetweenRemovals(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	// whether it finishes while held: a short wait can only miss a broken lock, never fail a working one
	settled := func(done <-chan error) bool {
		select {
		case err := <-done:
			require.NoError(t, err)
			return true
		case <-time.After(100 * time.Millisecond):
			return false
		}
	}

	u.records.drop.RLock() // a record going
	attached := make(chan error, 1)
	go func() { attached <- u.JournalRetirement(filepath.Join(t.TempDir(), "retirement")) }()
	assert.False(t, settled(attached), "the journal waits for the record to go")
	u.records.drop.RUnlock()
	require.NoError(t, <-attached) // its synced writes may take long on a busy machine

	u.records.drop.Lock() // the journal attaching
	removed := make(chan error, 1)
	go func() { removed <- u.records.remove(key) }()
	assert.False(t, settled(removed), "the record waits for the journal")
	u.records.drop.Unlock()
	require.NoError(t, <-removed)
	tombstones, err := u.Tombstones()
	require.NoError(t, err)
	assert.Len(t, tombstones, 1, "gone after the journal attached, with its tombstone")
}

// TestLastSurveyLooksEverywhere fails a retiring host's last survey on a sandbox still there that it can't look into,
// such as one whose account is gone, while a start's survey leaves it.
func TestLastSurveyLooksEverywhere(t *testing.T) {
	u, c := testSandbox(t, nil)
	dir := filepath.Join(t.TempDir(), "retirement")
	require.NoError(t, u.JournalRetirement(dir))
	require.NoError(t, (&journal{dir: dir}).remember("anorak-gone"))
	root := c.layout("anorak-gone").root
	require.NoError(t, os.MkdirAll(root, 0o700))
	defer test.MockVariableValue(&lookupUser, func(name string) (*user.User, error) {
		if name == "anorak-gone" {
			return nil, user.UnknownUserError(name)
		}
		return user.Lookup(name)
	})()
	require.NoError(t, u.survey(t.Context(), false), "a start leaves an account it can't act as")
	require.ErrorContains(t, u.Survey(t.Context()), "can't be looked up")
	require.NoError(t, os.RemoveAll(root))
	require.NoError(t, u.Survey(t.Context()), "removed by hand")
}

// TestRemovalHoldsSaveSteps refuses every step of a save once the server's word to remove its folder is kept, and
// carries the word along when an export already under way quarantines the folder, so the quarantine still goes.
func TestRemovalHoldsSaveSteps(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	build, _ := boundBuild(t, u, cloneURL, base)
	deleted := runner.RemovalInstruction{Subject: build, Reason: agent.RemovalRepoDeleted}
	require.NoError(t, u.AuthorizeRemoval(t.Context(), deleted))
	_, err := u.DrainSave(t.Context(), build)
	require.ErrorIs(t, err, runner.ErrSaveNotReady)
	require.ErrorIs(t, u.SentTasks(t.Context(), build), runner.ErrSaveNotReady)
	require.ErrorIs(t, u.ExportSave(t.Context(), build, testLimits), runner.ErrSaveNotReady)
	_, err = u.OpenSave(t.Context(), build)
	require.ErrorIs(t, err, runner.ErrSaveNotReady)
	require.ErrorIs(t, u.SaveReceived(t.Context(), build, agent.SaveReceipt{Operation: "op-1", Empty: true}), runner.ErrSaveNotReady)
	require.ErrorIs(t, u.BlockSave(t.Context(), build, agent.BlockerOversized, "x"), runner.ErrSaveNotReady)

	u2, _ := spoolSandbox(t)
	quarantined, ws := boundBuild(t, u2, cloneURL, base)
	require.NoError(t, os.Remove(filepath.Join(ws, ".git"))) // fails validation: the export quarantines it
	defer test.MockVariableValue(&beforeExportAdmit, func() {
		require.NoError(t, u2.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: quarantined, Reason: agent.RemovalRepoDeleted}))
	})()
	require.NoError(t, u2.ExportSave(t.Context(), quarantined, testLimits))
	removals, err := u2.Removals()
	require.NoError(t, err)
	require.Len(t, removals, 1)
	require.NotEmpty(t, removals[0].Quarantine, "the word went with the quarantined folder")
	damaged := filepath.Join(testLayout(u2).root, "worktrees", ".damaged", removals[0].Quarantine)
	assert.DirExists(t, damaged)
	require.NoError(t, u2.FinishRemoval(t.Context(), removals[0]))
	assert.NoDirExists(t, damaged)
}
