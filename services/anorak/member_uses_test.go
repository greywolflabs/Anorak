// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// org3 owns repo3 (teams Owners and team1 have it) and the public repo32 (Owners and test_team, whose only member is
// user15); user2 is in both of the first two, user5 in none.
func TestMemberPipelineRepos(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := func(id int64) *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
	for _, id := range []int64{2, 3, 32} {
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo(id)))
	}
	visibleIDs := func(id int64) []int64 {
		repos, err := ListVisiblePipelineRepos(ctx, repo(id))
		require.NoError(t, err)
		ids := make([]int64, 0, len(repos))
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
		return ids
	}
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	assert.Equal(t, []int64{2}, visibleIDs(1), "off by default")

	require.ErrorIs(t, SetMembersOwnRepos(ctx, admin, repo(2), true), util.ErrInvalidArgument, "a user's pipeline repo isn't shared")
	for _, id := range []int64{3, 32} {
		require.NoError(t, SetMembersOwnRepos(ctx, admin, repo(id), true))
	}
	assert.Equal(t, []int64{2, 32, 3}, visibleIDs(1), "own first, then by owner and name")
	assert.Equal(t, []int64{32, 3}, visibleIDs(5), "an org's repo uses its own only")

	require.NoError(t, db.Insert(ctx, &repo_model.Collaboration{RepoID: 3, UserID: 5, Mode: perm.AccessModeRead}))
	assert.Empty(t, visibleIDs(4), "a collaborator isn't a team member")

	assert.Equal(t, []int64{32}, visibleIDs(17))
	_, err := db.GetEngine(ctx).ID(7).Cols("authorize").Update(&organization.Team{AccessMode: perm.AccessModeNone})
	require.NoError(t, err)
	assert.Empty(t, visibleIDs(17), "a public repo needs team read too")
	require.NoError(t, db.Insert(ctx, &organization.TeamUnit{OrgID: 3, TeamID: 7, Type: unit.TypeCode, AccessMode: perm.AccessModeRead}))
	assert.Equal(t, []int64{32}, visibleIDs(17), "the team's code unit gives read")

	ok, reason, err := CanUsePipelineRepo(ctx, repo(4), repo(3))
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, anorak_model.UseOffNoTeamRead, reason)
	require.NoError(t, anorak_model.InsertTrigger(ctx, &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: "build", CIRepoID: 3, Enabled: true, CreatedBy: 2}))
	linkTriggerCIRepo(ctx, admin, repo(1), 3)
	linked, err := anorak_model.IsCILinked(ctx, 1, 3)
	require.NoError(t, err)
	assert.True(t, linked, "a member's use links its pipeline repo")
}

func TestCheckMemberUses(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := func(id int64) *repo_model.Repository {
		return unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})
	}
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	for _, id := range []int64{2, 3} {
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, repo(id)))
	}
	require.NoError(t, SetMembersOwnRepos(ctx, admin, repo(3), true))
	member := &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: "org", CIRepoID: 3, Enabled: true, CreatedBy: 2}
	own := &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: "own", CIRepoID: 2, Enabled: true, CreatedBy: 2}
	require.NoError(t, anorak_model.InsertTrigger(ctx, member))
	require.NoError(t, anorak_model.InsertTrigger(ctx, own))
	use := func(id int64) *anorak_model.Trigger {
		got, err := anorak_model.GetTrigger(ctx, 1, id)
		require.NoError(t, err)
		return got
	}
	require.NoError(t, CheckMemberUses(ctx, 0))
	assert.True(t, use(member.ID).Enabled)

	teams := []*organization.TeamUser{{OrgID: 3, TeamID: 1, UID: 2}, {OrgID: 3, TeamID: 2, UID: 2}}
	for _, tu := range teams {
		_, err := db.GetEngine(ctx).Delete(tu)
		require.NoError(t, err)
	}
	require.NoError(t, CheckMemberUses(ctx, 0))
	got := use(member.ID)
	assert.False(t, got.Enabled)
	assert.Equal(t, anorak_model.UseOffNoTeamRead, got.OffReason)
	assert.True(t, use(own.ID).Enabled, "a use of its own owner's pipeline repo stays")
	history, err := db.Find[anorak_model.TriggerHistory](ctx, anorak_model.FindTriggerHistoryOptions{RepoID: 1, TriggerID: member.ID})
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.Equal(t, anorak_model.TriggerHistoryDisable, history[0].Action)
	assert.Equal(t, user_model.ActionsUserID, history[0].DoerID)

	by := TriggerChangeBy{Doer: admin}
	off := &UseOffError{}
	require.ErrorAs(t, SetTriggerEnabled(ctx, repo(1), by, member.ID, true), &off)
	assert.Equal(t, anorak_model.UseOffNoTeamRead, off.Reason)

	require.NoError(t, db.Insert(ctx, teams[1]))
	require.NoError(t, SetTriggerEnabled(ctx, repo(1), by, member.ID, true))
	got = use(member.ID)
	assert.True(t, got.Enabled)
	assert.Empty(t, got.OffReason, "turning it on clears the reason")

	require.NoError(t, SetMembersOwnRepos(ctx, admin, repo(3), false))
	got = use(member.ID)
	assert.False(t, got.Enabled, "turning sharing off turns its uses off at once")
	assert.Equal(t, anorak_model.UseOffNotShared, got.OffReason)

	require.NoError(t, SetMembersOwnRepos(ctx, admin, repo(3), true))
	require.NoError(t, CheckMemberUses(ctx, 0))
	got = use(member.ID)
	assert.False(t, got.Enabled, "access back leaves it off")
	assert.Empty(t, got.OffReason, "with nothing left to say")
	_, err = db.GetEngine(ctx).Delete(teams[1])
	require.NoError(t, err)
	require.NoError(t, CheckMemberUses(ctx, 0))
	assert.Equal(t, anorak_model.UseOffNoTeamRead, use(member.ID).OffReason, "a use already off gets the reason too")
}
