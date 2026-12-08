// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/perm"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetTrialStartAndRecovery(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	trialRow := func(n int, tr *anorak_model.FleetTrial) *anorak_model.FleetTrial {
		tr.Template, tr.Labels, tr.Key, tr.DoerID = "go", []string{"go"}, fmt.Sprintf("anorak-trial-%012x", n), 1
		if tr.Phase == "" {
			tr.Phase = anorak_model.FleetTrialBuilding
		}
		require.NoError(t, anorak_model.InsertFleetTrial(ctx, tr))
		return tr
	}

	// a start stopped between the re-run and saving its attempt ends, binding and cancelling nothing
	rerun := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9300, Status: actions_model.StatusWaiting}
	require.NoError(t, db.Insert(ctx, rerun))
	attempt := &actions_model.ActionRunAttempt{RepoID: 1, RunID: rerun.ID, Attempt: 2, Status: actions_model.StatusWaiting}
	require.NoError(t, db.Insert(ctx, attempt))
	newer := &actions_model.ActionRunJob{RunID: rerun.ID, RepoID: 1, OwnerID: 2, Name: "test", JobID: "test", RunAttemptID: attempt.ID, Status: actions_model.StatusWaiting, RunsOn: []string{"go"}}
	require.NoError(t, db.Insert(ctx, newer))
	unsaved := trialRow(1, &anorak_model.FleetTrial{JobRepoID: 1, RunID: rerun.ID, JobKey: "test", JobName: "test"})
	saved := trialRow(2, &anorak_model.FleetTrial{JobRepoID: 1, RunID: 77, JobKey: "test", JobName: "test", AttemptID: 99})
	require.NoError(t, endUnsavedReruns(ctx))
	cur := unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: unsaved.ID})
	assert.Equal(t, []string{anorak_model.FleetTrialDeleting, anorak_model.FleetTrialFailed, msgTrialStartCut}, []string{cur.Phase, cur.Outcome, cur.Message})
	assert.Zero(t, cur.AttemptID, "the newer attempt isn't taken for its re-run")
	assert.Equal(t, actions_model.StatusWaiting, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: newer.ID}).Status)
	assert.Equal(t, anorak_model.FleetTrialBuilding, unittest.AssertExistsAndLoadBean(t, &anorak_model.FleetTrial{ID: saved.ID}).Phase, "a saved re-run goes on")

	// at most 4 active trials
	trialRow(3, &anorak_model.FleetTrial{RunID: 1})
	trialRow(4, &anorak_model.FleetTrial{RunID: 1, Phase: anorak_model.FleetTrialEnded})
	_, err := startTrialLocked(ctx, admin, &anorak_model.FleetTrial{Labels: []string{"go"}}, 1)
	assert.NotErrorIs(t, err, ErrTrialLimit, "3 active (unsaved is deleting, still active), the ended one doesn't count")
	trialRow(5, &anorak_model.FleetTrial{RunID: 1})
	_, err = startTrialLocked(ctx, admin, &anorak_model.FleetTrial{Labels: []string{"go"}}, 1)
	assert.ErrorIs(t, err, ErrTrialLimit)
}

func TestTrialHints(t *testing.T) {
	job := &actions_model.ActionRunJob{
		WorkflowPayload:  []byte("steps:\n  - run: echo ${{ secrets.NPM_TOKEN }} ${{ secrets.GITHUB_TOKEN }} ${{ secrets.NPM_TOKEN }}\n"),
		TokenPermissions: new(repo_model.MakeActionsTokenPermissions(perm.AccessModeRead)),
	}
	for _, u := range []unit.Type{unit.TypeCode, unit.TypeReleases, unit.TypeIssues} {
		job.TokenPermissions.UnitAccessModes[u] = perm.AccessModeWrite
	}
	assert.Equal(t, []string{
		"may need secrets.NPM_TOKEN: a trial gets no secrets, so it reads as empty",
		"may need contents: write, issues: write: a trial can only read", // contents covers releases
	}, TrialHints(job))
}

func TestTrialCandidatesPastOtherLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	run := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9400, Status: actions_model.StatusWaiting}
	require.NoError(t, db.Insert(ctx, run))
	job := func(name string, labels ...string) *actions_model.ActionRunJob {
		j := &actions_model.ActionRunJob{RunID: run.ID, RepoID: 1, OwnerID: 2, Name: name, JobID: name, Status: actions_model.StatusWaiting, RunsOn: labels}
		require.NoError(t, db.Insert(ctx, j))
		return j
	}
	eligible := job("build", "go")
	for i := range trialJobBatch + 100 { // newer, all another template's
		job(fmt.Sprintf("py-%d", i), "python")
	}
	jobs, err := trialCandidates(ctx, []string{"go"})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, eligible.ID, jobs[0].Job.ID)
}

func TestTrialCandidatesWaitingFirst(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	waitingRun := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9401, Status: actions_model.StatusWaiting}
	doneRun := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9402, Status: actions_model.StatusSuccess}
	require.NoError(t, db.Insert(ctx, waitingRun, doneRun))
	waiting := &actions_model.ActionRunJob{RunID: waitingRun.ID, RepoID: 1, OwnerID: 2, Name: "build", JobID: "build", Status: actions_model.StatusWaiting, RunsOn: []string{"go"}}
	require.NoError(t, db.Insert(ctx, waiting))
	for i := range maxTrialJobs + 5 { // newer, finished, each one a trial could re-run
		name := fmt.Sprintf("test-%d", i)
		require.NoError(t, db.Insert(ctx, &actions_model.ActionRunJob{RunID: doneRun.ID, RepoID: 1, OwnerID: 2, Name: name, JobID: name, Status: actions_model.StatusSuccess, RunsOn: []string{"go"}}))
	}
	jobs, err := trialCandidates(ctx, []string{"go"})
	require.NoError(t, err)
	require.Len(t, jobs, maxTrialJobs)
	assert.Equal(t, waiting.ID, jobs[0].Job.ID)
	assert.False(t, jobs[0].Rerun)
	assert.True(t, jobs[1].Rerun)
}
