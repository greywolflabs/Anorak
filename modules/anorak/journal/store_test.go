// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package journal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newCodeRepo is a code repo as the server has it, managed, so its config writes take Gitea's config lock.
func newCodeRepo(t *testing.T) git.RepositoryFacade {
	dir := t.TempDir()
	require.NoError(t, git.InitRepository(t.Context(), gitrepo.RepositoryUnmanaged(dir), "sha1"))
	return gitrepo.RepositoryManaged("journal-test-"+dir, dir)
}

func storeAt(t *testing.T) git.RepositoryFacade {
	return gitrepo.RepositoryUnmanaged(filepath.Join(t.TempDir(), "repo.agents.git"))
}

func objectFormatOf(t *testing.T, repo git.RepositoryFacade) string {
	out, _, err := gitcmd.NewCommand("rev-parse", "--show-object-format").WithRepo(repo).RunStdString(t.Context())
	require.NoError(t, err)
	return strings.TrimSpace(out)
}

func TestCreateStore(t *testing.T) {
	ctx := t.Context()
	code, store := newCodeRepo(t), storeAt(t)
	has, err := CheckStore(ctx, code, store, 7)
	require.NoError(t, err)
	assert.False(t, has, "checking makes no store")
	assert.NoDirExists(t, gitrepo.RepoLocalPath(store))

	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	has, err = CheckStore(ctx, code, store, 7)
	require.NoError(t, err)
	assert.True(t, has)
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"), "the repo has its store already")
	assert.Equal(t, "sha1", objectFormatOf(t, store))
	entries, err := os.ReadDir(filepath.Dir(gitrepo.RepoLocalPath(store)))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary directory is left")

	if git.DefaultFeatures().SupportHashSha256 {
		code, store := newCodeRepo(t), storeAt(t)
		require.NoError(t, CreateStore(ctx, code, store, 8, "sha256"))
		assert.Equal(t, "sha256", objectFormatOf(t, store))
	}

	require.NoError(t, os.RemoveAll(gitrepo.RepoLocalPath(store)))
	_, err = CheckStore(ctx, code, store, 7)
	require.ErrorIs(t, err, ErrStoreMissing, "a repo bound to a store that is gone has no empty history")
	require.ErrorIs(t, CreateStore(ctx, code, store, 7, "sha1"), ErrStoreMissing)
	assert.NoDirExists(t, gitrepo.RepoLocalPath(store))
}

func TestStoreCollisions(t *testing.T) {
	ctx := t.Context()
	cases := map[string]func(t *testing.T, store git.RepositoryFacade){
		"a file": func(t *testing.T, store git.RepositoryFacade) {
			require.NoError(t, os.WriteFile(gitrepo.RepoLocalPath(store), []byte("x"), 0o644))
		},
		"a directory that isn't a store": func(t *testing.T, store git.RepositoryFacade) {
			require.NoError(t, os.Mkdir(gitrepo.RepoLocalPath(store), 0o755))
		},
		"a link to a store": func(t *testing.T, store git.RepositoryFacade) {
			other := storeAt(t)
			require.NoError(t, CreateStore(ctx, newCodeRepo(t), other, 7, "sha1"))
			require.NoError(t, os.Symlink(gitrepo.RepoLocalPath(other), gitrepo.RepoLocalPath(store)))
		},
		"another repo's store": func(t *testing.T, store git.RepositoryFacade) {
			require.NoError(t, CreateStore(ctx, newCodeRepo(t), store, 6, "sha1"))
		},
		"a store with journals left by a deleted repo with the same ID": func(t *testing.T, store git.RepositoryFacade) {
			require.NoError(t, CreateStore(ctx, newCodeRepo(t), store, 7, "sha1"))
			_, err := Append(ctx, store, git.ObjectFormatFromName("sha1"), "", events(1, 1, 1), meta(1), sig)
			require.NoError(t, err)
		},
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			code, store := newCodeRepo(t), storeAt(t)
			prepare(t, store)
			_, err := CheckStore(ctx, code, store, 7)
			require.ErrorIs(t, err, ErrStoreCollision)
			require.ErrorIs(t, CreateStore(ctx, code, store, 7, "sha1"), ErrStoreCollision)
			incarnation, err := configGet(ctx, code, codeIncarnationKey)
			require.NoError(t, err)
			assert.Empty(t, incarnation, "the code repo is bound to nothing")
		})
	}
}

func TestCreateStoreAfterACrash(t *testing.T) {
	ctx := t.Context()
	code, store := newCodeRepo(t), storeAt(t)
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	_, _, unsetErr := gitcmd.NewCommand("config", "--unset").AddDynamicArguments(codeIncarnationKey).WithRepo(code).RunStdString(ctx)
	require.NoError(t, unsetErr) // as a crash before the code repo recorded the incarnation
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"), "the repo's own empty store is adopted")
	has, err := CheckStore(ctx, code, store, 7)
	require.NoError(t, err)
	assert.True(t, has)

	require.NoError(t, git.ManagedConfigSet(ctx, code, codeIncarnationKey, "another"))
	_, err = CheckStore(ctx, code, store, 7)
	require.ErrorIs(t, err, ErrStoreCollision, "a code repo bound to another store")
	require.ErrorIs(t, CreateStore(ctx, code, store, 7, "sha1"), ErrStoreCollision)
}

func TestCreateStoreRefusesAnObjectFormatItCantMake(t *testing.T) {
	ctx := t.Context()
	formats := []string{"sha512"}
	if git.DefaultFeatures().SupportHashSha256 {
		defer test.MockVariableValue(&git.DefaultFeatures().SupportHashSha256, false)()
		formats = append(formats, "sha256")
	}
	for _, format := range formats {
		code, store := newCodeRepo(t), storeAt(t)
		require.Error(t, CreateStore(ctx, code, store, 7, format), format)
		assert.NoDirExists(t, gitrepo.RepoLocalPath(store))
		incarnation, err := configGet(ctx, code, codeIncarnationKey)
		require.NoError(t, err)
		assert.Empty(t, incarnation)
	}
}

func TestStoreActivation(t *testing.T) {
	ctx := t.Context()
	code, store := newCodeRepo(t), storeAt(t)
	routing, err := ReadRouting(ctx, code)
	require.NoError(t, err)
	activated, err := routing.Activated()
	require.NoError(t, err)
	assert.False(t, activated)

	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	routing, err = ReadRouting(ctx, code)
	require.NoError(t, err)
	digest := ManifestDigest(map[int64]string{1: "a", 2: "b"})
	assert.Equal(t, digest, ManifestDigest(map[int64]string{2: "b", 1: "a"}))
	assert.NotEqual(t, digest, ManifestDigest(nil))
	require.NoError(t, Activate(ctx, code, routing.Incarnation, digest))
	routing, err = ReadRouting(ctx, code)
	require.NoError(t, err)
	activated, err = routing.Activated()
	require.NoError(t, err)
	assert.True(t, activated)

	for _, record := range []string{"2 " + routing.Incarnation + " " + digest, "1 another " + digest, "1 " + routing.Incarnation + " short"} {
		_, err := Routing{Incarnation: routing.Incarnation, Activation: record}.Activated()
		require.ErrorIs(t, err, ErrActivation, record)
	}
}
