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
	ids, err := RepoNotes(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, ids, "no store yet")
	require.NoError(t, CreateStore(ctx, store, 2))
	require.NoError(t, CreateStore(ctx, store, 2), "the owner's own store is kept")
	assert.ErrorIs(t, CreateStore(ctx, store, 3), ErrCollision, "another owner's never")

	head, err := Head(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, head)
	files, err := Read(ctx, store, head, File(NoteUser, 0))
	require.NoError(t, err)
	assert.Empty(t, files)
	ids, err = RepoNotes(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, ids, "before the first change")

	sig := &git.Signature{Name: "Anorak", Email: "anorak@localhost", When: time.Unix(1_800_000_000, 0)}
	first, err := Write(ctx, store, "", map[string]Change{
		File(NoteUser, 0):   {Content: "Prefers short PRs.\n"},
		File(NoteMine, 7):   {Content: "Uses pnpm.\n"},
		File(NoteMine, 8):   {Content: "Deploys on Fridays.\n"},
		File(NoteMemory, 0): {Content: ""},
	}, "add notes", sig)
	require.NoError(t, err)
	files, err = Read(ctx, store, first, File(NoteUser, 0), File(NoteMemory, 0), File(NoteMine, 7))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USER.md": "Prefers short PRs.\n", "repos/7.md": "Uses pnpm.\n"}, files)
	ids, err = RepoNotes(ctx, store)
	require.NoError(t, err)
	assert.ElementsMatch(t, []int64{7, 8}, ids)

	_, err = Write(ctx, store, "", map[string]Change{File(NoteMemory, 0): {Content: "late"}}, "stale", sig)
	require.ErrorIs(t, err, ErrMoved, "a write on an old head is never lost silently")

	second, err := Write(ctx, store, first, map[string]Change{File(NoteMine, 7): {Remove: true}, File(NoteMine, 8): {Remove: true}}, "repos deleted", sig)
	require.NoError(t, err)
	files, err = Read(ctx, store, second, File(NoteUser, 0), File(NoteMine, 7))
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USER.md": "Prefers short PRs.\n"}, files)
	ids, err = RepoNotes(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, ids, "their notes removed")
	head, err = Head(ctx, store)
	require.NoError(t, err)
	assert.Equal(t, second, head)

	changes, err := Log(ctx, store, second, File(NoteMine, 7), 10)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, first, changes[0].Parent)
	assert.Empty(t, changes[1].Parent, "the store's first commit")
	after, before, err := Versions(ctx, store, File(NoteMine, 7), changes)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{second: "", first: "Uses pnpm.\n"}, after, "a removal leaves the file empty")
	assert.Equal(t, map[string]string{second: "Uses pnpm.\n"}, before, "nothing comes before the first commit")
	for _, c := range []struct {
		head, commit, file string
		changed            bool
	}{
		{second, first, File(NoteUser, 0), true},
		{second, second, File(NoteMine, 7), true},
		{second, second, File(NoteUser, 0), false}, // an earlier commit changed it, not this one
		{first, second, File(NoteMine, 7), false},  // not in head's history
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
	assert.ErrorIs(t, owned(ctx, store, ownerKey, 3), ErrCollision, "removals check whose store it is first")
}

// TestRepoStore: a repo's store holds its shared MEMORY.md, its trailers name who changed it, and nothing else at its
// path, an owner's store included, is taken for it.
func TestRepoStore(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store := gitrepo.RepositoryUnmanaged(filepath.Join(dir, "repos", "7.git"))
	require.NoError(t, CreateRepoStore(ctx, store, 7))
	require.NoError(t, CreateRepoStore(ctx, store, 7), "the repo's own store is kept")
	assert.ErrorIs(t, CreateRepoStore(ctx, store, 8), ErrCollision, "another repo's never")
	assert.ErrorIs(t, CreateStore(ctx, store, 7), ErrCollision, "nor an owner's of the same ID")
	person := gitrepo.RepositoryUnmanaged(filepath.Join(dir, "7.git"))
	require.NoError(t, CreateStore(ctx, person, 7))
	assert.ErrorIs(t, CreateRepoStore(ctx, person, 7), ErrCollision, "an owner's store is no repo's")

	sig := &git.Signature{Name: "Anorak", Email: "anorak@localhost", When: time.Unix(1_800_000_000, 0)}
	first, err := Write(ctx, store, "", map[string]Change{File(NoteRepo, 7): {Content: "Uses pnpm.\n"}}, WithBy(EditedByOwner, 12), sig)
	require.NoError(t, err)
	files, err := Read(ctx, store, first, "MEMORY.md")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"MEMORY.md": "Uses pnpm.\n"}, files)
	changes, err := Log(ctx, store, first, File(NoteRepo, 7), 10)
	require.NoError(t, err)
	require.Len(t, changes, 1)
	assert.Equal(t, Author{Action: "edit", By: "owner", UserID: 12}, ParseMessage(changes[0].Message), "the whole message is read")
}

// TestJournaled walks a repo store from its cursor, which only moves from where it was.
func TestJournaled(t *testing.T) {
	ctx := t.Context()
	store := gitrepo.RepositoryUnmanaged(filepath.Join(t.TempDir(), "repos", "7.git"))
	require.NoError(t, CreateRepoStore(ctx, store, 7))
	sig := &git.Signature{Name: "Anorak", Email: "anorak@localhost", When: time.Unix(1_800_000_000, 0)}
	cursor, err := Journaled(ctx, store)
	require.NoError(t, err)
	assert.Empty(t, cursor)
	_, has, err := Root(ctx, store, "")
	require.NoError(t, err)
	assert.False(t, has)

	first, err := Write(ctx, store, "", map[string]Change{"MEMORY.md": {Content: "a\n"}}, WithBy(CopiedFromOwner, 1), sig)
	require.NoError(t, err)
	second, err := Write(ctx, store, first, map[string]Change{"MEMORY.md": {Content: "a\n§\nb\n"}}, "add by task tj/app#3\n", sig)
	require.NoError(t, err)
	all, err := Since(ctx, store, "", second)
	require.NoError(t, err)
	require.Len(t, all, 2)
	assert.Equal(t, []string{first, second}, []string{all[0].Commit, all[1].Commit}, "oldest first")
	root, has, err := Root(ctx, store, second)
	require.NoError(t, err)
	assert.True(t, has)
	assert.Equal(t, first, root.Commit)
	assert.Equal(t, int64(1), ParseTrailers(root.Message).By)

	require.NoError(t, SetJournaled(ctx, store, first, ""))
	assert.Error(t, SetJournaled(ctx, store, second, ""), "another sweep moved it meanwhile")
	cursor, err = Journaled(ctx, store)
	require.NoError(t, err)
	assert.Equal(t, first, cursor)
	rest, err := Since(ctx, store, cursor, second)
	require.NoError(t, err)
	require.Len(t, rest, 1)
	assert.Equal(t, second, rest[0].Commit)
	none, err := Since(ctx, store, second, second)
	require.NoError(t, err)
	assert.Empty(t, none)
}
