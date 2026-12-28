// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProc is a process table the launcher reads instead of /proc, with procs added by addProc.
func fakeProc(t *testing.T) string {
	dir := t.TempDir()
	t.Setenv(testProcRootEnv, dir)
	return dir
}

// addProc adds a process of the test's account to a fake table, its working directory cwd; an unreadable one hides
// its open files as a program that isn't dumpable does.
func addProc(t *testing.T, root string, pid int, command, cwd string, unreadable bool) {
	dir := filepath.Join(root, strconv.Itoa(pid))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "fd"), 0o755))
	uid := strconv.Itoa(os.Getuid())
	require.NoError(t, os.WriteFile(filepath.Join(dir, "status"), []byte("Name:\t"+command+"\nUid:\t"+uid+"\t"+uid+"\t"+uid+"\t"+uid+"\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "comm"), []byte(command+"\n"), 0o644))
	for _, link := range []string{"root", "exe"} {
		require.NoError(t, os.Symlink("/", filepath.Join(dir, link)))
	}
	require.NoError(t, os.Symlink(cwd, filepath.Join(dir, "cwd")))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "maps"), []byte("55d0-55d1 r--p 00000000 08:01 123  /usr/bin/"+command+"\n"), 0o644))
	if unreadable {
		require.NoError(t, os.Chmod(filepath.Join(dir, "fd"), 0))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "fd"), 0o755) })
	}
}

// TestProcesses finds the account's programs holding a folder open by working directory, open file or mapping, a
// deleted file by its last path, and one it can't look into only when the accounts are the sandbox's own.
func TestProcesses(t *testing.T) {
	l := layout{root: t.TempDir()}
	ws := l.workspace(7, agent.WorkspaceBuild, 1)
	require.NoError(t, os.MkdirAll(ws, 0o700))
	defer func(old string) { procRoot = old }(procRoot)
	procRoot = t.TempDir()
	addProc(t, procRoot, 10, "vim", ws, false)
	addProc(t, procRoot, 11, "bash", "/tmp", false)
	require.NoError(t, os.Symlink(filepath.Join(ws, "notes.txt")+" (deleted)", filepath.Join(procRoot, "11", "fd", "3")))
	addProc(t, procRoot, 12, "less", "/tmp", false)
	require.NoError(t, os.WriteFile(filepath.Join(procRoot, "12", "maps"), []byte("7f00-7f01 r--s 00000000 08:01 9  "+filepath.Join(ws, "big.bin")+"\n"), 0o644))
	addProc(t, procRoot, 13, "ssh-agent", "/", true)
	addProc(t, procRoot, 14, "other", ws+"-not", false)
	addProc(t, procRoot, 16, "make", ws, true)     // its open files hidden, its working directory not
	addProc(t, procRoot, 17, "worker", "/", false) // its main thread exited, another still writes
	require.NoError(t, os.Remove(filepath.Join(procRoot, "17", "cwd")))
	require.NoError(t, os.Symlink(filepath.Join(ws, "out.log"), filepath.Join(procRoot, "17", "fd", "4")))
	addProc(t, procRoot, 19, "lead", "/", false) // a zombie leader, its other thread still writing
	require.NoError(t, os.Remove(filepath.Join(procRoot, "19", "cwd")))
	require.NoError(t, os.WriteFile(filepath.Join(procRoot, "19", "status"), []byte("Name:\tlead\nState:\tZ (zombie)\nUid:\t"+strconv.Itoa(os.Getuid())+"\n"), 0o644))
	addProc(t, filepath.Join(procRoot, "19", "task"), 20, "lead", ws, false)
	addProc(t, procRoot, 18, "defunct", "/", false)
	require.NoError(t, os.Remove(filepath.Join(procRoot, "18", "cwd")))
	require.NoError(t, os.WriteFile(filepath.Join(procRoot, "18", "status"), []byte("Name:\tdefunct\nState:\tZ (zombie)\nUid:\t"+strconv.Itoa(os.Getuid())+"\n"), 0o644))
	other := filepath.Join(procRoot, "15")
	addProc(t, procRoot, 15, "elsewhere", ws, false)
	require.NoError(t, os.WriteFile(filepath.Join(other, "status"), []byte("Uid:\t99999\t99999\t99999\t99999\n"), 0o644))

	resp, err := l.processes(os.Getuid(), &RemoveRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 1}, false)
	require.NoError(t, err)
	assert.Equal(t, []FoundProcess{
		{PID: 10, Command: "vim", Path: ws},
		{PID: 11, Command: "bash", Path: filepath.Join(ws, "notes.txt")},
		{PID: 12, Command: "less", Path: filepath.Join(ws, "big.bin")},
		{PID: 16, Command: "make", Path: ws},
		{PID: 17, Command: "worker", Path: filepath.Join(ws, "out.log")},
		{PID: 19, Command: "lead", Path: ws},
	}, resp.Found, "another account's and a sibling path's aren't")
	resp, err = l.processes(os.Getuid(), &RemoveRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 1}, true)
	require.NoError(t, err)
	assert.Contains(t, resp.Found, FoundProcess{PID: 13, Command: "ssh-agent"}, "strict: one it couldn't look into")
	assert.NotContains(t, resp.Found, FoundProcess{PID: 18, Command: "defunct"}, "a zombie holds nothing")
	resp, err = l.processes(os.Getuid(), &RemoveRequest{Repo: 7, Kind: agent.WorkspaceMirror}, false)
	require.NoError(t, err)
	assert.Len(t, resp.Found, 7, "a mirror spans every folder of its repository")

	procRoot = "/proc" // a real program, read from the real table
	cmd := exec.Command("sleep", "300")
	cmd.Dir = ws
	require.NoError(t, cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	resp, err = l.processes(os.Getuid(), &RemoveRequest{Repo: 7, Kind: agent.WorkspaceBuild, Task: 1}, false)
	require.NoError(t, err)
	assert.Contains(t, resp.Found, FoundProcess{PID: cmd.Process.Pid, Command: "sleep", Path: ws})
}

