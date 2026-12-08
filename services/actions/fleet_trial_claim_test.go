// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"net/http"
	"net/http/httptest"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/json"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetTrialClaim(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	_, err := secret_model.InsertEncryptedSecret(ctx, 0, 1, "DEPLOY_KEY", "v", "")
	require.NoError(t, err)
	spec, err := json.Marshal(anorak_model.FleetSpec{Templates: []anorak_model.FleetSpecTemplate{{Name: "go", Labels: []string{"go"}, Count: 1, PerJob: true, PolicyHash: "g"}}})
	require.NoError(t, err)
	require.NoError(t, db.Insert(ctx, &anorak_model.FleetApply{CommitSHA: "g", How: "apply", State: anorak_model.FleetApplyApplied, Spec: string(spec)}))

	newRunner := func(name string) *actions_model.ActionRunner {
		r := &actions_model.ActionRunner{UUID: name, Name: name, AgentLabels: []string{"go"}, Ephemeral: true}
		r.GenerateAndFillToken()
		require.NoError(t, db.Insert(ctx, r))
		return r
	}
	slotRunner := newRunner("anorak-fleet-go-0-00000001")
	require.NoError(t, db.Insert(ctx, &anorak_model.FleetSlot{
		Template: "go", PolicyHash: "g", Labels: []string{"go"}, From: "golang", PerJob: true, Key: slotRunner.Name,
		Phase: anorak_model.FleetSlotReady, RunnerID: slotRunner.ID, Config: anorak_model.FleetRunnerConfig,
	}))
	plain := newRunner("plain")
	run := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9700, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push", Status: actions_model.StatusWaiting, CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0"}
	require.NoError(t, db.Insert(ctx, run))
	job := func(name string, attemptID int64) *actions_model.ActionRunJob {
		j := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: 1, OwnerID: 2, CommitSHA: run.CommitSHA, Name: name, JobID: "test", Attempt: 1, RunAttemptID: attemptID,
			Status: actions_model.StatusWaiting, RunsOn: []string{"go"},
			TokenPermissions: &repo_model.ActionsTokenPermissions{UnitAccessModes: map[unit.Type]perm_model.AccessMode{unit.TypeCode: perm_model.AccessModeWrite, unit.TypeIssues: perm_model.AccessModeWrite}},
			WorkflowPayload:  []byte("on: push\njobs:\n  test:\n    runs-on: go\n    steps:\n      - run: echo ${{ secrets.DEPLOY_KEY }}\n"),
		}
		require.NoError(t, db.Insert(ctx, j))
		return j
	}
	claim := func(r *actions_model.ActionRunner) *actions_model.ActionTask {
		task, _, err := actions_model.CreateTaskForRunner(ctx, r)
		require.NoError(t, err)
		return task
	}
	newTrial := func(r *actions_model.ActionRunner, tr *anorak_model.FleetTrial) *anorak_model.FleetTrial {
		tr.Template, tr.Labels, tr.Key, tr.RunnerID, tr.Phase = "go", []string{"go"}, r.Name, r.ID, anorak_model.FleetTrialReady
		tr.Branch, tr.CommitSHA, tr.DoerID, tr.JobRepoID, tr.RunID, tr.JobKey = "try", "c", 1, 1, run.ID, "test"
		tr.Deadline = timeutil.TimeStampNow().Add(3600)
		require.NoError(t, anorak_model.InsertFleetTrial(ctx, tr))
		return tr
	}
	set := func(tr *anorak_model.FleetTrial, cols map[string]any) {
		_, err := db.GetEngine(ctx).Table(new(anorak_model.FleetTrial)).ID(tr.ID).Update(cols)
		require.NoError(t, err)
	}

	bound := job("test (a)", 0)
	other := job("test (b)", 0)
	trialRunner := newRunner("anorak-trial-0123456789ab")
	trial := newTrial(trialRunner, &anorak_model.FleetTrial{JobID: bound.ID, JobName: bound.Name})

	normalTask := claim(plain)
	require.NotNil(t, normalTask)
	assert.Equal(t, other.ID, normalTask.JobID, "the reserved job goes to no other runner")
	assert.Nil(t, claim(slotRunner), "not to a fleet runner of its labels either")

	set(trial, map[string]any{"deadline": timeutil.TimeStampNow() - 1})
	assert.Nil(t, claim(trialRunner), "past its deadline")
	set(trial, map[string]any{"deadline": timeutil.TimeStampNow().Add(3600), "doer_id": 2})
	assert.Nil(t, claim(trialRunner), "its starter is no longer a site admin")
	set(trial, map[string]any{"doer_id": 1})
	job("test (c)", 0)
	task := claim(trialRunner)
	require.NotNil(t, task)
	assert.Equal(t, bound.ID, task.JobID, "its own job only")
	policy := unittest.AssertExistsAndLoadBean(t, &anorak_model.TaskPolicy{TaskID: task.ID}, unittest.OrderBy("task_id"))
	assert.Equal(t, trial.ID, policy.TrialID)
	assert.True(t, policy.Restricted)
	assert.Empty(t, policy.Secrets)
	cur := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: trial.ID})
	assert.Equal(t, anorak_model.FleetTrialRunning, cur.Phase)
	assert.Equal(t, task.ID, cur.TaskID)
	assert.Nil(t, claim(trialRunner), "one job: it takes no other")

	payload, err := BuildRunnerTask(ctx, task)
	require.NoError(t, err)
	assert.NotContains(t, payload.Secrets, "DEPLOY_KEY", "no secrets")
	assert.Equal(t, payload.Secrets["GITEA_TOKEN"], payload.Secrets["GITHUB_TOKEN"])

	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	trialUser := user_model.NewActionsUserWithTaskID(task.ID)
	perm, err := access_model.GetDoerRepoPermission(ctx, repo1, trialUser)
	require.NoError(t, err)
	assert.True(t, perm.CanRead(unit.TypeCode))
	assert.False(t, perm.CanWrite(unit.TypeCode), "its job asked for write")
	assert.False(t, perm.CanRead(unit.TypeIssues))
	perm, err = access_model.GetDoerRepoPermission(ctx, repo2, trialUser)
	require.NoError(t, err)
	assert.False(t, perm.CanRead(unit.TypeCode), "nothing of another repository of the same owner")

	for _, c := range []struct {
		method, url string
		ok          bool
	}{
		{"GET", "/api/v1/repos/user2/repo1/contents/README.md", true},
		{"GET", "/user2/Repo1.git/info/refs?service=git-upload-pack", true},
		{"POST", "/user2/repo1/git-upload-pack", true},
		{"PUT", "/api/v1/repos/user2/repo1/contents/README.md", false},
		{"GET", "/user2/repo1/info/refs?service=git-receive-pack", false},
		{"GET", "/api/v1/repos/user2/repo2", false},
		{"PUT", "/api/v1/user/actions/secrets/X", false},
		{"GET", "/api/v1/repos/user2/repo1/../repo2", false},
	} {
		assert.Equal(t, c.ok, actions_model.TrialAllowsRequest(task.ID, httptest.NewRequest(c.method, c.url, nil)), "%s %s", c.method, c.url)
	}
	assert.True(t, actions_model.TrialAllowsRequest(normalTask.ID, httptest.NewRequest(http.MethodPut, "/api/v1/user/actions/secrets/X", nil)), "no trial's task")
	refused := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: trial.ID}).Refused
	assert.Contains(t, refused, "PUT /api/v1/repos/user2/repo1/contents/README.md")
	assert.Len(t, refused, 5)

	// a re-run's job is bound when the trial's runner takes it, by its key and name in the re-run's attempt
	attempt := &actions_model.ActionRunAttempt{RepoID: 1, RunID: run.ID, Attempt: 2, Status: actions_model.StatusWaiting}
	require.NoError(t, db.Insert(ctx, attempt))
	claim(plain) // test (c)
	sibling := job("test (x)", attempt.ID)
	rerun := job("test (y)", attempt.ID)
	rerunner := newRunner("anorak-trial-ba9876543210")
	trial2 := newTrial(rerunner, &anorak_model.FleetTrial{AttemptID: attempt.ID, JobName: rerun.Name})
	task = claim(plain)
	require.NotNil(t, task)
	assert.Equal(t, sibling.ID, task.JobID, "a matrix sibling isn't reserved")
	assert.Nil(t, claim(plain))
	task = claim(rerunner)
	require.NotNil(t, task)
	assert.Equal(t, rerun.ID, task.JobID)
	assert.Equal(t, rerun.ID, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: trial2.ID}).JobID)

	ended := job("test (z)", 0)
	set(newTrial(newRunner("anorak-trial-aaaaaaaaaaaa"), &anorak_model.FleetTrial{JobID: ended.ID, JobName: ended.Name}), map[string]any{"phase": anorak_model.FleetTrialEnded})
	task = claim(plain)
	require.NotNil(t, task, "an ended trial reserves nothing")
	assert.Equal(t, ended.ID, task.JobID)
}
