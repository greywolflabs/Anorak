// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package access_test

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStorePermission checks a store's access for every kind of person on its code repo: org3/repo21 (public, team 7
// writes it) made the store of org3/repo3 (private; team 2 writes it, owners team, collaborators added here).
func TestStorePermission(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 32})
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	siteAdmin, orgOwner, teamWriter, reader, admin, storeOnly := user(1), user(2), user(4), user(5), user(10), user(15)
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: reader.ID, Mode: perm_model.AccessModeRead}))
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: admin.ID, Mode: perm_model.AccessModeAdmin}))
	require.NoError(t, code.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, code))
	perm := func(u *user_model.User) *access_model.Permission {
		p, err := access_model.GetIndividualUserRepoPermission(ctx, store, u)
		require.NoError(t, err)
		return &p
	}

	assert.True(t, perm(storeOnly).CanWrite(unit.TypeCode), "before it is a store, its own team counts")
	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 3, RepoID: store.ID}))
	assert.True(t, perm(storeOnly).CanWrite(unit.TypeCode), "a shared pipeline repository keeps its own access")
	_, err := db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", store.ID).Update(map[string]any{"created_for_repo_id": code.ID})
	require.NoError(t, err)

	type want struct {
		read, writeCode, writeIssues, admin, drafts bool
	}
	check := func(name string, u *user_model.User, w want) {
		p := perm(u)
		assert.Equal(t, w.read, p.CanRead(unit.TypeCode), "%s reads", name)
		assert.Equal(t, w.read, p.CanRead(unit.TypeIssues), "%s reads issues", name)
		assert.False(t, p.CanRead(unit.TypePullRequests), "%s: the store's pull requests are off, so they stay off", name)
		assert.Equal(t, w.writeCode, p.CanWrite(unit.TypeCode), "%s writes the code", name)
		assert.Equal(t, w.writeIssues, p.CanWrite(unit.TypeIssues), "%s writes issues", name)
		assert.Equal(t, w.admin, p.IsAdmin(), "%s is admin", name)
		assert.Equal(t, w.drafts, p.OnlyOwnDrafts(), "%s only saves drafts", name)
		assert.Equal(t, w.writeCode && !w.drafts, p.CanPromote(), "%s promotes", name)
	}
	everything := want{read: true, writeCode: true, writeIssues: true, admin: true}
	check("site admin", siteAdmin, everything)
	check("org owner", orgOwner, everything)
	check("admin collaborator", admin, everything)
	check("team writer", teamWriter, want{read: true, writeCode: true, drafts: true})
	check("read collaborator", reader, want{read: true})
	check("the store's own team, no access to the code", storeOnly, want{})
	check("anonymous, the code private", nil, want{})

	require.NoError(t, anorak_model.SetWritersPromote(ctx, code.OwnerID, code.ID, true))
	check("team writer, writers promote", teamWriter, want{read: true, writeCode: true})
	check("read collaborator, writers promote", reader, want{read: true})

	assert.True(t, access_model.IsUserRealRepoAdmin(ctx, store, admin), "admin on the code is admin on the store")
	assert.False(t, access_model.IsUserRealRepoAdmin(ctx, store, teamWriter))
	ids, err := access_model.GetUserIDsWithAnyUnitAccess(ctx, store, perm_model.AccessModeWrite, unit.TypePullRequests)
	require.NoError(t, err)
	assert.True(t, ids.Contains(teamWriter.ID), "people lists come from the code repo")
	assert.False(t, ids.Contains(storeOnly.ID))
}