// TestClearFiles publishes a request once, reports a live one, moves an ended one aside to ask again, and cancels one by
// its ID.
func TestClearFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), ClearDirName)
	id := agent.InventoryIdentity{Person: 2, OSUser: "anorak-tj", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceBuild, Task: 1, Gen: 3}
	req, err := PublishClear(dir, id)
	require.NoError(t, err)
	assert.Len(t, req.Request, 32)
	again, err := PublishClear(dir, id)
	require.ErrorIs(t, err, ErrClearPending)
	assert.Equal(t, req.Request, again.Request)
	read, err := ReadClear(dir, id.Key())
	require.NoError(t, err)
	assert.Equal(t, req.Identity, read.Identity)
	require.NoError(t, CancelClear(dir, id.Key(), req.Request))
	require.NoError(t, CancelClear(dir, id.Key(), req.Request), "again changes nothing")
	assert.FileExists(t, sidePath(dir, id.Key(), req.Request, "cancel"))

	require.NoError(t, writeJSON(dir, sidePath(dir, id.Key(), req.Request, "status"), ClearStatus{Request: req.Request, Phase: ClearCancelled}))
	next, err := PublishClear(dir, id)
	require.NoError(t, err)
	assert.NotEqual(t, req.Request, next.Request)
	assert.FileExists(t, sidePath(dir, id.Key(), req.Request, "done"), "the ended request moved aside")
	reqs, statuses, err := ListClears(dir)
	require.NoError(t, err)
	require.Len(t, reqs, 1)
	assert.Equal(t, next.Request, reqs[0].Request)
	assert.Nil(t, statuses[0])

	// moving aside never touches a newer request, and finishes a move that stopped halfway
	require.NoError(t, moveAside(dir, id.Key(), req.Request))
	read, err = ReadClear(dir, id.Key())
	require.NoError(t, err)
	assert.Equal(t, next.Request, read.Request, "an older request's move leaves the newer one")
	assert.NoFileExists(t, sidePath(dir, id.Key(), next.Request, "done"))
	require.NoError(t, moveAside(dir, id.Key(), strings.Repeat("b", 32)))
	assert.FileExists(t, requestPath(dir, id.Key()), "nor does one that is gone already")
	assert.NoFileExists(t, sidePath(dir, id.Key(), strings.Repeat("b", 32), "done"))
	require.NoError(t, os.Link(requestPath(dir, id.Key()), sidePath(dir, id.Key(), next.Request, "done")))
	require.NoError(t, moveAside(dir, id.Key(), next.Request))
	assert.NoFileExists(t, requestPath(dir, id.Key()))

	require.NoError(t, os.WriteFile(requestPath(dir, strings.Repeat("0", 64)), []byte(`{"request":"`+strings.Repeat("a", 32)+`"}`), 0o600))
	_, err = ReadClear(dir, strings.Repeat("0", 64))
	require.Error(t, err, "a request whose identity isn't its name")
}

func statusOf(t *testing.T, dir string, e runner.InventoryEntry) *ClearStatus {
	req, err := ReadClear(dir, e.Identity().Key())
	require.NoError(t, err)
	require.NotNil(t, req)
	st, err := ReadClearStatus(dir, e.Identity().Key(), req.Request)
	require.NoError(t, err)
	require.NotNil(t, st)
	return st
}

