// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package sandbox

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/test"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sameFilesLease is a same-files chat's Work turn on the served repository's master, its next turn with each gen.
func sameFilesLease(cloneURL, head string, task, gen int64) *agent.Lease {
	l := lease(cloneURL, head, true)
	l.Task, l.Branch, l.BaseBranch, l.WorkspaceMode, l.Gen = task, "", "master", agent.WorkspaceSameFiles, gen
	l.Attempt, l.Turn = uuid.Must(uuid.NewV7()).String(), uuid.Must(uuid.NewV7()).String()
	l.Author = &agent.LeaseAuthor{Name: "Driver", Email: "driver@example.com"}
	return l
}

// takeSave does the server's part: the bundle's commit becomes master, as the save's push makes it.
func takeSave(t *testing.T, bare string, bundle []byte, built *runner.TurnSaveBuilt) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "save.bundle")
	require.NoError(t, os.WriteFile(path, bundle, 0o600))
	sh(t, bare, "git", "bundle", "unbundle", path)
	sh(t, bare, "git", "update-ref", "refs/heads/master", built.Commit, built.Parent)
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
}

func unsavedReason(t *testing.T, err error) *runner.UnsavedError {
	t.Helper()
	unsaved, ok := errors.AsType[*runner.UnsavedError](err)
	require.True(t, ok, "%v", err)
	return unsaved
}

