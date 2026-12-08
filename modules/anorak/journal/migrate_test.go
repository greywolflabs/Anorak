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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrateTaskRefs(t *testing.T) {
	ctx, code, store := t.Context(), newCodeRepo(t), storeAt(t)
	first, err := Append(ctx, code, git.Sha1ObjectFormat, "", events(1, 1, 2), meta(1), sig)
	require.NoError(t, err)
	second, err := Append(ctx, code, git.Sha1ObjectFormat, "", events(2, 1, 1), meta(2), sig)
	require.NoError(t, err)
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/anorak/tasks/stray", first).WithRepo(code).Run(ctx))
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	_, err = Append(ctx, store, git.Sha1ObjectFormat, "", events(9, 1, 1), meta(9), sig)
	require.NoError(t, err)

	require.NoError(t, CopyTaskRefs(ctx, code, store))
	manifest, err := TaskRefs(ctx, code)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"refs/anorak/tasks/1": first, "refs/anorak/tasks/2": second, "refs/anorak/tasks/stray": first}, manifest, "every ref, task journal or not")
	require.NoError(t, VerifyTaskRefs(ctx, store, manifest), "the store holds the same, and no ref it had before")
	alternates := filepath.Join(gitrepo.RepoLocalPath(store), "objects", "info", "alternates")
	assert.NoFileExists(t, alternates, "nothing shared with the code repo")

	next, err := Append(ctx, code, git.Sha1ObjectFormat, first, events(1, 3, 3), meta(1), sig)
	require.NoError(t, err)
	manifest["refs/anorak/tasks/1"] = next
	require.ErrorIs(t, VerifyTaskRefs(ctx, store, manifest), ErrIncomplete, "a ref behind the code repo")
	require.NoError(t, CopyTaskRefs(ctx, code, store))
	require.NoError(t, VerifyTaskRefs(ctx, store, manifest))

	left, err := DropTaskRefs(ctx, code, store)
	require.NoError(t, err)
	assert.Empty(t, left)
	codeRefs, err := TaskRefs(ctx, code)
	require.NoError(t, err)
	assert.Empty(t, codeRefs)
	commits, err := Read(ctx, store, 1, "", 0)
	require.NoError(t, err)
	assert.Len(t, commits, 2)
}

func TestVerifyTaskRefsFindsMissingObjects(t *testing.T) {
	ctx, code, store := t.Context(), newCodeRepo(t), storeAt(t)
	head, err := Append(ctx, code, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	require.NoError(t, CopyTaskRefs(ctx, code, store))
	manifest := map[string]string{"refs/anorak/tasks/1": head}
	require.NoError(t, VerifyTaskRefs(ctx, store, manifest))

	tree, _, err := gitcmd.NewCommand("rev-parse").AddDynamicArguments(head + "^{tree}").WithRepo(store).RunStdString(ctx)
	require.NoError(t, err)
	explode(t, store)
	tree = strings.TrimSpace(tree)
	require.NoError(t, os.Remove(filepath.Join(gitrepo.RepoLocalPath(store), "objects", tree[:2], tree[2:])))
	assert.ErrorIs(t, VerifyTaskRefs(ctx, store, manifest), ErrIncomplete)
}

func TestDropTaskRefsLeavesWhatTheStoreLacks(t *testing.T) {
	ctx, code, store := t.Context(), newCodeRepo(t), storeAt(t)
	first, err := Append(ctx, code, git.Sha1ObjectFormat, "", events(1, 1, 1), meta(1), sig)
	require.NoError(t, err)
	_, err = Append(ctx, code, git.Sha1ObjectFormat, "", events(2, 1, 1), meta(2), sig)
	require.NoError(t, err)
	require.NoError(t, CreateStore(ctx, code, store, 7, "sha1"))
	require.NoError(t, CopyTaskRefs(ctx, code, store))
	moved, err := Append(ctx, code, git.Sha1ObjectFormat, first, events(1, 2, 2), meta(1), sig)
	require.NoError(t, err)
	storeHead, err := Head(ctx, store, 2)
	require.NoError(t, err)
	_, err = Append(ctx, store, git.Sha1ObjectFormat, storeHead, events(2, 2, 2), meta(2), sig) // a write after the activation
	require.NoError(t, err)

	left, err := DropTaskRefs(ctx, code, store)
	require.NoError(t, err)
	assert.Equal(t, []string{"refs/anorak/tasks/1"}, left)
	codeRefs, err := TaskRefs(ctx, code)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"refs/anorak/tasks/1": moved}, codeRefs)
}

// explode turns the store's packs, if a fetch left any, into loose objects, so one can be removed.
func explode(t *testing.T, store git.RepositoryFacade) {
	packs, err := filepath.Glob(filepath.Join(gitrepo.RepoLocalPath(store), "objects", "pack", "*.pack"))
	require.NoError(t, err)
	for _, pack := range packs {
		data, err := os.ReadFile(pack)
		require.NoError(t, err)
		require.NoError(t, os.Remove(pack))
		require.NoError(t, os.Remove(strings.TrimSuffix(pack, ".pack")+".idx"))
		require.NoError(t, gitcmd.NewCommand("unpack-objects", "-q").WithRepo(store).WithStdinBytes(data).Run(t.Context()))
	}
}