// TestClearRecoveryRequired clears a folder left recovery_required: taken only once the server takes clears, asked
// about only once nothing holds it open, saved as it stands, and removed on its save's receipt.
func TestClearRecoveryRequired(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, spool := spoolSandbox(t)
	procs := fakeProc(t)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Execs = StateRecoveryRequired, []string{strings.Repeat("0f", 16)} // a launcher killed mid-turn
	require.NoError(t, u.records.save(rec))
	require.NoError(t, os.WriteFile(filepath.Join(ws.Dir(), "new.txt"), []byte("new"), 0o644))
	blocked := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.True(t, blocked.NeedsAdmin())

	dir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(dir)
	_, err = PublishClear(dir, blocked.Identity())
	require.NoError(t, err)
	clears := func(serverTakes bool) []runner.InventoryEntry {
		entries, err := u.Inventory()
		require.NoError(t, err)
		asks, err := u.Clears(t.Context(), entries, serverTakes)
		require.NoError(t, err)
		return asks
	}
	assert.Empty(t, clears(false))
	assert.Equal(t, ClearWaiting, statusOf(t, dir, blocked).Phase, "an older server")
	list, err := ReadBlockers(dir)
	require.NoError(t, err)
	assert.Equal(t, []agent.InventoryEntry{blocked}, list.Entries)

	assert.Empty(t, clears(true), "taken; asked about from the next heartbeat")
	assert.Equal(t, ClearAccepted, statusOf(t, dir, blocked).Phase)
	addProc(t, procs, 4242, "vim", ws.Dir(), false)
	assert.Empty(t, clears(true))
	assert.Equal(t, []FoundProcess{{PID: 4242, Command: "vim", Path: ws.Dir()}}, statusOf(t, dir, blocked).Found)
	require.NoError(t, os.RemoveAll(filepath.Join(procs, "4242")))
	asks := clears(true)
	want := blocked
	want.Clear = &agent.ClearRequest{Attempt: 0}
	assert.Equal(t, []runner.InventoryEntry{want}, asks)
	assert.Equal(t, ClearSaving, statusOf(t, dir, blocked).Phase)

	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-1"}))
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	saves, err := u.Saves()
	require.NoError(t, err)
	require.Len(t, saves, 1)
	assert.False(t, saves[0].Blocked, "the save's steps run despite the recovery")
	assert.Nil(t, saves[0].Blocker)
	drained, err := u.DrainSave(t.Context(), bound)
	require.NoError(t, err)
	assert.True(t, drained, "a killed launcher holds nothing once no program holds the folder open")
	require.NoError(t, u.SentTasks(t.Context(), bound))
	require.NoError(t, u.ExportSave(t.Context(), bound, testLimits))
	save, _ := bindingOf(t, u)
	require.Equal(t, SavePhaseArtifactReady, save.Phase, "saved as it stands")
	assert.True(t, save.Rechecked, "found quiet after its export")
	receipt := agent.SaveReceipt{Operation: "op-1", SavedID: 9, Checksum: save.Artifact.Checksum}
	require.NoError(t, u.SaveReceived(t.Context(), bound, receipt))
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(bound, receipt)))
	removals, err := u.Removals()
	require.NoError(t, err)
	require.Len(t, removals, 1)
	assert.False(t, removals[0].Blocked, "and its removal's")
	clears(true)
	assert.Equal(t, int64(9), statusOf(t, dir, blocked).SavedID)

	addProc(t, procs, 4243, "tail", ws.Dir(), false)
	require.ErrorIs(t, u.FinishRemoval(t.Context(), bound), runner.ErrSaveNotReady, "something holds it open at the last check")
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	assert.Nil(t, rec.Save, "the save starts over")
	assert.Nil(t, rec.Removal)
	assert.Equal(t, &ClearState{Request: rec.Clear.Request, Attempt: 1, Dropped: []string{"op-1"}}, rec.Clear)
	assert.NoDirExists(t, filepath.Join(spool, "op-1"))
	require.Error(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-1"}), "never again")
	require.NoError(t, os.RemoveAll(filepath.Join(procs, "4243")))
	asks = clears(true)
	require.Len(t, asks, 1)
	assert.Equal(t, int64(1), asks[0].Clear.Attempt)

	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-2"}))
	bound = entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	_, err = u.DrainSave(t.Context(), bound)
	require.NoError(t, err)
	require.NoError(t, u.SentTasks(t.Context(), bound))
	require.NoError(t, u.ExportSave(t.Context(), bound, testLimits))
	rec, _, err = u.records.load(key)
	require.NoError(t, err)
	rec.Save.Rechecked = false // the runner stopped between the export and its check
	require.NoError(t, u.records.save(rec))
	up, err := u.OpenSave(t.Context(), bound)
	require.NoError(t, err, "the upload checks it first")
	require.NoError(t, up.Bundle.Close())
	save, _ = bindingOf(t, u)
	assert.True(t, save.Rechecked)
	receipt = agent.SaveReceipt{Operation: "op-2", SavedID: 10, Checksum: save.Artifact.Checksum}
	require.NoError(t, u.SaveReceived(t.Context(), bound, receipt))
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(bound, receipt)))
	clears(true)
	require.NoError(t, u.FinishRemoval(t.Context(), bound))
	assert.NoDirExists(t, ws.Dir())
	assert.Empty(t, clears(true))
	st := statusOf(t, dir, blocked)
	assert.Equal(t, ClearRemoved, st.Phase)
	assert.Equal(t, int64(10), st.SavedID)
}

