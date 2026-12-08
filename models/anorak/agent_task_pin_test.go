// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentTaskPins(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	require.NoError(t, PinAgentTask(ctx, 2, 1, 4))
	require.NoError(t, PinAgentTask(ctx, 2, 1, 6))
	require.NoError(t, PinAgentTask(ctx, 2, 1, 4)) // again: still one, still where it was
	require.NoError(t, PinAgentTask(ctx, 2, 3, 4))
	require.NoError(t, PinAgentTask(ctx, 5, 1, 4)) // someone else's
	pins, err := AgentTaskPins(ctx, 2, 1)
	require.NoError(t, err)
	assert.Equal(t, []int64{6, 4}, pins)
	all, err := AgentTaskPinsOf(ctx, 2, 2)
	require.NoError(t, err)
	assert.Equal(t, [][2]int64{{3, 4}, {1, 6}}, [][2]int64{{all[0].RepoID, all[0].TaskIndex}, {all[1].RepoID, all[1].TaskIndex}}, "every repo's, the latest first, as many as asked")

	tasks := []*AgentTask{{ID: 10, RepoID: 1, Index: 4}, {ID: 11, RepoID: 1, Index: 5}, {ID: 12, RepoID: 3, Index: 4}}
	pinned, err := AgentTasksPinned(ctx, 2, tasks)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{10: true, 12: true}, pinned)

	require.NoError(t, UnpinAgentTask(ctx, 2, 1, 6))
	_, err = DeleteAgentTaskRows(ctx, &AgentTask{ID: 99, RepoID: 1, Index: 4})
	require.NoError(t, err)
	pins, err = AgentTaskPins(ctx, 2, 1)
	require.NoError(t, err)
	assert.Empty(t, pins)
	n, err := db.GetEngine(ctx).Count(new(AgentTaskPin))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "only the other repo's pin is left")

	require.NoError(t, DeleteAgentRowsByRepo(ctx, 3))
	n, err = db.GetEngine(ctx).Count(new(AgentTaskPin))
	require.NoError(t, err)
	assert.Zero(t, n)
}
