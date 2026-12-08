// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentStoreAccess runs the agents' pipeline gates on user2/repo2 made the store of user2/repo1, for drivers who
// read the code, change it, and own it: an agent gets what its driver gets.
func TestAgentStoreAccess(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	reader, writer, owner := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 5}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}), unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: reader.ID, Mode: perm_model.AccessModeRead}))
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: writer.ID, Mode: perm_model.AccessModeWrite}))
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: store.ID, UserID: reader.ID, Mode: perm_model.AccessModeAdmin})) // a store's own rows count for nothing
	require.NoError(t, code.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, code))
	require.NoError(t, store.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, store))
	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 2, RepoID: store.ID, CreatedFor: code.ID}))
	_, err := anorak_model.AddCILink(ctx, code.ID, store.ID, owner.ID)
	require.NoError(t, err)

	for _, tc := range []struct {
		driver *user_model.User
		starts bool
	}{{reader, false}, {writer, true}, {owner, true}} {
		_, err := leaseCIRepo(ctx, &pipelineDriver{repo: code, driver: tc.driver}, "")
		assert.Equal(t, tc.starts, err == nil, "%s starts a pipeline change: %v", tc.driver.Name, err)
	}

	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: code.ID, Index: 1, Phase: agent.PhaseBuild, Status: agent.StatusQueued, CreatorID: writer.ID, DriverID: writer.ID}
	require.NoError(t, db.Insert(ctx, task))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: code.ID, CIRepoID: store.ID, Branch: "repo1/task-1", State: anorak_model.CIBranchReady, MakerID: writer.ID}))
	branch, err := checkAgentCIRepoAccess(ctx, code, store, writer, task, true)
	require.NoError(t, err)
	assert.Equal(t, "repo1/task-1", branch, "the writer's agent pushes its task's branch")
	_, err = checkAgentCIRepoAccess(ctx, code, store, reader, task, true)
	assert.Error(t, err, "a reader's agent pushes nothing")
	_, err = checkAgentCIRepoAccess(ctx, code, store, reader, task, false)
	assert.NoError(t, err, "but fetches")
}
