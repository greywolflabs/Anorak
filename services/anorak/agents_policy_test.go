// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentPolicyStopsWhomItLeavesOut(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	first, second := f.create(), f.create()

	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 2, anorak_model.AgentPolicyOwner))
	assert.Empty(t, f.task(first).PendingStop, "the owner's own work goes on")
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 2, 1, anorak_model.AgentPolicyOwner))
	assert.Equal(t, anorak_model.StopAccessRevoked, f.task(first).PendingStop, "a new owner stops the old one's work")

	// a task that started while the policy changed has no mark; reconciliation stops it all the same
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTask)).Where("repo_id = ? AND `index` = ?", f.repo.ID, second).
		Update(map[string]any{"pending_stop": ""})
	require.NoError(t, err)
	require.NoError(t, ReconcileAgents(f.ctx))
	for _, index := range []int64{first, second} {
		assert.False(t, f.task(index).Status.IsActive(), "task %d stopped", index)
	}
	events, _, err := ListAgentEvents(f.ctx, f.repo, second, 0, 0)
	require.NoError(t, err)
	assert.Contains(t, string(events[len(events)-1].Data), anorak_model.StopAccessRevoked)
}
