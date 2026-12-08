// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowOn(t *testing.T) {
	name, events, leftOut, reusable, err := workflowOn(".github/workflows/ci.yml", []byte("name: CI\non:\n  push:\n    branches: [main]\n  watch:\n  workflow_dispatch:\njobs:\n  b:\n    runs-on: x\n    steps: [{run: make}]\n"))
	require.NoError(t, err)
	assert.Equal(t, "CI", name)
	assert.Equal(t, []string{"push", "workflow_dispatch"}, events)
	assert.Equal(t, []string{"watch (not a pipeline event)"}, leftOut)
	assert.False(t, reusable)

	_, events, leftOut, reusable, err = workflowOn(".github/workflows/lib.yml", []byte("on: workflow_call\njobs:\n  b:\n    runs-on: x\n    steps: [{run: make}]\n"))
	require.NoError(t, err)
	assert.Empty(t, events)
	assert.Empty(t, leftOut, "workflow_call moves with the file")
	assert.True(t, reusable)
}

func TestWorkflowMovePrompt(t *testing.T) {
	f := &moveFacts{
		Repo: "org/shop-api", CIRepo: "org/shop-ci", Dir: ".github/workflows", Labels: []string{"docker", "linux"},
		Others: map[string]int{".gitea/workflows": 2},
		Workflows: []moveWorkflow{
			{Path: ".github/workflows/ci.yml", Name: "CI", Events: []string{"push", "pull_request"}},
			{Path: ".github/workflows/lib.yml", Reusable: true},
			{Path: ".github/workflows/triage.yml", LeftOut: []string{"watch (not a pipeline event)"}},
			{Path: ".github/workflows/old.yml", Events: []string{"schedule"}, Disabled: true},
			{Path: ".github/workflows/bad.yml", Broken: "invalid yaml"},
		},
		More: 3,
	}
	p := f.prompt()
	for _, want := range []string{
		"Move this repository's workflows to pipelines in org/shop-ci.",
		"- .github/workflows/ci.yml (name CI; events push, pull_request)\n",
		"- .github/workflows/lib.yml (reusable (only workflow_call))\n",
		"- .github/workflows/triage.yml (events a trigger can't have: watch (not a pipeline event))\n",
		"- .github/workflows/old.yml (events schedule; disabled in Actions)\n",
		"- .github/workflows/bad.yml (doesn't parse: invalid yaml)\n",
		"- and 3 more in .github/workflows",
		".gitea/workflows also has 2 YAML files",
		"Runners here have the labels: docker, linux.",
		"a pipeline file shop-api/<same file name>",
		`titled "Move shop-api's workflows to pipelines"`,
		"read from org/shop-ci.",
		"its start_rule_file set, turned off",
		"Anorak turns on the pipelines this move made",
	} {
		assert.Contains(t, p, want)
	}
}

func TestTurnOnMovedTriggers(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	const repoID = 1 // user2/repo1, whose owner user2 is its admin
	task := &anorak_model.AgentTask{OwnerID: 2, RepoID: repoID, Index: 7, Title: "Move workflows to pipelines", Phase: agent.PhaseBuild, Status: agent.StatusIdle, CreatorID: 2, DriverID: 2, PRIndex: 5}
	require.NoError(t, db.Insert(ctx, task))
	require.NoError(t, db.Insert(ctx, &anorak_model.WorkflowMove{RepoID: repoID, OwnerID: 2, TaskIndex: task.Index}))
	trigger := func(name string, history ...anorak_model.TriggerHistoryAction) int64 {
		tr := &anorak_model.Trigger{OwnerID: 2, RepoID: repoID, Name: name, Stages: [][]string{{"shop/" + name + ".yml"}}, CreatedBy: 2}
		require.NoError(t, db.Insert(ctx, tr))
		_, err := db.GetEngine(ctx).ID(tr.ID).Cols("enabled").Update(&anorak_model.Trigger{Enabled: false})
		require.NoError(t, err)
		for _, a := range history {
			require.NoError(t, anorak_model.InsertTriggerHistory(ctx, &anorak_model.TriggerHistory{OwnerID: 2, RepoID: repoID, TriggerID: tr.ID, Action: a, DoerID: 2, AgentTask: task.Index}))
		}
		return tr.ID
	}
	enabled := func(id int64) bool {
		tr, err := anorak_model.GetTrigger(ctx, repoID, id)
		require.NoError(t, err)
		return tr.Enabled
	}
	moved := trigger("ci", anorak_model.TriggerHistoryCreate)
	toggled := trigger("nightly", anorak_model.TriggerHistoryCreate, anorak_model.TriggerHistoryDisable)
	other := trigger("lint")

	turnOnMovedTriggers(ctx, &issues_model.PullRequest{BaseRepoID: repoID, Index: 6}, 2)
	assert.False(t, enabled(moved), "another pull request")

	_, err := db.GetEngine(ctx).ID(task.ID).Cols("driver_id").Update(&anorak_model.AgentTask{DriverID: 4})
	require.NoError(t, err)
	turnOnMovedTriggers(ctx, &issues_model.PullRequest{BaseRepoID: repoID, Index: 5}, 4)
	assert.False(t, enabled(moved), "neither the driver nor the merger may edit triggers")

	turnOnMovedTriggers(ctx, &issues_model.PullRequest{BaseRepoID: repoID, Index: 5}, 2)
	assert.True(t, enabled(moved), "as the merger")
	assert.False(t, enabled(toggled), "someone turned it off by hand")
	assert.False(t, enabled(other), "not the task's")
}
