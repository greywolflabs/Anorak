// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentLeaseBranch: a lease reads its task branch's head as git has it and the checkpoint to compare it with.
func TestAgentLeaseBranch(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)

	planning := f.create()
	attempt, gen := f.lease(planning)
	got, err := AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseBranch{}, got, "no branch before the first build turn")
	f.must(planning, AgentCommand{Op: OpStop})

	task := approvedTask(t, f)
	defer setBranch(t, f, task.Branch, "") // the fixture's repo outlives the test
	attempt, gen = f.lease(task.Index)
	got, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseBranch{Head: task.BranchSHA, Checkpoint: task.BranchSHA}, got)

	const pushed = "985f0301dba5e7b34be866819cd15ad3d8f508ee"
	setBranch(t, f, task.Branch, pushed)
	got, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseBranch{Head: pushed, Checkpoint: task.BranchSHA}, got)

	_, err = IngestRunnerBatch(f.ctx, f.repo, task.Index, runner.ID, attempt, gen, []RunnerEvent{runnerEvent(agent.KindCheckpoint, task.TurnID, agent.Checkpoint{SHA: pushed, Branch: task.Branch})})
	require.NoError(t, err)
	got, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseBranch{Head: pushed, Checkpoint: pushed}, got)

	setBranch(t, f, task.Branch, "")
	got, err = AgentLeaseBranch(f.ctx, runner, attempt, gen)
	require.NoError(t, err)
	assert.Equal(t, &agent.LeaseBranch{Checkpoint: pushed}, got, "a missing branch has no head")

	_, err = AgentLeaseBranch(f.ctx, runner, attempt, gen+1)
	assertAgentErr(t, err, "fenced")
}
