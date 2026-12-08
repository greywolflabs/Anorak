// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuiltinRunnerMatching(t *testing.T) {
	builtin := &ActionRunner{UUID: BuiltinRunnerUUID, AgentLabels: []string{"anorak"}}
	for runsOn, want := range map[string]bool{"anorak": true, "ANORAK": true, "linux": false, "anorak:docker://alpine": false} {
		assert.Equal(t, want, builtin.CanMatchLabels([]string{runsOn}), runsOn)
	}
	assert.False(t, builtin.CanMatchLabels([]string{"anorak", "linux"}), "only a job that runs on anorak alone")
	assert.False(t, builtin.CanMatchLabels(nil))
	assert.False(t, builtin.EditableInContext(0, 0), "not even an admin edits it")
}

func TestEnsureBuiltinRunner(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	first, err := EnsureBuiltinRunner(ctx)
	require.NoError(t, err)
	assert.Empty(t, first.Token, "the token is never kept")
	second, err := EnsureBuiltinRunner(ctx)
	require.NoError(t, err)
	assert.Equal(t, first.ID, second.ID)
	stored := unittest.AssertExistsAndLoadBean(t, &ActionRunner{ID: first.ID})
	assert.NotEqual(t, first.TokenHash, stored.TokenHash, "a new token on every start")
	assert.True(t, stored.HasCancellingSupport)

	assert.ErrorIs(t, DeleteRunner(ctx, first.ID), ErrBuiltinRunner)
	_, err = db.DeleteByID[ActionRunner](ctx, first.ID) // soft-deleted behind Anorak's back
	require.NoError(t, err)
	restored, err := EnsureBuiltinRunner(ctx)
	require.NoError(t, err)
	assert.Equal(t, first.ID, restored.ID)
	unittest.AssertExistsAndLoadBean(t, &ActionRunner{ID: first.ID})

	require.NoError(t, db.Insert(ctx, &ActionRunner{Name: "no-uuid", UUID: "no-uuid", TokenHash: "no-uuid"}))
	_, err = db.GetEngine(ctx).Exec("UPDATE action_runner SET uuid = NULL WHERE name = ?", "no-uuid")
	require.NoError(t, err)
	listed, err := db.Find[ActionRunner](ctx, FindRunnerOptions{})
	require.NoError(t, err)
	assert.NotContains(t, runnerIDs(listed), first.ID)
	assert.Contains(t, runnerNames(listed), "no-uuid", "a runner row without a UUID stays listed")
	listed, err = db.Find[ActionRunner](ctx, FindRunnerOptions{WithBuiltin: true})
	require.NoError(t, err)
	assert.Contains(t, runnerIDs(listed), first.ID)

	require.NoError(t, db.Insert(ctx, &ActionTask{RunnerID: first.ID, Status: StatusRunning, TokenHash: "builtin-task"}))
	require.NoError(t, db.Insert(ctx, &ActionTask{RunnerID: first.ID + 1, Status: StatusRunning, TokenHash: "other-task"}))
	tasks, err := db.Find[ActionTask](ctx, FindTaskOptions{Status: StatusRunning, NotBuiltin: true})
	require.NoError(t, err)
	for _, task := range tasks {
		assert.NotEqual(t, first.ID, task.RunnerID, "the cleaners never see the built-in runner's tasks")
	}
	assert.NotEmpty(t, tasks)
}

func runnerNames(rs []*ActionRunner) []string {
	names := make([]string, 0, len(rs))
	for _, r := range rs {
		names = append(names, r.Name)
	}
	return names
}

func runnerIDs(rs []*ActionRunner) []int64 {
	ids := make([]int64, 0, len(rs))
	for _, r := range rs {
		ids = append(ids, r.ID)
	}
	return ids
}