// TestClearRecoveryRequiredRepoDeleted removes a folder left recovery_required unsaved when its repository goes
// while it is cleared, once nothing holds it open.
func TestClearRecoveryRequiredRepoDeleted(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	procs := fakeProc(t)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	rec, _, err := u.records.load(key)
	require.NoError(t, err)
	rec.State, rec.Execs = StateRecoveryRequired, []string{strings.Repeat("0f", 16)}
	require.NoError(t, u.records.save(rec))
	blocked := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	dir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(dir)
	_, err = PublishClear(dir, blocked.Identity())
	require.NoError(t, err)
	clears := func() {
		entries, err := u.Inventory()
		require.NoError(t, err)
		_, err = u.Clears(t.Context(), entries, true)
		require.NoError(t, err)
	}
	clears()
	clears()
	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-1"}))
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.AuthorizeRemoval(t.Context(), runner.RemovalInstruction{Subject: bound, Reason: agent.RemovalRepoDeleted}))
	removals, err := u.Removals()
	require.NoError(t, err)
	require.Len(t, removals, 1)
	assert.False(t, removals[0].Blocked)

	addProc(t, procs, 4242, "vim", ws.Dir(), false)
	require.ErrorIs(t, u.FinishRemoval(t.Context(), bound), runner.ErrSaveNotReady, "held open")
	assert.Equal(t, agent.RemovalRepoDeleted, removalOf(t, u).Reason, "and kept")
	clears()
	assert.Equal(t, []FoundProcess{{PID: 4242, Command: "vim", Path: ws.Dir()}}, statusOf(t, dir, blocked).Found, "the status names it")
	require.NoError(t, os.RemoveAll(filepath.Join(procs, "4242")))
	require.NoError(t, u.FinishRemoval(t.Context(), bound))
	assert.NoDirExists(t, ws.Dir())
	clears()
	assert.Equal(t, ClearGone, statusOf(t, dir, blocked).Phase)
}

// TestClearFailedSave replaces a save its blocker stopped: the old operation dropped for good, a higher attempt, and a
// clear that ends failed when the new save is blocked again. A code a clear doesn't take ends at once.
func TestClearFailedSave(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, spool := spoolSandbox(t)
	fakeProc(t)
	build, _ := boundBuild(t, u, cloneURL, base)
	require.NoError(t, u.block(t.Context(), build, agent.BlockerExportFailed, "git failed"))
	blocked := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, os.MkdirAll(filepath.Join(spool, "op-1"), 0o700))

	dir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(dir)
	_, err := PublishClear(dir, blocked.Identity())
	require.NoError(t, err)
	clears := func() []runner.InventoryEntry {
		entries, err := u.Inventory()
		require.NoError(t, err)
		asks, err := u.Clears(t.Context(), entries, true)
		require.NoError(t, err)
		return asks
	}
	clears()
	rec, _, err := u.records.load(entryKey(blocked))
	require.NoError(t, err)
	assert.Nil(t, rec.Save)
	assert.Nil(t, rec.Blocker)
	assert.Equal(t, int64(1), rec.Clear.Attempt)
	assert.Equal(t, []string{"op-1"}, rec.Clear.Dropped)
	assert.NoDirExists(t, filepath.Join(spool, "op-1"), "its bundle went")
	asks := clears()
	require.Len(t, asks, 1)
	assert.Equal(t, int64(1), asks[0].Clear.Attempt)

	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-2"}))
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	require.NoError(t, u.block(t.Context(), bound, agent.BlockerUploadFailed, "refused"))
	assert.Empty(t, clears())
	st := statusOf(t, dir, blocked)
	assert.Equal(t, ClearFailed, st.Phase)
	assert.Contains(t, st.Detail, "upload_failed")
	rec, _, err = u.records.load(entryKey(blocked))
	require.NoError(t, err)
	assert.Equal(t, &ClearState{Attempt: 1, Dropped: []string{"op-1"}}, rec.Clear, "ended, its attempt kept for the next")

	_, err = PublishClear(dir, bound.Identity())
	require.NoError(t, err, "asked again once it ended")
	clears()
	rec, _, err = u.records.load(entryKey(blocked))
	require.NoError(t, err)
	assert.Equal(t, int64(2), rec.Clear.Attempt)
	assert.Equal(t, []string{"op-1", "op-2"}, rec.Clear.Dropped)

	spoolFull := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	spoolFull.Blocker = &agent.Blocker{Code: agent.BlockerSpoolFull}
	step, ok := ClearStep(spoolFull)
	assert.False(t, ok)
	assert.Contains(t, step, "free disk space")
}