// TestSameFilesSave: a same-files chat's folder is the project's main branch with no branch of its own, and its turn's
// save is one commit by the driver of every file the folder holds, on the main branch's head however far the folder is
// behind it, which the folder then has; the next chat starts from it.
func TestSameFilesSave(t *testing.T) {
	cloneURL, base, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ctx := t.Context()
	l := sameFilesLease(cloneURL, base, 1, 1)
	ws, _ := prepare(t, u, l)
	dir := ws.Dir()
	assert.Equal(t, []string{base, "HEAD"}, []string{sh(t, dir, "git", "rev-parse", "HEAD"), sh(t, dir, "git", "rev-parse", "--abbrev-ref", "HEAD")})

	var bundle bytes.Buffer
	built, err := u.BuildTurnSave(ctx, l, "Plans", &bundle)
	require.NoError(t, err)
	assert.Nil(t, built, "nothing changed")
	assert.Zero(t, bundle.Len())

	writeFiles(t, dir, map[string]string{
		"new.txt": "new\n", "README.md": "changed\n", "staged.txt": "staged\n", "committed.txt": "committed\n",
		".gitignore": "secret.env\n", "secret.env": "TOKEN=1\n", "nested/inner.txt": "inner\n",
	})
	require.NoError(t, os.Remove(filepath.Join(dir, ".gitattributes")))
	sh(t, filepath.Join(dir, "nested"), "git", "init", "--quiet")
	sh(t, dir, "git", "add", "staged.txt", "committed.txt")
	sh(t, dir, "git", "commit", "--quiet", "-m", "the agent's own commit", "--", "committed.txt")
	agentCommit := sh(t, dir, "git", "rev-parse", "HEAD")
	status := sh(t, dir, "git", "status", "--porcelain")

	built, err = u.BuildTurnSave(ctx, l, "  Plans\nfor the   lab ", &bundle)
	require.NoError(t, err)
	require.NotNil(t, built)
	assert.Equal(t, []any{base, agent.ProjectFiles{Added: 4, Changed: 1, Deleted: 1}, 1}, []any{built.Parent, built.Files, built.Skipped})
	assert.Equal(t, []string{agentCommit, status}, []string{sh(t, dir, "git", "rev-parse", "HEAD"), sh(t, dir, "git", "status", "--porcelain")}, "the folder is left as it was")
	takeSave(t, bare, bundle.Bytes(), built)
	show := func(format, commit string) string {
		return sh(t, bare, "git", "show", "-s", "--format="+format, commit)
	}
	assert.Equal(t, "Driver <driver@example.com>\nDriver <driver@example.com>\n"+base, show("%an <%ae>%n%cn <%ce>%n%P", built.Commit))
	assert.Equal(t, "Plans for the lab\n\nAnorak-Task: 1\nAnorak-Turn: "+l.Turn, show("%B", built.Commit))
	files := sh(t, bare, "git", "ls-tree", "-r", "--name-only", built.Commit)
	assert.Equal(t, ".gitignore\n.gitmodules\nREADME.md\ncommitted.txt\nnew.txt\nstaged.txt\nsub", files, "no ignored file, no nested repository")

	require.NoError(t, u.SavedTurn(ctx, l, built))
	require.NoError(t, u.SavedTurn(ctx, l, built), "again, after a restart")
	assert.Equal(t, built.Commit, sh(t, dir, "git", "rev-parse", "HEAD"))
	assert.Equal(t, "?? nested/", sh(t, dir, "git", "status", "--porcelain"))

	// behind: another chat's save landed meanwhile; this turn's save goes on it and the folder takes its file
	theirs := pushTo(t, bare, "master", "theirs.txt")
	writeFiles(t, dir, map[string]string{"mine.txt": "mine\n"})
	l = sameFilesLease(cloneURL, theirs, 1, 2)
	_, note := prepare(t, u, l)
	require.NotNil(t, note)
	assert.True(t, note.Unsaved)
	bundle.Reset()
	built, err = u.BuildTurnSave(ctx, l, "Plans", &bundle)
	require.NoError(t, err)
	require.NotNil(t, built)
	assert.Equal(t, []any{theirs, agent.ProjectFiles{Added: 1}}, []any{built.Parent, built.Files})
	takeSave(t, bare, bundle.Bytes(), built)
	require.NoError(t, u.SavedTurn(ctx, l, built))
	assert.Equal(t, built.Commit, sh(t, dir, "git", "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(dir, "theirs.txt"))
	assert.Equal(t, "?? nested/", sh(t, dir, "git", "status", "--porcelain"))

	// nothing of its own while behind: no save, and the folder catches up
	head := pushTo(t, bare, "master", "later.txt")
	l = sameFilesLease(cloneURL, head, 1, 3)
	_, note = prepare(t, u, l)
	assert.True(t, note == nil || !note.Unsaved, "a repository of its own isn't unsaved work")
	built, err = u.BuildTurnSave(ctx, l, "Plans", &bundle)
	require.NoError(t, err)
	assert.Nil(t, built)
	assert.Equal(t, head, sh(t, dir, "git", "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(dir, "later.txt"))

	// a second chat starts from the saved project
	other, _ := prepare(t, u, sameFilesLease(cloneURL, head, 2, 1))
	assert.Equal(t, head, sh(t, other.Dir(), "git", "rev-parse", "HEAD"))
	assert.FileExists(t, filepath.Join(other.Dir(), "mine.txt"))

	// both changed one file: a clash, which names it and saves nothing
	head = pushTo(t, bare, "master", "mine.txt")
	writeFiles(t, dir, map[string]string{"mine.txt": "mine, again\n"})
	l = sameFilesLease(cloneURL, head, 1, 4)
	prepare(t, u, l)
	_, err = u.BuildTurnSave(ctx, l, "Plans", &bundle)
	assert.Equal(t, &runner.UnsavedError{Reason: agent.UnsavedClash, Paths: []string{"mine.txt"}}, unsavedReason(t, err))
	assert.Equal(t, head, sh(t, bare, "git", "rev-parse", "master"))

	// a main branch with none of the folder's history
	orphan := t.TempDir()
	sh(t, orphan, "git", "init", "--quiet", "-b", "master")
	writeFiles(t, orphan, map[string]string{"elsewhere.txt": "x"})
	sh(t, orphan, "git", "add", ".")
	sh(t, orphan, "git", "commit", "--quiet", "-m", "elsewhere")
	sh(t, orphan, "git", "push", "--quiet", "--force", bare, "master")
	l = sameFilesLease(cloneURL, sh(t, orphan, "git", "rev-parse", "HEAD"), 1, 5)
	prepare(t, u, l)
	_, err = u.BuildTurnSave(ctx, l, "Plans", &bundle)
	assert.Equal(t, agent.UnsavedOffHistory, unsavedReason(t, err).Reason)
}

// TestSameFilesSaveFolderSwap: another chat's save turned a file into a folder and a folder into a file while this
// folder was behind; the folder takes both after its own save, but never over what the person changed since.
func TestSameFilesSaveFolderSwap(t *testing.T) {
	cloneURL, _, bare := gitServerAt(t)
	u, _ := testSandbox(t, nil)
	ctx := t.Context()
	clone := t.TempDir()
	sh(t, clone, "git", "clone", "--quiet", "--branch", "master", bare, ".")
	commit := func(msg string) string {
		sh(t, clone, "git", "add", "--all")
		sh(t, clone, "git", "commit", "--quiet", "-m", msg)
		sh(t, clone, "git", "push", "--quiet", "origin", "master")
		return sh(t, clone, "git", "rev-parse", "HEAD")
	}
	writeFiles(t, clone, map[string]string{"a": "a\n", "d/x": "x\n", "keep": "keep\n", "k/y": "y\n"})
	l := sameFilesLease(cloneURL, commit("files"), 1, 1)
	ws, _ := prepare(t, u, l)
	dir := ws.Dir()

	for _, p := range []string{"a", "d", "keep", "k"} {
		require.NoError(t, os.RemoveAll(filepath.Join(clone, p)))
	}
	writeFiles(t, clone, map[string]string{"a/b": "b\n", "d": "d\n", "keep/z": "z\n", "k": "k\n"})
	theirs := commit("swapped")

	writeFiles(t, dir, map[string]string{"mine.txt": "mine\n"})
	l = sameFilesLease(cloneURL, theirs, 1, 2)
	prepare(t, u, l)
	var bundle bytes.Buffer
	built, err := u.BuildTurnSave(ctx, l, "Plans", &bundle)
	require.NoError(t, err)
	require.NotNil(t, built)
	takeSave(t, bare, bundle.Bytes(), built)
	writeFiles(t, dir, map[string]string{"keep": "changed since\n", "k/mine": "mine\n"}) // after the save was made
	require.NoError(t, u.SavedTurn(ctx, l, built))
	require.NoError(t, u.SavedTurn(ctx, l, built), "again, after a restart")

	read := func(p string) string {
		b, err := os.ReadFile(filepath.Join(dir, p)) //nolint:gosec // the test's own paths
		require.NoError(t, err, p)
		return string(b)
	}
	assert.Equal(t, []string{"b\n", "d\n", "mine\n", "changed since\n", "mine\n"}, []string{read("a/b"), read("d"), read("mine.txt"), read("keep"), read("k/mine")})
	assert.NoFileExists(t, filepath.Join(dir, "keep", "z"))
	assert.NoFileExists(t, filepath.Join(dir, "k", "y"))
	assert.Equal(t, built.Commit, sh(t, dir, "git", "rev-parse", "HEAD"))
}

// TestSameFilesSaveHeld: a folder whose program outlives the turn isn't saved; its work stays for a later turn.
func TestSameFilesSaveHeld(t *testing.T) {
	t.Cleanup(test.MockVariableValue(&holdWait, 300*time.Millisecond))
	cloneURL, base := gitServer(t)
	u, _ := testSandbox(t, nil)
	l := sameFilesLease(cloneURL, base, 1, 1)
	ws, _ := prepare(t, u, l)
	writeFiles(t, ws.Dir(), map[string]string{"new.txt": "new\n"})
	p, err := ws.Start(t.Context(), io.Discard, "sh", "-c", "echo started; exec sleep 300")
	require.NoError(t, err)
	line, err := bufio.NewReader(p.Stdout).ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "started\n", line)

	_, err = u.BuildTurnSave(t.Context(), l, "Plans", io.Discard)
	assert.Equal(t, agent.UnsavedHeld, unsavedReason(t, err).Reason)
	require.NoError(t, p.Stop())
	_ = p.Wait()
	built, err := u.BuildTurnSave(t.Context(), l, "Plans", io.Discard)
	require.NoError(t, err)
	assert.NotNil(t, built)

	_, err = u.BuildTurnSave(t.Context(), sameFilesLease(cloneURL, base, 1, 2), "Plans", io.Discard)
	require.ErrorContains(t, err, "isn't ready for its save", "another attempt's lease")
}

func TestSaveMessage(t *testing.T) {
	turn := uuid.Must(uuid.NewV7()).String()
	trailers := "\n\nAnorak-Task: 3\nAnorak-Turn: " + turn + "\n"
	assert.Equal(t, "Chat 3"+trailers, saveMessage(&TurnSaveRequest{Task: 3, Turn: turn, Title: " \n "}))
	long := strings.Repeat("a", agent.SaveTitleBytes-1) + "é"
	assert.Equal(t, strings.Repeat("a", agent.SaveTitleBytes-1)+trailers, saveMessage(&TurnSaveRequest{Task: 3, Turn: turn, Title: long}), "cut on a whole character")
}
