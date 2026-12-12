// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRepoStartState: what Home's prompt box offers follows the create's checks, and starts on the repo of the latest
// task the doer drives.
func TestRepoStartState(t *testing.T) {
	f := newAgentsFixture(t)
	state := func(user *user_model.User) *RepoStart {
		start, err := RepoStartState(f.ctx, f.repo, user)
		require.NoError(t, err)
		return start
	}
	start := state(f.user)
	assert.Empty(t, start.Code)
	require.Len(t, start.Engines, 1)
	assert.Equal(t, "claude", start.Engines[0].Name)
	assert.True(t, start.Engines[0].Connected)
	assert.Equal(t, &RepoStart{Code: StartNotMapped}, state(unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})), "no engines for whom the host doesn't list")
	noHost, err := RepoStartState(f.ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}), f.user)
	require.NoError(t, err)
	assert.Equal(t, &RepoStart{Code: StartNoHost}, noHost, "a repo that never chose a host, on an instance with no default")

	_, err = db.GetEngine(f.ctx).Where("owner_id = ?", f.user.ID).Delete(new(anorak_model.AgentConnection))
	require.NoError(t, err)
	start = state(f.user)
	assert.Equal(t, StartNotConnected, start.Code)
	assert.False(t, start.Engines[0].Connected)
	require.ErrorContains(t, checkRepoAgent(f.ctx, f.repo, f.user.ID, agent.AIModel{Engine: "claude"}), "not_connected", "the create refuses it too")

	latest, err := LatestDrivenTaskRepo(f.ctx, f.user.ID, []int64{f.repo.ID})
	require.NoError(t, err)
	assert.Zero(t, latest)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTask{OwnerID: 2, RepoID: f.repo.ID, Index: 1, Title: "t", CreatorID: 2, DriverID: 2, Engine: "claude"}))
	latest, err = LatestDrivenTaskRepo(f.ctx, f.user.ID, []int64{f.repo.ID})
	require.NoError(t, err)
	assert.Equal(t, f.repo.ID, latest)
	latest, err = LatestDrivenTaskRepo(f.ctx, f.user.ID, []int64{f.repo.ID + 1})
	require.NoError(t, err)
	assert.Zero(t, latest, "only among the repos given")
}
