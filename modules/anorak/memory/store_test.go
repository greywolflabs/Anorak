// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	git.RunGitTests(m)
}

func TestStore(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), ".anorak-memory", "2.git")
	store := gitrepo.RepositoryUnmanaged(path)
	require.NoError(t, CreateStore(ctx, store, 2))
	require.NoError(t, CreateStore(ctx, store, 2), "the owner's own store is kept")
	assert.ErrorIs(t, CreateStore(ctx, store, 3), ErrCollision, "another owner's never")

	head, err := Head(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, head)
	files, err := Read(ctx, store, head, File(NoteUser, 0))
	require.NoError(t, err)
	assert.Empty(t, files)

	sig := &git.Signature{Name: "Anorak", Email: "anorak@localhost", When: time.Unix(1_800_000_000, 0)}
	first, err := Write(ctx, store, "", map[string]Change{
		File(NoteUser, 0):   {Content: "Prefers short PRs.\n"},
		File(NoteRepo, 7):   {Content: "Uses pnpm.\n"},
		File(NoteRepo, 8):   {Content: "Deploys on Fridays.\n"},
		File(NoteMemory, 0): {Content: ""},
	}, "add notes", sig)
	require.NoError(t, err)
	files, err = Read(ctx, store, first, File(NoteUser, 0), File(NoteMemory, 0), File(NoteRepo, 7))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USER.md": "Prefers short PRs.\n", "repos/7.md": "Uses pnpm.\n"}, files)

	_, err = Write(ctx, store, "", map[string]Change{File(NoteMemory, 0): {Content: "late"}}, "stale", sig)
	require.ErrorIs(t, err, ErrMoved, "a write on an old head is never lost silently")

	second, err := Write(ctx, store, first, map[string]Change{File(NoteRepo, 7): {Remove: true}, File(NoteRepo, 8): {Remove: true}}, "repos deleted", sig)
	require.NoError(t, err)
	files, err = Read(ctx, store, second, File(NoteUser, 0), File(NoteRepo, 7))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USER.md": "Prefers short PRs.\n"}, files)
	head, err = Head(ctx, store)
	require.NoError(t, err)
	assert.Equal(t, second, head)

	changes, err := Log(ctx, store, second, File(NoteRepo, 7), 10)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, first, changes[0].Parent)
	assert.Empty(t, changes[1].Parent, "the store's first commit")
	after, before, err := Versions(ctx, store, File(NoteRepo, 7), changes)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{second: "", first: "Uses pnpm.\n"}, after, "a removal leaves the file empty")
	assert.Equal(t, map[string]string{second: "Uses pnpm.\n"}, before, "nothing comes before the first commit")
	for _, c := range []struct {
		head, commit, file string
		changed            bool
	}{
		{second, first, File(NoteUser, 0), true},
		{second, second, File(NoteRepo, 7), true},
		{second, second, File(NoteUser, 0), false}, // an earlier commit changed it, not this one
		{first, second, File(NoteRepo, 7), false},  // not in head's history
		{second, first[:7], File(NoteUser, 0), false},
		{second, "--all", File(NoteUser, 0), false},
		{second, strings.Repeat("0", len(first)), File(NoteUser, 0), false},
	} {
		changed, err := Changed(ctx, store, c.head, c.commit, c.file)
		require.NoError(t, err)
		assert.Equal(t, c.changed, changed, "%s in %s", c.commit, c.file)
	}

	other := filepath.Join(t.TempDir(), "x.git")
	require.NoError(t, os.WriteFile(other, nil, 0o600))
	assert.ErrorIs(t, CreateStore(ctx, gitrepo.RepositoryUnmanaged(other), 2), ErrCollision, "a file at the path")
	notStore := t.TempDir()
	assert.ErrorIs(t, CreateStore(ctx, gitrepo.RepositoryUnmanaged(notStore), 2), ErrCollision, "a directory that isn't a store")
	assert.ErrorIs(t, owned(ctx, store, 3), ErrCollision, "removals check whose store it is first")
}