// clearsOf runs a heartbeat's clears against a server that takes them.
func clearsOf(t *testing.T, u *UnixUser) []runner.InventoryEntry {
	t.Helper()
	entries, err := u.Inventory()
	require.NoError(t, err)
	asks, err := u.Clears(t.Context(), entries, true)
	require.NoError(t, err)
	return asks
}

func quarantined(e runner.InventoryEntry) bool { return e.Quarantine != "" }

// TestClearQuarantined clears a folder its export quarantined: saved as itself in place of the save it carried, every
// file under files/ with names git refuses escaped, its kept git metadata under admin/, HEAD and index as parents, and
// removed with that metadata only on its own save's receipt. A FIFO blocks the export until it goes and the admin asks
// again.
func TestClearQuarantined(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, spool := spoolSandbox(t)
	fakeProc(t)
	build, dir := boundBuild(t, u, cloneURL, base)
	for name, content := range map[string]string{
		"notes.txt": "notes", ".gitignore": "*.log\n", "debug.log": "ignored", "sub/.git/config": "[core]\n", "~anorak~.git": "already escaped",
		"staged.txt": "staged",
	} {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "run.sh"), []byte("#!/bin/sh\n"), 0o755))
	require.NoError(t, os.Symlink("notes.txt", filepath.Join(dir, "link")))
	sh(t, dir, "git", "add", "staged.txt")
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere\n"), 0o644)) // fails validation
	require.NoError(t, u.ExportSave(t.Context(), build, testLimits))
	q := entry(t, u, quarantined)
	assert.Equal(t, agent.BlockerQuarantined, q.Blocker.Code)
	assert.Equal(t, "op-1", q.Operation, "it carries the workspace's save")
	_, ok := ClearStep(q)
	require.True(t, ok)

	clearDir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(clearDir)
	_, err := PublishClear(clearDir, q.Identity())
	require.NoError(t, err)
	assert.Empty(t, clearsOf(t, u))
	asks := clearsOf(t, u)
	require.Len(t, asks, 1)
	assert.Equal(t, "op-1", asks[0].Operation, "the server supersedes the save it carried")
	instruct := func(op string) runner.SaveInstruction {
		return runner.SaveInstruction{Subject: q.WorkspaceReport, Quarantine: q.Quarantine, Reason: agent.SaveCleared, Operation: op}
	}
	require.NoError(t, u.BindSave(t.Context(), instruct("op-2")))
	require.Error(t, u.BindSave(t.Context(), instruct("op-1")), "the carried save never binds again")
	bound := entry(t, u, quarantined)
	require.Equal(t, "op-2", bound.Operation)
	export := func(e runner.InventoryEntry) {
		t.Helper()
		drained, err := u.DrainSave(t.Context(), e)
		require.NoError(t, err)
		require.True(t, drained)
		require.NoError(t, u.SentTasks(t.Context(), e))
		require.NoError(t, u.ExportSave(t.Context(), e, testLimits))
	}

	_, d, err := u.records.loadDamaged(q.Quarantine)
	require.NoError(t, err)
	fifo := filepath.Join(d.Path, "pipe")
	require.NoError(t, exec.Command("mkfifo", fifo).Run())
	export(bound)
	blocked := entry(t, u, quarantined)
	require.Equal(t, agent.BlockerExportFailed, blocked.Blocker.Code)
	assert.Contains(t, blocked.Blocker.Detail, "FIFO")
	assert.Empty(t, clearsOf(t, u))
	assert.Equal(t, ClearFailed, statusOf(t, clearDir, q).Phase)
	require.NoError(t, os.Remove(fifo))
	_, err = PublishClear(clearDir, q.Identity())
	require.NoError(t, err)
	clearsOf(t, u)
	asks = clearsOf(t, u)
	require.Len(t, asks, 1)
	assert.Equal(t, int64(1), asks[0].Clear.Attempt)
	require.NoError(t, u.BindSave(t.Context(), instruct("op-3")))
	bound = entry(t, u, quarantined)
	export(bound)

	_, d, err = u.records.loadDamaged(q.Quarantine)
	require.NoError(t, err)
	save := d.ownSave()
	require.NotNil(t, save)
	require.Equal(t, SavePhaseArtifactReady, save.Phase)
	assert.True(t, save.Rechecked)
	assert.Equal(t, []string{"op-1", "op-2"}, d.Clear.Dropped)
	m := save.Artifact.Manifest
	assert.Equal(t, []agent.SnapshotRole{agent.SnapshotFiles, agent.SnapshotHead, agent.SnapshotStaged}, m.Snapshot.Roles)
	assert.Equal(t, base, m.Head)
	assert.Equal(t, []int64{1}, m.Tasks)
	mirror := testLayout(u).mirror(7)
	git := func(args ...string) string {
		return sh(t, mirror, append([]string{"git", "--git-dir=" + mirror}, args...)...)
	}
	tree := git("ls-tree", "-r", m.Snapshot.Commit)
	for _, want := range []string{
		"100644 blob .*\tfiles/notes.txt", "\tfiles/debug.log", "\tfiles/~anorak~.gitignore", "\tfiles/~anorak~~anorak~.git",
		"\tfiles/sub/~anorak~.git/config", "100755 blob .*\tfiles/run.sh", "120000 blob .*\tfiles/link", "\tadmin/index", "\tadmin/HEAD.quarantined",
	} {
		assert.Regexp(t, want, tree)
	}
	assert.Regexp(t, "\tfiles/~anorak~.git\n", tree, "the folder's own .git too, as it was")
	assert.Equal(t, "staged", git("show", m.Snapshot.Commit+"^2:staged.txt"), "the index as the staged parent")
	assert.Equal(t, base, git("rev-parse", m.Snapshot.Commit+"^1"))

	receipt := agent.SaveReceipt{Operation: "op-3", SavedID: 11, Checksum: save.Artifact.Checksum}
	require.NoError(t, u.SaveReceived(t.Context(), bound, receipt))
	carried := receipt
	carried.Operation = "op-1"
	require.Error(t, u.AuthorizeRemoval(t.Context(), savedRemoval(bound, carried)), "never on the carried save's receipt")
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(bound, receipt)))
	clearsOf(t, u)
	admin := filepath.Join(mirror, "worktrees", "1")
	assert.DirExists(t, admin)
	require.NoError(t, u.FinishRemoval(t.Context(), bound))
	assert.NoDirExists(t, d.Path)
	assert.NoDirExists(t, admin, "its kept git metadata went with it")
	assert.Empty(t, clearsOf(t, u))
	st := statusOf(t, clearDir, q)
	assert.Equal(t, ClearRemoved, st.Phase)
	assert.Equal(t, int64(11), st.SavedID)
	assert.NoDirExists(t, filepath.Join(spool, "op-1"))
}

