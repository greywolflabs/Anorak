// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package access_test

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPendingStorePermission: org3/repo21 (public, team 7 writes it), made the pipeline store of org3/repo3 by an older
// version and not converted yet, is locked to all but its owners until the upgrade converts it, and is then an
// ordinary pipeline repository.
func TestPendingStorePermission(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	code := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3})
	store := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 32})
	user := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }
	siteAdmin, orgOwner, teamWriter, reader, admin, storeOnly := user(1), user(2), user(4), user(5), user(10), user(15)
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: reader.ID, Mode: perm_model.AccessModeRead}))
	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: code.ID, UserID: admin.ID, Mode: perm_model.AccessModeAdmin}))
	_, err := db.GetEngine(ctx).Table("collaboration").Where("repo_id = ? AND user_id = ?", store.ID, admin.ID).Update(map[string]any{"mode": perm_model.AccessModeAdmin}) // a write collaborator in the fixtures
	require.NoError(t, err)
	require.NoError(t, code.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, code))
	require.NoError(t, store.LoadOwner(ctx))
	require.NoError(t, access_model.RecalculateAccesses(ctx, store))
	perm := func(u *user_model.User) *access_model.Permission {
		p, err := access_model.GetIndividualUserRepoPermission(ctx, store, u)
		require.NoError(t, err)
		return &p
	}
	team7 := unittest.AssertExistsAndLoadBean(t, &organization.Team{ID: 7})

	require.True(t, perm(storeOnly).CanWrite(unit.TypeCode), "before it is a store, its own team counts")
	require.NoError(t, db.Insert(ctx, &anorak_model.PipelineRepo{OwnerID: 3, RepoID: store.ID, CreatedFor: code.ID}))
	for name, u := range map[string]*user_model.User{"site admin": siteAdmin, "org owner": orgOwner} {
		assert.True(t, perm(u).CanWrite(unit.TypeCode), "%s keeps it", name)
	}
	for name, u := range map[string]*user_model.User{"admin collaborator of both": admin, "team writer": teamWriter, "read collaborator of the code": reader, "its own team": storeOnly, "anonymous": nil} {
		assert.False(t, perm(u).HasAnyUnitAccessOrPublicAccess(), "%s gets nothing", name)
	}
	assert.False(t, access_model.IsUserRealRepoAdmin(ctx, store, admin))
	assert.True(t, access_model.IsUserRealRepoAdmin(ctx, store, orgOwner))
	ids, err := access_model.GetUserIDsWithAnyUnitAccess(ctx, store, perm_model.AccessModeRead, unit.TypeCode)
	require.NoError(t, err)
	assert.Empty(t, ids, "no lists of people")
	promotes, err := access_model.TeamCanPromote(ctx, team7, store)
	require.NoError(t, err)
	assert.False(t, promotes)

	_, err = db.GetEngine(ctx).Table("branci_pipeline_repo").Where("repo_id = ?", store.ID).Update(map[string]any{"created_for_repo_id": 0, "converted_from": code.ID, "admins_put_live": true})
	require.NoError(t, err)
	p := perm(storeOnly)
	assert.True(t, p.CanWrite(unit.TypeCode), "converted, its own rows count")
	assert.True(t, p.OnlyOwnDrafts(), "and only admins put changes live")
	assert.False(t, p.CanPromote())
	assert.True(t, perm(admin).CanPromote())
	assert.False(t, perm(reader).CanWrite(unit.TypeCode), "the code repo's people get nothing from it")
	promotes, err = access_model.TeamCanPromote(ctx, team7, store)
	require.NoError(t, err)
	assert.False(t, promotes, "a writing team only saves drafts")
}
