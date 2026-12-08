// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/services/contexttest"

	"github.com/stretchr/testify/assert"
)

func TestFleetWaitingReason(t *testing.T) {
	ctx, _ := contexttest.MockContext(t, "user2/repo1/actions")
	deploy := &actions_model.ActionRunner{ID: 1, AgentLabels: []string{"deploy"}}
	plain := &actions_model.ActionRunner{ID: 2, AgentLabels: []string{"deploy"}}
	slots := map[int64]*anorak_model.FleetSlot{1: {Template: "deploy", Policy: anorak_model.FleetPolicy{
		Repos: []int64{1}, Refs: []string{"refs/heads/main"}, Events: []string{"push", "workflow_dispatch"},
	}}}
	payload := []byte("on: push\njobs:\n  j:\n    runs-on: deploy\n    steps:\n      - run: echo hi\n")
	reason := func(run *actions_model.ActionRun, runners ...*actions_model.ActionRunner) string {
		return fleetWaitingReason(ctx, &actions_model.ActionRunJob{RepoID: run.RepoID, RunsOn: []string{"deploy"}, Run: run, WorkflowPayload: payload}, runners, slots)
	}

	assert.Equal(t, "actions.runs.fleet_refuses_repo:deploy", reason(&actions_model.ActionRun{RepoID: 4, Ref: "refs/heads/main", TriggerEvent: "push"}, deploy), "names no other repository")
	assert.Equal(t, "actions.runs.fleet_refuses_fork:deploy", reason(&actions_model.ActionRun{RepoID: 1, Ref: "refs/pull/1/head", TriggerEvent: "pull_request", IsForkPullRequest: true}, deploy))
	assert.Equal(t, "actions.runs.fleet_takes_refs_events:deploy,refs/heads/main,push or workflow_dispatch",
		reason(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/dev", TriggerEvent: "push"}, deploy))
	assert.Empty(t, reason(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/main", TriggerEvent: "push"}, deploy), "it takes the job: busy")
	assert.Empty(t, reason(&actions_model.ActionRun{RepoID: 4}, deploy, plain), "a runner outside the fleet may take it")
	slots[1].Policy.Events = nil
	assert.Equal(t, "actions.runs.fleet_takes_refs:deploy,refs/heads/main", reason(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/dev", TriggerEvent: "push"}, deploy))
	slots[1].Policy.Refs = nil
	assert.Equal(t, "actions.runs.fleet_refuses_provenance:deploy", reason(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/main"}, deploy), "no event recorded, though any is taken")
	assert.Equal(t, "actions.runs.fleet_refuses_provenance:deploy", reason(&actions_model.ActionRun{RepoID: 1, TriggerEvent: "push"}, deploy), "no ref recorded")

	payload = []byte("on: push\njobs:\n  j:\n    runs-on: deploy\n    container:\n      image: alpine\n      options: --cap-add=SYS_PTRACE\n    steps:\n      - run: echo hi\n")
	container := &actions_model.ActionRunner{ID: 3, Name: "anorak-container-0123456789ab", AgentLabels: []string{"deploy"}}
	onMain := &actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/main", TriggerEvent: "push"}
	assert.Equal(t, "actions.runs.fleet_refuses_options:--cap-add", reason(onMain, deploy, container), "long-lived runners only")
	slots[1].PerJob = true
	assert.Empty(t, reason(onMain, deploy, container), "a per-job runner may take it")
}
