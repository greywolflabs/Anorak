// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestListVisiblePipelineRepos(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := func(id int64) *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
	// repo1 and repo2 belong to user2, repo3 and repo5 to org3, repo4 to user5
	for _, id := range []int64{2, 1, 3} {
		require.NoError(t, anorak_model.MarkPipelineRepo(t.Context(), repo(id)))
	}
	// stale rows: repo5 recorded under user2 (as after a transfer), and a deleted repo
	require.NoError(t, db.Insert(t.Context(), &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 5}))
	require.NoError(t, db.Insert(t.Context(), &anorak_model.PipelineRepo{OwnerID: 2, RepoID: 99999}))

	visibleIDs := func(id int64) []int64 {
		repos, err := ListVisiblePipelineRepos(t.Context(), repo(id))
		require.NoError(t, err)
		ids := make([]int64, 0, len(repos))
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
		return ids
	}
	assert.Equal(t, []int64{1, 2}, visibleIDs(1))
	assert.Equal(t, []int64{1, 2}, visibleIDs(2))
	assert.Equal(t, []int64{3}, visibleIDs(5))
	assert.Empty(t, visibleIDs(4))

	require.NoError(t, anorak_model.UnmarkPipelineRepo(t.Context(), 1))
	assert.Equal(t, []int64{2}, visibleIDs(1))
}

func TestSetPipelineRepo(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	for _, on := range []bool{true, true, false} {
		require.NoError(t, SetPipelineRepo(t.Context(), repo, on))
	}
	is, err := anorak_model.IsPipelineRepo(t.Context(), repo.ID)
	require.NoError(t, err)
	assert.False(t, is)
	events := auditEvents(t, repo.ID)
	require.Len(t, events, 2, "setting what is already set is not recorded")
	assert.Equal(t, audit_model.RepositoryAnorakPipelineRepoEnable, events[0].Action)
	assert.Equal(t, audit_model.RepositoryAnorakPipelineRepoDisable, events[1].Action)
}
