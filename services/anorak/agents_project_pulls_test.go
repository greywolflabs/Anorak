// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPullReviewTaskProjection(t *testing.T) {
	f := newAgentsFixture(t)
	index, err := anorak_model.NextAgentTaskIndex(f.ctx, f.repo.ID)
	require.NoError(t, err)
	origin := &agent.NodeOrigin{Pull: &agent.PullOrigin{ID: 3, Index: 7}}
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindTaskCreated, repoUser, agent.TaskCreated{
		Title: "Reviews of pull request #7", BaseBranch: "master", Engine: "claude", DriverID: f.user.ID, Text: "Reviews of pull request #7", Origin: origin,
	})))
	task := f.task(index)
	assert.EqualValues(t, 3, task.PullID)
	assert.True(t, task.Unlisted, "hidden from every task list")
	assert.Equal(t, agent.StatusIdle, task.Status, "it starts idle, without a turn")
	assert.Empty(t, task.TurnID)

	reviewer := agent.Copy{ID: 5, AIModel: agent.AIModel{Engine: "claude"}}
	plain := agent.ReviewRequested{Reviewer: reviewer, ReviewRange: agent.ReviewRange{BaseSHA: repoSHA1, HeadSHA: repoSHA2}}
	assert.ErrorIs(t, f.writeRaw(index, repoEvent(agent.KindReviewRequested, repoSystem, plain)), agent.ErrDamaged, "its round names the pull request")
	assert.ErrorIs(t, f.writeRaw(index, repoEvent(agent.KindPullReviewDropped, repoSystem, agent.PullReviewDropped{Turn: newAgentID(), Reason: "gone"})), agent.ErrDamaged)

	change := agent.ReviewRange{BaseSHA: repoSHA1, HeadSHA: repoSHA2, Pull: &agent.PullReview{Number: 7, PullRef: "refs/pull/7/head", Title: "Add b", Author: "sam", Base: "master", Full: true}}
	review := func() []agent.Envelope {
		started := repoEvent(agent.KindTurnStarted, repoSystem, agent.TurnStarted{Mode: agent.PhaseReview, Identity: agent.TurnIdentity{DriverID: f.user.ID}, Review: &change})
		started.Turn = newAgentID()
		return []agent.Envelope{repoEvent(agent.KindReviewRequested, repoSystem, agent.ReviewRequested{Reviewer: reviewer, ReviewRange: change, RequestIDs: []string{"comment:9"}}), started}
	}
	assert.ErrorIs(t, f.writeRaw(index, repoEvent(agent.KindReviewRequested, repoSystem, agent.ReviewRequested{Reviewer: reviewer, ReviewRange: change})),
		agent.ErrDamaged, "a round names its requests")
	require.NoError(t, f.writeRaw(index, review()...))
	task = f.task(index)
	assert.Equal(t, agent.StatusQueued, task.Status)
	require.NoError(t, f.writeRaw(index, repoEvent(agent.KindPullReviewDropped, repoSystem, agent.PullReviewDropped{Turn: task.TurnID, Reason: agent.PullDropClosed})))
	other := f.create()
	assert.ErrorIs(t, f.writeRaw(other, repoEvent(agent.KindPullReviewDropped, repoSystem, agent.PullReviewDropped{Turn: newAgentID(), Reason: agent.PullDropClosed})),
		agent.ErrDamaged, "only on a pull request's task")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	task = f.task(index)
	assert.EqualValues(t, 3, task.PullID, "a rebuild gives the same")
	assert.True(t, task.Unlisted)
	assert.Equal(t, agent.StatusStopped, task.Status, "stopped as recovered, as every active task")
	require.NoError(t, f.writeRaw(index, review()...))
	assert.Equal(t, agent.StatusQueued, f.task(index).Status, "a round starts again from stopped")
}
