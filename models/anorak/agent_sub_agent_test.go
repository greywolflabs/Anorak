// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentSubAgentRows(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	for _, row := range []*AgentSubAgent{
		{OwnerID: 2, RepoID: 1, TaskID: 10, Seq: 9, TurnID: "t1", CallID: "b", Status: SubAgentRunning},
		{OwnerID: 2, RepoID: 1, TaskID: 10, Seq: 5, TurnID: "t1", CallID: "a", Status: SubAgentOK, OpenSteps: []string{"s1"}},
		{OwnerID: 2, RepoID: 1, TaskID: 10, Seq: 20, TurnID: "t2", CallID: "a", Status: SubAgentRunning},
		{OwnerID: 2, RepoID: 3, TaskID: 11, Seq: 5, TurnID: "t3", CallID: "a", Status: SubAgentRunning},
	} {
		require.NoError(t, db.Insert(ctx, row))
	}
	turn, err := AgentSubAgentsOfTurn(ctx, 10, "t1")
	require.NoError(t, err)
	require.Len(t, turn, 2)
	assert.Equal(t, []string{"a", "b"}, []string{turn[0].CallID, turn[1].CallID}, "in the order they started")
	assert.Equal(t, []string{"s1"}, turn[0].OpenSteps)
	all, err := AgentSubAgentsOfTask(ctx, 10)
	require.NoError(t, err)
	assert.Len(t, all, 3)

	require.NoError(t, MoveAgentRowsToOwner(ctx, 1, 5))
	moved, err := AgentSubAgentsOfTask(ctx, 10)
	require.NoError(t, err)
	assert.EqualValues(t, 5, moved[0].OwnerID, "a transfer moves them with the task")

	_, err = DeleteAgentTaskRows(ctx, &AgentTask{ID: 10, RepoID: 1, Index: 1})
	require.NoError(t, err)
	n, err := db.GetEngine(ctx).Count(new(AgentSubAgent))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "they go with their task")
	require.NoError(t, DeleteAgentRowsByRepo(ctx, 3))
	n, err = db.GetEngine(ctx).Count(new(AgentSubAgent))
	require.NoError(t, err)
	assert.Zero(t, n, "and with their repo")
}
