// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/unittest"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	push := []*EventConfig{{Type: "push", Branches: []string{"main"}}}
	stages := [][]string{{"build.yaml"}, {"test.yaml", "lint.yaml"}}
	a := &Trigger{OwnerID: 2, RepoID: 1, Name: "a", CIRepoID: 2, CIRefType: CIRefBranch, CIRef: "main", Stages: stages, Params: map[string]any{"race": true}, Events: push, Enabled: true, CreatedBy: 2}
	b := &Trigger{OwnerID: 2, RepoID: 1, Name: "b", CIRepoID: 2, CIRefType: CIRefNewestTag, CIRef: "v*", Events: push, Enabled: false, CreatedBy: 2}
	other := &Trigger{OwnerID: 3, RepoID: 3, Name: "a", CIRepoID: 3, Events: push, Enabled: true, CreatedBy: 3}
	for _, tr := range []*Trigger{a, b, other} {
		require.NoError(t, InsertTrigger(t.Context(), tr))
	}

	list, err := ListTriggers(t.Context(), 1)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, a.ID, list[0].ID)
	assert.Equal(t, stages, list[0].Stages)
	assert.Equal(t, CIRefNewestTag, list[1].CIRefType)
	assert.False(t, list[1].Enabled)
	assert.NotZero(t, list[0].CreatedUnix)
	assert.Equal(t, map[string]any{"race": true}, list[0].Params)
	assert.Equal(t, push, list[0].Events)

	_, err = GetTrigger(t.Context(), 1, other.ID)
	require.ErrorIs(t, err, util.ErrNotExist)

	other.RepoID = 1 // as if forged by a caller: the update must stay scoped to the stored repo
	other.Enabled = false
	require.NoError(t, UpdateTrigger(t.Context(), other, "enabled"))
	got, err := GetTrigger(t.Context(), 3, other.ID)
	require.NoError(t, err)
	assert.True(t, got.Enabled)

	a.Name = "a2"
	ok, err := UpdateTriggerIfVersion(t.Context(), a, 0, "name")
	require.NoError(t, err)
	require.True(t, ok)
	assert.EqualValues(t, 1, a.Version)
	a.Name = "stale"
	ok, err = UpdateTriggerIfVersion(t.Context(), a, 0, "name")
	require.NoError(t, err)
	assert.False(t, ok, "built from the version before")
	a.Enabled = false
	require.NoError(t, UpdateTrigger(t.Context(), a, "enabled"))
	got, err = GetTrigger(t.Context(), 1, a.ID)
	require.NoError(t, err)
	assert.Equal(t, "a2", got.Name)
	assert.EqualValues(t, 1, got.Version, "enabling isn't an edit")
	other.Name = "forged"
	ok, err = UpdateTriggerIfVersion(t.Context(), other, 0, "name")
	require.NoError(t, err)
	assert.False(t, ok, "scoped to the stored repo")

	require.ErrorIs(t, DeleteTrigger(t.Context(), 1, other.ID), util.ErrNotExist)
	require.NoError(t, DeleteTrigger(t.Context(), 1, a.ID))
	require.ErrorIs(t, DeleteTrigger(t.Context(), 1, a.ID), util.ErrNotExist)
	list, err = ListTriggers(t.Context(), 1)
	require.NoError(t, err)
	assert.Len(t, list, 1)

	nightly := &Trigger{OwnerID: 2, RepoID: 1, Name: "nightly", Events: []*EventConfig{{Type: "schedule", Cron: []string{"0 3 * * *"}}}, Enabled: true, CreatedBy: 2}
	require.NoError(t, InsertTrigger(t.Context(), nightly))
	due, err := ScheduleTriggersWithoutNext(t.Context())
	require.NoError(t, err)
	require.Len(t, due, 1)
	read := *due[0]
	ok, err = MoveScheduleNext(t.Context(), due[0], 100)
	require.NoError(t, err)
	require.True(t, ok)
	ok, err = MoveScheduleNext(t.Context(), &read, 200)
	require.NoError(t, err)
	assert.False(t, ok, "moved since it was read")
	read = *due[0]
	due[0].Name = "nightly2"
	_, err = UpdateTriggerIfVersion(t.Context(), due[0], due[0].Version, "name")
	require.NoError(t, err)
	ok, err = MoveScheduleNext(t.Context(), &read, 300)
	require.NoError(t, err)
	assert.False(t, ok, "edited since it was read")

	require.NoError(t, InsertTriggerHistory(t.Context(), &TriggerHistory{OwnerID: 2, RepoID: 1, TriggerID: b.ID, Action: TriggerHistoryCreate}))
	require.NoError(t, MovePipelineRowsToOwner(t.Context(), 1, 5)) // a transfer
	unittest.AssertExistsAndLoadBean(t, &Trigger{ID: b.ID, OwnerID: 5})
	unittest.AssertExistsAndLoadBean(t, &TriggerHistory{TriggerID: b.ID, OwnerID: 5})
	unittest.AssertExistsAndLoadBean(t, &Trigger{ID: other.ID, OwnerID: 3}) // another repo's rows stay
}
