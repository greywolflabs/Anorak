// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetClaimRules(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	for _, name := range []string{"DEPLOY_KEY", "OTHER_KEY"} {
		_, err := secret_model.InsertEncryptedSecret(ctx, 0, 1, name, "v-"+name, "")
		require.NoError(t, err)
	}

	apply := func(hash string, policy anorak_model.FleetPolicy) {
		spec, err := json.Marshal(anorak_model.FleetSpec{Templates: []anorak_model.FleetSpecTemplate{
			{Name: "deploy", Labels: []string{"deploy"}, Count: 1, Policy: policy, PolicyHash: hash},
		}})
		require.NoError(t, err)
		require.NoError(t, db.Insert(ctx, &anorak_model.FleetApply{CommitSHA: hash, How: "apply", State: anorak_model.FleetApplyApplied, Spec: string(spec)}))
	}
	slotRunner := func(hash string, policy anorak_model.FleetPolicy) *actions_model.ActionRunner {
		r := &actions_model.ActionRunner{UUID: "fleet-" + hash, Name: "anorak-fleet-deploy-0-" + hash, AgentLabels: []string{"deploy"}}
		r.GenerateAndFillToken()
		require.NoError(t, db.Insert(ctx, r))
		require.NoError(t, db.Insert(ctx, &anorak_model.FleetSlot{
			Template: "deploy", PolicyHash: hash, Policy: policy, Labels: []string{"deploy"}, From: "alpine",
			Key: r.Name, Phase: anorak_model.FleetSlotReady, RunnerID: r.ID, Config: anorak_model.FleetRunnerConfig,
		}))
		return r
	}
	index := int64(9800)
	job := func(run *actions_model.ActionRun, parentJobID int64) *actions_model.ActionRunJob {
		if run.ID == 0 {
			index++
			run.Index, run.OwnerID, run.TriggerUserID, run.Status, run.CommitSHA = index, 2, 2, actions_model.StatusWaiting, "c2d72f548424103f01ee1dc02889c1e2bff816b0"
			require.NoError(t, db.Insert(ctx, run))
		}
		j := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: run.RepoID, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "deploy", JobID: "deploy", Attempt: 1,
			Status: actions_model.StatusWaiting, RunsOn: []string{"deploy"}, ParentJobID: parentJobID, IsForkPullRequest: run.IsForkPullRequest,
			WorkflowPayload: []byte("on: push\njobs:\n  deploy:\n    runs-on: deploy\n    steps:\n      - run: echo hi\n"),
		}
		require.NoError(t, db.Insert(ctx, j))
		return j
	}
	claim := func(r *actions_model.ActionRunner) *actions_model.ActionTask {
		task, _, err := actions_model.CreateTaskForRunner(ctx, r)
		require.NoError(t, err)
		return task
	}
	onMain := func(event string) *actions_model.ActionRun {
		return &actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/main", Event: "push", TriggerEvent: event}
	}

	policy := anorak_model.FleetPolicy{Repos: []int64{1}, Refs: []string{"refs/heads/main"}, Events: []string{"push", "workflow_dispatch"}, Secrets: []string{"DEPLOY_KEY"}}
	apply("h1", policy)
	runner := slotRunner("h1", policy)

	refused := []*actions_model.ActionRunJob{
		job(&actions_model.ActionRun{RepoID: 4, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push"}, 0), // another repo
		job(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/dev", Event: "push", TriggerEvent: "push"}, 0),  // a ref it doesn't take
		job(onMain("schedule"), 0), // a schedule's Event is the push that set it
		job(onMain(""), 0),         // no event recorded
		job(&actions_model.ActionRun{RepoID: 1, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push", IsForkPullRequest: true}, 0),
		job(&actions_model.ActionRun{RepoID: 4, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push"}, 77), // a callee of another repo's run
	}
	assert.Nil(t, claim(runner))
	for _, j := range refused {
		assert.Equal(t, actions_model.StatusWaiting, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: j.ID}).Status)
	}

	allowedRun := onMain("workflow_dispatch")
	caller := job(allowedRun, 0)
	_, err := db.GetEngine(ctx).ID(caller.ID).Cols("status", "call_secrets", "is_reusable_caller").
		Update(&actions_model.ActionRunJob{Status: actions_model.StatusBlocked, CallSecrets: `{"ALIAS":"OTHER_KEY","KEY":"DEPLOY_KEY"}`, IsReusableCaller: true})
	require.NoError(t, err)
	callee := job(allowedRun, caller.ID)
	task := claim(runner)
	require.NotNil(t, task)
	assert.Equal(t, callee.ID, task.JobID)
	kept := unittest.AssertExistsAndLoadBean(t, &anorak_model.TaskPolicy{TaskID: task.ID}, unittest.OrderBy("task_id"))
	assert.Equal(t, anorak_model.TaskPolicy{TaskID: task.ID, SlotID: kept.SlotID, Template: "deploy", PolicyHash: "h1", Restricted: true, Secrets: []string{"DEPLOY_KEY"}, CreatedUnix: kept.CreatedUnix}, *kept)
	payload, err := BuildRunnerTask(ctx, task)
	require.NoError(t, err)
	assert.Equal(t, "v-DEPLOY_KEY", payload.Secrets["KEY"])
	assert.NotContains(t, payload.Secrets, "ALIAS", "an alias can't bring in a secret the template doesn't allow")

	// the template changes: the old runner is out of the applied fleet, the new one takes repo 3's jobs and OTHER_KEY
	newPolicy := anorak_model.FleetPolicy{Repos: []int64{3}, Secrets: []string{"OTHER_KEY"}}
	apply("h2", newPolicy)
	payload, err = BuildRunnerTask(ctx, task)
	require.NoError(t, err)
	assert.Equal(t, "v-DEPLOY_KEY", payload.Secrets["KEY"], "a claimed task keeps the policy it was claimed under")
	assert.NotContains(t, payload.Secrets, "ALIAS")
	_, err = db.DeleteByID[anorak_model.TaskPolicy](ctx, task.ID)
	require.NoError(t, err)
	_, err = BuildRunnerTask(ctx, task)
	assert.ErrorContains(t, err, "has no policy", "a fleet runner's task without its policy gets no payload")

	// a rerun of the claimed job is judged again by whichever runner claims it
	_, err = db.GetEngine(ctx).ID(callee.ID).Cols("status", "task_id", "attempt").Update(&actions_model.ActionRunJob{Status: actions_model.StatusWaiting, Attempt: 2})
	require.NoError(t, err)
	assert.Nil(t, claim(runner), "a slot made from an older apply claims nothing, even before it's retired")
	newRunner := slotRunner("h2", newPolicy)
	assert.Nil(t, claim(newRunner), "the new template doesn't take repo 1's jobs")
	assert.Equal(t, actions_model.StatusWaiting, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: callee.ID}).Status)

	plain := &actions_model.ActionRunner{UUID: "plain", Name: "plain", AgentLabels: []string{"deploy"}}
	plain.GenerateAndFillToken()
	require.NoError(t, db.Insert(ctx, plain))
	open := claim(plain)
	require.NotNil(t, open, "a runner outside the fleet takes jobs as before")
	unittest.AssertNotExistsBean(t, &anorak_model.TaskPolicy{TaskID: open.ID}, unittest.OrderBy("task_id"))

	apply("h3", anorak_model.FleetPolicy{})
	cached := slotRunner("h3", anorak_model.FleetPolicy{})
	_, err = db.GetEngine(ctx).Where("runner_id = ?", cached.ID).Cols("caches").Update(&anorak_model.FleetSlot{Caches: []anorak_model.FleetCache{{Path: "/root/.cache"}}})
	require.NoError(t, err)
	job(onMain("push"), 0)
	assert.Nil(t, claim(cached), "a cache goes only with its repos: an open slot with one takes nothing")
}

func TestFleetClaimJobOptions(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	spec, err := json.Marshal(anorak_model.FleetSpec{Templates: []anorak_model.FleetSpecTemplate{
		{Name: "kept", Labels: []string{"opts"}, Count: 1, PolicyHash: "kept"},
		{Name: "fresh", Labels: []string{"opts"}, Count: 1, PolicyHash: "fresh", PerJob: true},
	}})
	require.NoError(t, err)
	require.NoError(t, db.Insert(ctx, &anorak_model.FleetApply{CommitSHA: "o1", How: "apply", State: anorak_model.FleetApplyApplied, Spec: string(spec)}))
	newRunner := func(name string, slot *anorak_model.FleetSlot) *actions_model.ActionRunner {
		r := &actions_model.ActionRunner{UUID: name, Name: name, AgentLabels: []string{"opts"}, Ephemeral: slot != nil && slot.PerJob}
		r.GenerateAndFillToken()
		require.NoError(t, db.Insert(ctx, r))
		if slot != nil {
			slot.Labels, slot.From, slot.Key, slot.Phase, slot.RunnerID = []string{"opts"}, "alpine", name, anorak_model.FleetSlotReady, r.ID
			require.NoError(t, db.Insert(ctx, slot))
		}
		return r
	}
	longLived := newRunner("anorak-fleet-kept-0-00000001", &anorak_model.FleetSlot{Template: "kept", PolicyHash: "kept", Config: anorak_model.FleetRunnerConfig})
	perJob := newRunner("anorak-fleet-fresh-0-00000002", &anorak_model.FleetSlot{Template: "fresh", PolicyHash: "fresh", PerJob: true, Config: anorak_model.FleetRunnerConfig})
	container := newRunner("anorak-container-0123456789ab", nil)
	lookalike := newRunner("anorak-container-laptop", nil)

	index := int64(9900)
	job := func(options string) *actions_model.ActionRunJob {
		index++
		run := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: index, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push", Status: actions_model.StatusWaiting, CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0"}
		require.NoError(t, db.Insert(ctx, run))
		j := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: 1, OwnerID: 2, CommitSHA: run.CommitSHA, Name: "j", JobID: "j", Attempt: 1, Status: actions_model.StatusWaiting, RunsOn: []string{"opts"},
			WorkflowPayload: []byte("on: push\njobs:\n  j:\n    runs-on: opts\n    services:\n      db:\n        image: postgres\n        options: " + options + "\n    steps:\n      - run: echo hi\n"),
		}
		require.NoError(t, db.Insert(ctx, j))
		j.Run = run
		return j
	}
	claim := func(r *actions_model.ActionRunner) *actions_model.ActionTask {
		task, _, err := actions_model.CreateTaskForRunner(ctx, r)
		require.NoError(t, err)
		return task
	}

	ptrace := job("--pid=host --cap-add=SYS_PTRACE")
	assert.Nil(t, claim(longLived), "a long-lived fleet runner doesn't take it")
	assert.Nil(t, claim(container), "nor does an Add runner container")
	slots, err := anorak_model.FleetRunnerIDs(ctx)
	require.NoError(t, err)
	template, _, why, options, ok := anorak_model.FleetRefusalFor(ptrace, []*actions_model.ActionRunner{longLived, container}, slots)
	assert.True(t, ok)
	assert.Equal(t, anorak_model.FleetRefusesOptions, why)
	assert.Equal(t, "--pid", options)
	assert.Empty(t, template, "an Add runner container has no template")
	_, _, _, _, ok = anorak_model.FleetRefusalFor(ptrace, []*actions_model.ActionRunner{longLived, perJob}, slots)
	assert.False(t, ok, "a per-job runner may take it")
	task := claim(perJob)
	require.NotNil(t, task, "a per-job runner takes it: its token and Docker end with this job")
	assert.Equal(t, ptrace.ID, task.JobID)

	job("--cap-add=ALL")
	assert.NotNil(t, claim(lookalike), "a runner Anorak didn't make keeps taking jobs as before")

	healthy := job("--health-cmd pg_isready --health-interval 10s")
	task = claim(longLived)
	require.NotNil(t, task, "service health options are fine")
	assert.Equal(t, healthy.ID, task.JobID)

	older := newRunner("anorak-fleet-kept-0-00000003", &anorak_model.FleetSlot{Template: "kept", PolicyHash: "kept"}) // an older Anorak made it
	plain := job("--init")
	assert.Nil(t, claim(older), "a long-lived runner made for an older config claims nothing, before the fleet replaces it")
	task = claim(longLived)
	require.NotNil(t, task)
	assert.Equal(t, plain.ID, task.JobID)
}
