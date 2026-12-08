// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMarkUnmarkPipelineRepo(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := &repo_model.Repository{ID: 1, OwnerID: 2}

	require.NoError(t, MarkPipelineRepo(t.Context(), repo))
	require.NoError(t, MarkPipelineRepo(t.Context(), repo))
	is, err := IsPipelineRepo(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.True(t, is)
	n, err := db.GetEngine(t.Context()).Count(&PipelineRepo{RepoID: repo.ID})
	require.NoError(t, err)
	assert.EqualValues(t, 1, n)
	row := unittest.AssertExistsAndLoadBean(t, &PipelineRepo{RepoID: repo.ID})
	assert.EqualValues(t, 2, row.OwnerID)
	assert.NotZero(t, row.CreatedUnix)

	require.NoError(t, UnmarkPipelineRepo(t.Context(), repo.ID))
	require.NoError(t, UnmarkPipelineRepo(t.Context(), repo.ID))
	is, err = IsPipelineRepo(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.False(t, is)
}

func TestNormalizeOwnStores(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	for id, owner := range map[int64]int64{1: 2, 2: 2, 16: 2, 3: 3, 4: 5} {
		name := fmt.Sprintf("repo%d", id)
		require.NoError(t, db.Insert(ctx, &repo_model.Repository{ID: id, OwnerID: owner, Name: name, LowerName: name}))
	}
	for _, r := range []PipelineRepo{
		{OwnerID: 2, RepoID: 2, CreatedFor: 1},   // the oldest of user2/repo1's, not linked
		{OwnerID: 2, RepoID: 16, CreatedFor: 1},  // linked, so it wins
		{OwnerID: 3, RepoID: 3, CreatedFor: 1},   // another owner's
		{OwnerID: 5, RepoID: 4, CreatedFor: 999}, // its repository is gone
	} {
		require.NoError(t, db.Insert(ctx, &r))
	}
	require.NoError(t, db.Insert(ctx, &CILink{RepoID: 1, CIRepoID: 16}))

	kept, err := NormalizeOwnStores(ctx)
	require.NoError(t, err)
	assert.Equal(t, map[int64]int64{1: 16}, kept)
	for repoID, createdFor := range map[int64]int64{2: 0, 16: 1, 3: 0, 4: 0} {
		assert.Equal(t, createdFor, unittest.AssertExistsAndLoadBean(t, &PipelineRepo{RepoID: repoID}).CreatedFor, "repo %d", repoID)
	}
	store, err := OwnStoreOf(ctx, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 16, store.ID)
	code, err := StoreCodeRepo(ctx, 16)
	require.NoError(t, err)
	assert.EqualValues(t, 1, code.ID)
	code, err = StoreCodeRepo(ctx, 2)
	require.NoError(t, err)
	assert.Nil(t, code)
}