// TestClearMovesToQuarantine carries a clear on when its folder's export quarantines it: the quarantined folder takes
// the request along, and the status follows it.
func TestClearMovesToQuarantine(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	fakeProc(t)
	build, dir := boundBuild(t, u, cloneURL, base)
	require.NoError(t, u.block(t.Context(), build, agent.BlockerExportFailed, "git failed"))
	blocked := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	clearDir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(clearDir)
	_, err := PublishClear(clearDir, blocked.Identity())
	require.NoError(t, err)
	clearsOf(t, u)
	require.Len(t, clearsOf(t, u), 1)
	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: blocked.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-2"}))
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceBuild })
	drained, err := u.DrainSave(t.Context(), bound)
	require.NoError(t, err)
	require.True(t, drained)
	require.NoError(t, u.SentTasks(t.Context(), bound))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git"), []byte("gitdir: /elsewhere\n"), 0o644))
	require.NoError(t, u.ExportSave(t.Context(), bound, testLimits))

	asks := clearsOf(t, u)
	require.Len(t, asks, 1, "the quarantined folder is asked about in its place")
	assert.NotEmpty(t, asks[0].Quarantine)
	assert.Equal(t, "op-2", asks[0].Operation)
	st := statusOf(t, clearDir, blocked)
	assert.Equal(t, ClearSaving, st.Phase)
}

