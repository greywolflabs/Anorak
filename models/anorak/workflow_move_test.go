// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaimWorkflowMove(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	var held string
	claim := func(closedTask int64, token string) bool {
		got, ok, err := ClaimWorkflowMove(ctx, 2, 1, closedTask, token)
		require.NoError(t, err)
		held = got
		return ok
	}
	assert.True(t, claim(0, "a"))
	assert.False(t, claim(0, "b"), "one start at a time")
	require.NoError(t, FinishWorkflowMoveClaim(ctx, 1, "b", 0))
	assert.False(t, claim(0, "b"), "only its own start gives a claim up")
	require.NoError(t, FinishWorkflowMoveClaim(ctx, 1, "a", 0))
	assert.True(t, claim(0, "c"), "a failed start gives it up")

	require.NoError(t, FinishWorkflowMoveClaim(ctx, 1, "c", 42))
	assert.False(t, claim(0, "d"), "task 42 holds it")
	assert.False(t, claim(41, "d"), "only the recorded task, found closed, frees it")
	assert.True(t, claim(42, "d"))

	_, err := db.GetEngine(ctx).ID(int64(1)).Cols("claimed_unix").Update(&WorkflowMove{ClaimedUnix: timeutil.TimeStampNow().Add(-600)})
	require.NoError(t, err)
	assert.True(t, claim(0, "e"), "a start that died long ago gives it up")
	assert.Equal(t, "d", held, "with its token, so its create answers again")
	require.NoError(t, FinishWorkflowMoveClaim(ctx, 1, "d", 7))

	require.NoError(t, SetWorkflowMoveDismissed(ctx, 2, 1, true))
	m, err := GetWorkflowMove(ctx, 1)
	require.NoError(t, err)
	assert.EqualValues(t, 7, m.TaskIndex, "either start records the one task")
	assert.True(t, m.Dismissed)
}
