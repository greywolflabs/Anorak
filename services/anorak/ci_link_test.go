// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	audit_model "gitea.dev/models/audit"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCILinks(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.PipelineRepo), new(anorak_model.CILink)))
	ids := func(repos []*repo_model.Repository, err error) []int64 {
		require.NoError(t, err)
		ids := make([]int64, 0, len(repos))
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
		return ids
	}
	// user2: repo1 links CI repos repo2 and repo15; org3's repo3 is a CI repo with another owner
	for _, id := range []int64{2, 15, 3} {
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})))
	}
	for _, ci := range []int64{2, 15, 3, 2} {
		_, err := anorak_model.AddCILink(ctx, 1, ci, 2)
		require.NoError(t, err)
	}
	unittest.AssertCount(t, &anorak_model.CILink{RepoID: 1, CIRepoID: 2}, 1)
	added, err := anorak_model.AddCILink(ctx, 1, 2, 2)
	require.NoError(t, err)
	assert.False(t, added, "linking twice changes nothing")

	assert.Equal(t, []int64{15, 2}, ids(anorak_model.ListCILinks(ctx, 1)), "by name; another owner's pipeline repo doesn't count")
	assert.Equal(t, []int64{1}, ids(anorak_model.ListCILinkUsers(ctx, 2)))
	assert.Empty(t, ids(anorak_model.ListCILinkUsers(ctx, 3)), "nor from its side")
	linked, err := anorak_model.IsCILinked(ctx, 1, 3)
	require.NoError(t, err)
	assert.False(t, linked)

	require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, 15))
	assert.Equal(t, []int64{2}, ids(anorak_model.ListCILinks(ctx, 1)))
	unittest.AssertCount(t, &anorak_model.CILink{CIRepoID: 15}, 0)

	removed, err := anorak_model.RemoveCILink(ctx, 1, 2)
	require.NoError(t, err)
	assert.True(t, removed)
	assert.Empty(t, ids(anorak_model.ListCILinks(ctx, 1)))

	require.NoError(t, anorak_model.MarkPipelineRepoFor(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 16}), 1))
	_, err = anorak_model.AddCILink(ctx, 1, 16, 2)
	require.NoError(t, err)
	_, err = anorak_model.RemoveCILink(ctx, 1, 16)
	require.NoError(t, err)
	store, err := anorak_model.OwnStoreOf(ctx, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 16, store.ID, "unlinking keeps where it came from")

	_, err = anorak_model.AddCILink(ctx, 1, 16, 2)
	require.NoError(t, err)
	require.NoError(t, anorak_model.MovePipelineRowsToOwner(ctx, 1, 3))
	unittest.AssertCount(t, &anorak_model.CILink{RepoID: 1}, 0)

	_, err = anorak_model.AddCILink(ctx, 1, 16, 2)
	require.NoError(t, err)
	require.NoError(t, anorak_model.DeletePipelineRowsByRepo(ctx, 16))
	unittest.AssertCount(t, &anorak_model.CILink{}, 0)

	// user2/repo2 is private: a viewer of CI repo repo1 who can't see it isn't told it uses repo1
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})))
	_, err = anorak_model.AddCILink(ctx, 2, 1, 2)
	require.NoError(t, err)
	readable := func(uid int64) []int64 {
		return ids(anorak_model.ListReadableCILinkUsers(ctx, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: uid}), 1))
	}
	assert.Equal(t, []int64{2}, readable(2))
	assert.Empty(t, readable(4))

	require.NoError(t, anorak_model.UnmarkPipelineRepo(ctx, 1))
	require.NoError(t, db.Insert(ctx, &anorak_model.CILink{RepoID: 2, CIRepoID: 1})) // an add that raced the unmark
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})))
	unittest.AssertCount(t, &anorak_model.CILink{CIRepoID: 1}, 0)
}

func TestLeaseCILinks(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.PipelineRepo), new(anorak_model.CILink)))
	require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}))) // private
	_, err := anorak_model.AddCILink(ctx, 1, 2, 2)
	require.NoError(t, err)

	code := &agent.LeaseRepo{ID: 1}
	require.NoError(t, leaseCILinks(ctx, code, 2))
	assert.Equal(t, []string{"user2/repo2"}, code.CILinks)
	code = &agent.LeaseRepo{ID: 1}
	require.NoError(t, leaseCILinks(ctx, code, 4))
	assert.Empty(t, code.CILinks, "a turn isn't told of a repo its account can't read")

	for _, id := range []int64{15, 33} { // a private code repo and another public one
		_, err = anorak_model.AddCILink(ctx, id, 2, 2)
		require.NoError(t, err)
	}
	ci := &agent.LeaseRepo{ID: 2, CIRepo: true}
	require.NoError(t, leaseCILinks(ctx, ci, 2))
	assert.Len(t, ci.CIUsedBy, 2, "only public repos, which every reader of the task may see")
	assert.NotContains(t, ci.CIUsedBy, "user2/repo15")
	assert.Empty(t, ci.CILinks)
	names, err := anorak_model.ListPublicCILinkUsers(ctx, 2, 1)
	require.NoError(t, err)
	assert.Len(t, names, 1, "the query stops at the limit")
}

func TestCILinksFromTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(system_model.AppState), new(anorak_model.Trigger), new(anorak_model.PipelineRepo), new(anorak_model.CILink)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(system_model.AppState))) })
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	for _, id := range []int64{2, 15, 3} { // user2's repo2 and repo15, org3's repo3
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})))
	}
	for i, ci := range []int64{2, 2, 3} {
		require.NoError(t, anorak_model.InsertTrigger(ctx, &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: strconv.Itoa(i), CIRepoID: ci, CreatedBy: 2}))
	}
	linkedIDs := func() []int64 {
		repos, err := anorak_model.ListCILinks(ctx, 1)
		require.NoError(t, err)
		ids := make([]int64, 0, len(repos))
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
		return ids
	}

	_, err := resolveCIRepo(ctx, repo, "")
	require.Error(t, err, "two pipeline repos and no link: name one")

	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	require.NoError(t, BackfillCILinks(ctx))
	assert.Equal(t, []int64{2}, linkedIDs(), "another owner's pipeline repo isn't linked")
	events := auditEvents(t, 1)
	require.Len(t, events, 1)
	assert.Equal(t, audit_model.RepositoryAnorakCILinkAdd, events[0].Action)
	assert.Contains(t, events[0].Metadata, `"backfill":true`)

	ci, err := resolveCIRepo(ctx, repo, "")
	require.NoError(t, err)
	assert.EqualValues(t, 2, ci.ID, "the one linked pipeline repo is the default")

	_, err = anorak_model.RemoveCILink(ctx, 1, 2)
	require.NoError(t, err)
	require.NoError(t, BackfillCILinks(ctx))
	assert.Empty(t, linkedIDs(), "the backfill runs once, so an unlink stays")

	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	linkTriggerCIRepo(ctx, doer, repo, 15)
	linkTriggerCIRepo(ctx, doer, repo, 3)
	assert.Equal(t, []int64{15}, linkedIDs(), "saving a trigger links its pipeline repo of the same owner")
}

func TestReservedCIBranchMade(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // branch2 at 985f03, pushed by user1
	made := func(branch, sha string, makerID int64) bool {
		return reservedCIBranchMade(ctx, repo, &anorak_model.AgentCIBranch{Branch: branch, BaseSHA: sha, MakerID: makerID})
	}
	assert.True(t, made("branch2", "985f0301dba5e7b34be866819cd15ad3d8f508ee", 1), "its maker's push made it, so the task's delete takes it")
	assert.False(t, made("branch2", "985f0301dba5e7b34be866819cd15ad3d8f508ee", 2), "someone else pushed it")
	assert.False(t, made("branch2", "65f1bf27bc3bf70f64657658635e66094edbcb4d", 1), "it moved past the base")
	assert.False(t, made("no-such-branch", "985f0301dba5e7b34be866819cd15ad3d8f508ee", 1))
}

func TestDropUnusedCILinks(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(system_model.AppState), new(anorak_model.Trigger), new(anorak_model.PipelineRepo), new(anorak_model.CILink)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(system_model.AppState))) })
	for _, id := range []int64{2, 15} { // user2's repo2 and repo15
		require.NoError(t, anorak_model.MarkPipelineRepo(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: id})))
	}
	require.NoError(t, anorak_model.MarkPipelineRepoFor(ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 16}), 1)) // repo1's own store
	for _, ci := range []int64{2, 15, 16} {
		_, err := anorak_model.AddCILink(ctx, 1, ci, 2)
		require.NoError(t, err)
	}
	require.NoError(t, anorak_model.InsertTrigger(ctx, &anorak_model.Trigger{OwnerID: 2, RepoID: 1, Name: "use", CIRepoID: 15, CreatedBy: 2}))
	linkedIDs := func() []int64 {
		repos, err := anorak_model.ListCILinks(ctx, 1)
		require.NoError(t, err)
		ids := make([]int64, 0, len(repos))
		for _, r := range repos {
			ids = append(ids, r.ID)
		}
		slices.Sort(ids)
		return ids
	}

	defer test.MockVariableValue(&setting.Audit.RecordOutput, setting.AuditRecordOutputDatabase)()
	require.NoError(t, DropUnusedCILinks(ctx))
	assert.Equal(t, []int64{15, 16}, linkedIDs(), "the unused link goes; a used one and the own store's stay")
	done, err := system_model.GetAppStateContent(ctx, ciLinksFollowUsesKey)
	require.NoError(t, err)
	assert.Equal(t, "done", done)
	events := auditEvents(t, 1)
	require.Len(t, events, 1)
	assert.Equal(t, audit_model.RepositoryAnorakCILinkRemove, events[0].Action)
	assert.Contains(t, events[0].Metadata, `"unused":true`)

	_, err = anorak_model.AddCILink(ctx, 1, 2, 2) // linked by hand afterwards, over REST or by an agent
	require.NoError(t, err)
	require.NoError(t, DropUnusedCILinks(ctx))
	assert.Equal(t, []int64{2, 15, 16}, linkedIDs(), "it runs once: a later link by hand stays")
}