// TestClearUnattributed saves a mirror no one could be told of as no one's, as the account whose sandbox holds it,
// reporting it unattributed throughout, and removes it on the receipt.
func TestClearUnattributed(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	fakeProc(t)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	require.NoError(t, u.records.remove(key))
	require.NoError(t, os.RemoveAll(ws.Dir()))
	require.NoError(t, u.records.removeMirror(key.Mirror(), ""))
	mirror := testLayout(u).mirror(7)
	sh(t, mirror, "git", "--git-dir="+mirror, "update-ref", "refs/anorak/saved/task-1/1", base)
	require.NoError(t, u.records.saveMirror(&MirrorRecord{
		MirrorKey: MirrorKey{Person: UnattributedPerson, OSUser: key.OSUser, UID: UnattributedUID, Repo: 7}, Gen: 40, State: StateReady, Tasks: []int64{1},
		Blocker: newBlocker(agent.BlockerUnattributed, "records name user 2, user 3"),
	}))
	nobody := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	_, ok := ClearStep(nobody)
	require.True(t, ok)

	clearDir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(clearDir)
	_, err := PublishClear(clearDir, nobody.Identity())
	require.NoError(t, err)
	clearsOf(t, u)
	asks := clearsOf(t, u)
	require.Len(t, asks, 1)
	assert.Contains(t, statusOf(t, clearDir, nobody).Detail, "no one's")
	inst := runner.SaveInstruction{Subject: nobody.WorkspaceReport, Reason: agent.SaveMoved, Operation: "op-9"}
	require.Error(t, u.BindSave(t.Context(), inst), "only a cleared save is no one's")
	inst.Reason = agent.SaveCleared
	require.NoError(t, u.BindSave(t.Context(), inst))
	saves, err := u.Saves()
	require.NoError(t, err)
	require.Len(t, saves, 1)
	assert.Nil(t, saves[0].Blocker, "having no person doesn't hold its save back")
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	require.NoError(t, agent.ValidateInventory([]agent.InventoryEntry{bound}), "still reported as no one's")
	drained, err := u.DrainSave(t.Context(), bound)
	require.NoError(t, err)
	require.True(t, drained)
	require.NoError(t, u.SentTasks(t.Context(), bound))
	require.NoError(t, u.ExportSave(t.Context(), bound, testLimits))
	m, _, err := u.records.loadMirror(entryKey(bound).Mirror())
	require.NoError(t, err)
	require.Equal(t, SavePhaseArtifactReady, m.Save.Phase)
	assert.Contains(t, m.Save.Artifact.Manifest.Refs, agent.SavedRef{Name: "refs/anorak/saved/task-1/1", SHA: base})

	receipt := agent.SaveReceipt{Operation: "op-9", SavedID: 12, Checksum: m.Save.Artifact.Checksum}
	require.NoError(t, u.SaveReceived(t.Context(), bound, receipt))
	clearsOf(t, u)
	require.NoError(t, u.AuthorizeRemoval(t.Context(), savedRemoval(bound, receipt)))
	require.NoError(t, u.FinishRemoval(t.Context(), bound))
	assert.NoDirExists(t, mirror)
	clearsOf(t, u)
	assert.Equal(t, ClearRemoved, statusOf(t, clearDir, nobody).Phase)
}

// TestClearTooMany saves a mirror used by more tasks, and holding more refs, than other saves name, in one cleared save
// within the higher bounds, which another host imports whole.
func TestClearTooMany(t *testing.T) {
	cloneURL, base := gitServer(t)
	u, _ := spoolSandbox(t)
	fakeProc(t)
	ws, _ := prepare(t, u, lease(cloneURL, base, true))
	key := buildKey(t, agent.WorkspaceBuild, 1)
	require.NoError(t, u.records.remove(key))
	require.NoError(t, os.RemoveAll(ws.Dir()))
	mirror := testLayout(u).mirror(7)
	const n = agent.MaxSaveTasks + 200
	long := strings.Repeat("x", 200) + "/" + strings.Repeat("y", 200) + "/" + strings.Repeat("z", 200) // each part a file name
	var refs strings.Builder
	tasks := make([]int64, 0, n)
	for i := 1; i <= n; i++ {
		tasks = append(tasks, int64(i))
		fmt.Fprintf(&refs, "create refs/anorak/saved/task-%d/%s %s\n", i, long, base) // past the old header and manifest bytes too
	}
	cmd := exec.Command("git", "--git-dir="+mirror, "update-ref", "--stdin")
	cmd.Stdin = strings.NewReader(refs.String())
	require.NoError(t, cmd.Run())
	m, _, err := u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	m.Tasks, m.Blocker = tasks, overLimit(tasks)
	require.NoError(t, u.records.saveMirror(m))
	full := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	require.Equal(t, agent.BlockerTooMany, full.Blocker.Code)

	clearDir := filepath.Join(t.TempDir(), ClearDirName)
	u.TakeClearsFrom(clearDir)
	_, err = PublishClear(clearDir, full.Identity())
	require.NoError(t, err)
	clearsOf(t, u)
	require.Len(t, clearsOf(t, u), 1)
	require.NoError(t, u.BindSave(t.Context(), runner.SaveInstruction{Subject: full.WorkspaceReport, Reason: agent.SaveCleared, Operation: "op-7"}))
	bound := entry(t, u, func(e runner.InventoryEntry) bool { return e.Kind == agent.WorkspaceMirror })
	drained, err := u.DrainSave(t.Context(), bound)
	require.NoError(t, err)
	require.True(t, drained, "a cleared save names more tasks")
	require.NoError(t, u.SentTasks(t.Context(), bound))
	require.NoError(t, u.ExportSave(t.Context(), bound, testLimits))
	m, _, err = u.records.loadMirror(key.Mirror())
	require.NoError(t, err)
	require.Equal(t, SavePhaseArtifactReady, m.Save.Phase, "%+v", m.Blocker)
	manifest := m.Save.Artifact.Manifest
	assert.Len(t, manifest.Refs, n+1, "and the task's branch")
	assert.Len(t, manifest.Tasks, n)
	b, err := json.Marshal(manifest)
	require.NoError(t, err)
	assert.Greater(t, len(b), 2*agent.MaxSaveManifestBytes)

	// another host reads it back
	other, c := testSandbox(t, nil)
	other.KeepSavesIn(filepath.Join(t.TempDir(), "spool"), 0, 0)
	l := lease(cloneURL, base, true)
	l.Attempt, l.Gen = "01a1eb52-d2a5-71c2-82d5-86848515dcd9", 3
	prepare(t, other, l)
	bundle, err := os.ReadFile(filepath.Join(u.saves.dir, m.Save.Artifact.File))
	require.NoError(t, err)
	meta := agent.SavedWorkMetadata{
		SavedWork: agent.SavedWork{ID: 46, Person: 2, Kind: agent.WorkspaceMirror, Reason: agent.SaveCleared, Tasks: tasks, Size: m.Save.Artifact.Size, Checksum: m.Save.Artifact.Checksum},
		Manifest:  manifest,
	}
	imported, err := other.ImportSavedWork(t.Context(), l, func(w io.Writer) (*agent.SavedWorkMetadata, error) {
		if d, ok := w.(runner.SizeDeclared); ok {
			if err := d.Declared(meta.Size); err != nil {
				return nil, err
			}
		}
		_, err := w.Write(bundle)
		return &meta, err
	})
	require.NoError(t, err)
	assert.Len(t, imported, n+1)
	into := c.layout(c.Users["2"]).mirror(7)
	assert.Equal(t, base, sh(t, into, "git", "--git-dir="+into, "rev-parse", ImportedRefPrefix(46)+"anorak/saved/task-1/"+long))
}

