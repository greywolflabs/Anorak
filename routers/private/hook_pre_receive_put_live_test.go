// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"net/http"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/services/contexttest"
	pull_service "gitea.dev/services/pull"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPreReceiveAdminsPutLive pushes to user2/repo2, a pipeline repository where only admins put changes live: someone
// who writes there writes only their draft branch and their own agent tasks' branches, whatever the ref, also with no
// branch rule.
func TestPreReceiveAdminsPutLive(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: store.ID, UserID: 4, Mode: perm_model.AccessModeWrite}))
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: store.ID, UserID: 5, Mode: perm_model.AccessModeWrite}))
	require.NoError(t, store.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, store))
	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 2, RepoID: store.ID, AdminsLive: true}))
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: code.ID, Index: 1, Phase: agent.PhaseBuild, Status: agent.StatusQueued, CreatorID: 4, DriverID: 4}
	require.NoError(t, db.Insert(ctx, task))
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: code.ID, CIRepoID: store.ID, Branch: "repo1/task-1", State: anorak_model.CIBranchReady, MakerID: 4}))

	canWrite := func(userID int64, ref git.RefName) bool {
		mockCtx, resp := contexttest.MockPrivateContext(t, "/")
		ctx := &preReceiveContext{PrivateContext: mockCtx}
		ctx.SetPathParam("owner", store.OwnerName)
		ctx.SetPathParam("repo", store.Name)
		RepoAssignment(ctx.PrivateContext)
		defer ctx.Repo.GitRepo.Close()
		require.True(t, loadContextDoerPermission(ctx.PrivateContext, userID, ""))
		ok := ctx.canWriteCodeRef(ref)
		if !ok {
			assert.Equal(t, http.StatusForbidden, resp.Code, ref)
		}
		return ok
	}
	canMerge := func(userID int64) bool {
		doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID})
		perm, err := access_model.GetDoerRepoPermission(ctx, store, doer)
		require.NoError(t, err)
		ok, err := pull_service.IsUserAllowedToMerge(ctx, &issues_model.PullRequest{BaseRepoID: store.ID, BaseBranch: "master"}, perm, doer)
		require.NoError(t, err)
		return ok
	}
	assert.False(t, canMerge(4), "merging is promoting, also with no branch rule")
	assert.True(t, canMerge(2))
	branch := git.RefNameFromBranch
	assert.True(t, canWrite(4, branch("drafts/4")), "their draft")
	assert.True(t, canWrite(4, branch("repo1/task-1")), "their agent task's branch")
	assert.False(t, canWrite(4, branch("master")), "production, unprotected")
	assert.False(t, canWrite(4, branch("drafts/5")), "another person's draft")
	assert.False(t, canWrite(4, branch("feature")), "any other branch")
	assert.False(t, canWrite(4, git.RefNameFromTag("v1")), "a tag")
	assert.False(t, canWrite(4, git.RefNameFromTag("drafts/4")), "a tag named like their draft")
	assert.False(t, canWrite(5, branch("repo1/task-1")), "another driver's task branch")
	assert.True(t, canWrite(2, branch("master")), "the owner promotes")

	_, err := db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 5})
	require.NoError(t, err)
	assert.True(t, canWrite(5, branch("repo1/task-1")), "a handed-on task's branch is its new driver's")
	assert.False(t, canWrite(4, branch("repo1/task-1")), "and no longer the old one's")

	_, err = anorak_model.SetAdminsPutLive(ctx, store.ID, false)
	require.NoError(t, err)
	assert.True(t, canWrite(4, branch("master")), "everyone who writes puts changes live")
	assert.True(t, canWrite(4, git.RefNameFromTag("v1")))
	assert.True(t, canMerge(4))
}
