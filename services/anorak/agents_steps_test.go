// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func planRevisionSteps(t *testing.T, f *agentsFixture, revisionID string) []agent.Step {
	rev, has, err := db.Get[anorak_model.AgentPlanRevision](f.ctx, builder.Eq{"revision_id": revisionID})
	require.NoError(t, err)
	require.True(t, has)
	return rev.Steps
}

// TestAgentPlanSteps: a planning turn's lease offers set_steps while the repo makes issues for tasks; the steps ride on
// the plan revision, or on the turn's end when set_steps came after it; Edit plan keeps, replaces or drops them.
func TestAgentPlanSteps(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.True(t, lease.SetSteps)
	turn, _, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetAgentRepoAutoIssues(f.ctx, f.repo.ID, false))
	offered, err := leaseSetSteps(f.ctx, f.repo, f.task(index), turn)
	require.NoError(t, err)
	assert.False(t, offered, "the repo makes no issues for tasks")
	require.NoError(t, anorak_model.SetAgentRepoAutoIssues(f.ctx, f.repo.ID, true))

	steps := []agent.Step{{Title: "Models", Text: "The tables"}, {Title: "Page"}}
	first, second := newAgentID(), newAgentID()
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, runner.ID, lease.Attempt, lease.Gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, lease.Turn, agent.PlanRevised{RevisionID: first, Number: 1, Text: "the plan", Steps: []agent.Step{{Title: "One"}}}),
		runnerEvent(agent.KindPlanRevised, lease.Turn, agent.PlanRevised{RevisionID: second, Number: 2, Text: "the plan", BasedOn: first}),
		runnerEvent(agent.KindTurnCompleted, lease.Turn, agent.TurnCompleted{PlanRevision: second, Steps: steps}),
	})
	require.NoError(t, err)
	assert.Empty(t, planRevisionSteps(t, f, first), "a single step is dropped, not the turn")
	assert.Equal(t, steps, planRevisionSteps(t, f, second), "set_steps after the revision went out")

	f.must(index, AgentCommand{Op: OpEditPlan, RevisionID: second, Text: "the plan, edited"})
	kept := f.task(index)
	latest, _, err := anorak_model.GetAgentPlanRevision(f.ctx, kept.ID, kept.LatestRevision)
	require.NoError(t, err)
	assert.Equal(t, steps, latest.Steps, "left out keeps them")

	_, err = f.run(index, AgentCommand{Op: OpEditPlan, RevisionID: latest.RevisionID, Text: "x", Steps: &[]agent.Step{{Title: "Only"}}})
	assertAgentErr(t, err, "invalid")
	f.must(index, AgentCommand{Op: OpEditPlan, RevisionID: latest.RevisionID, Text: "x", Steps: &[]agent.Step{{Title: " A "}, {Title: "B", Text: "b"}}})
	replaced, _, err := anorak_model.GetAgentPlanRevision(f.ctx, kept.ID, kept.LatestRevision+1)
	require.NoError(t, err)
	assert.Equal(t, []agent.Step{{Title: "A"}, {Title: "B", Text: "b"}}, replaced.Steps)

	f.must(index, AgentCommand{Op: OpEditPlan, RevisionID: replaced.RevisionID, Text: "x", Steps: &[]agent.Step{}})
	dropped, _, err := anorak_model.GetAgentPlanRevision(f.ctx, kept.ID, kept.LatestRevision+2)
	require.NoError(t, err)
	assert.Empty(t, dropped.Steps, "[] makes it a single issue again")
}