// TestFolderExportRefusesSwaps saves nothing of a folder whose files, or the directories on their way, were swapped
// after the walk listed them, nor of one whose admin directories can't all be told apart.
func TestFolderExportRefusesSwaps(t *testing.T) {
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "dir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "dir", "a.txt"), []byte("a"), 0o644))
	require.NoError(t, os.Symlink("a.txt", filepath.Join(root, "dir", "link")))
	require.NoError(t, os.MkdirAll(filepath.Join(root, "other"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, "other", "a.txt"), []byte("another file"), 0o644))
	require.NoError(t, os.Symlink("a.txt", filepath.Join(root, "other", "link")))
	r, err := os.OpenRoot(root)
	require.NoError(t, err)
	defer r.Close()
	entries, failed := walkTree(r, root, "files", true)
	require.Empty(t, failed)
	require.Len(t, entries, 4)
	other, err := r.Lstat("other")
	require.NoError(t, err)
	assert.Contains(t, (&treeWalk{root: r, base: root, prefix: "files", folder: true}).dir("dir", other), "changed while it was saved", "a directory that isn't the one its parent listed")
	require.NoError(t, os.Rename(filepath.Join(root, "dir"), filepath.Join(root, "moved")))
	require.NoError(t, os.Symlink("other", filepath.Join(root, "dir")))
	for _, e := range entries[:2] { // dir/a.txt and dir/link, now through the swapped directory
		failed, err := writeData(bufio.NewWriter(io.Discard), e)
		require.NoError(t, err)
		assert.Contains(t, failed, "changed while it was saved", e.path)
	}
	elsewhere := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(elsewhere, "a.txt"), []byte("not the folder's"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(root, "dir")))
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(root, "dir")))
	failed, err = writeData(bufio.NewWriter(io.Discard), entries[0])
	require.NoError(t, err)
	assert.Contains(t, failed, "can't be read", "nothing outside the folder is ever reached")

	u, _ := testSandbox(t, nil)
	uid := os.Getuid()
	mirror := filepath.Join(testLayout(u).root, "mirror")
	admin := filepath.Join(mirror, "worktrees", "build-1")
	require.NoError(t, os.MkdirAll(filepath.Join(admin, "gitdir"), 0o755)) // no gitdir file to tell whose it is
	f := &folder{l: testLayout(u), mirror: mirror, dir: root, owner: &uid}
	found, failed := f.exportAdmin()
	assert.Empty(t, found)
	assert.Contains(t, failed, "can't be told apart")
	require.NoError(t, os.Remove(filepath.Join(admin, "gitdir")))
	require.NoError(t, os.WriteFile(filepath.Join(admin, "gitdir"), []byte(filepath.Join(root, ".git")+"\n"), 0o644))
	found, failed = f.exportAdmin()
	assert.Equal(t, admin, found)
	assert.Empty(t, failed)
	worktrees := filepath.Dir(admin)
	require.NoError(t, os.Chmod(worktrees, 0o600)) // listed, but its entries can't be looked at
	defer func() { _ = os.Chmod(worktrees, 0o755) }()
	found, failed = f.exportAdmin()
	assert.Empty(t, found)
	assert.Contains(t, failed, "can't be told apart", "never taken for someone else's")
}
