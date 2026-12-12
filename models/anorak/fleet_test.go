// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/util"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckFleetLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, CheckFleetLabels(ctx, []string{"go", "linux"}), "no fleet applied")

	require.NoError(t, db.Insert(ctx, &FleetLabel{Label: "go", Template: "golang"}))
	err := CheckFleetLabels(ctx, []string{"linux", "Go:docker://golang"})
	assert.Equal(t, ErrFleetLabel{Label: "Go", Template: "golang"}, err)
	assert.ErrorIs(t, err, util.ErrInvalidArgument)
	assert.EqualError(t, err, `the "Go" runner label belongs to the fleet's golang runner template`)
	require.NoError(t, CheckFleetLabels(ctx, []string{"linux", "golang"}))
}

func TestFleetRepo(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repoID := func(ownerID int64) int64 {
		id, err := GetFleetRepoID(ctx, ownerID)
		require.NoError(t, err)
		return id
	}
	isFleet := func(id int64) bool {
		is, err := IsFleetRepo(ctx, id)
		require.NoError(t, err)
		return is
	}
	ci := &repo_model.Repository{ID: 5, OwnerID: 2}
	assert.Zero(t, repoID(0))
	require.NoError(t, SetFleetRepoID(ctx, 0, ci.ID), "no pipeline repository needed")
	require.NoError(t, SetFleetRepoID(ctx, 0, ci.ID))
	assert.EqualValues(t, 5, repoID(0))
	assert.True(t, isFleet(5))
	assert.ErrorIs(t, CheckFleetRepoChange(ctx, 5, "archived"), util.ErrInvalidArgument)
	assert.EqualError(t, CheckFleetRepoChange(ctx, 5, "archived"), "this is the instance's runner fleet: it can't be archived while it is")
	require.NoError(t, CheckFleetRepoChange(ctx, 6, "archived"))

	require.NoError(t, MarkPipelineRepo(ctx, ci))
	require.NoError(t, UnmarkPipelineRepo(ctx, ci.ID))
	assert.EqualValues(t, 5, repoID(0), "an unmark keeps it")

	require.NoError(t, UpdateFleet(ctx, 0, &Fleet{MovingRepoID: 8, MoveHead: "abc"}, "moving_repo_id", "move_head"))
	assert.True(t, isFleet(8), "the repo it is being copied into")
	require.NoError(t, SetFleetRepoID(ctx, 7, 6))
	require.NoError(t, DeletePipelineRowsByRepo(ctx, ci.ID))
	require.NoError(t, DeletePipelineRowsByRepo(ctx, 8))
	assert.Zero(t, repoID(0), "a delete clears it")
	row, err := GetFleet(ctx, 0)
	require.NoError(t, err)
	assert.Zero(t, row.MovingRepoID)
	assert.Empty(t, row.MoveHead)
	assert.EqualValues(t, 6, repoID(7), "only where it was the deleted repo")
	require.NoError(t, SetFleetRepoID(ctx, 7, 0))
	assert.Zero(t, repoID(7))
	assert.False(t, isFleet(0))
}

func TestCheckRunnerFleetLabels(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, ReplaceFleetLabels(ctx, 0, map[string]string{"go": "go", "golang": "go", "deploy": "deploy"}))
	require.NoError(t, db.Insert(ctx, &FleetSlot{Template: "go", Key: "anorak-fleet-go-0-00000000", Phase: FleetSlotReady, RunnerID: 7, Labels: []string{"go", "golang"}}))

	require.NoError(t, CheckRunnerFleetLabels(ctx, 7, []string{"golang:docker://golang:1.27", "Go"}), "its slot's labels")
	for _, labels := range [][]string{{"go"}, {"go", "golang", "linux"}, {"go", "golang", "deploy"}} {
		assert.ErrorIs(t, CheckRunnerFleetLabels(ctx, 7, labels), ErrFleetRunnerLabels, "%v", labels)
	}
	assert.Equal(t, ErrFleetLabel{Label: "deploy", Template: "deploy"}, CheckRunnerFleetLabels(ctx, 8, []string{"deploy"}), "another runner")
	require.NoError(t, CheckRunnerFleetLabels(ctx, 8, []string{"linux"}))

	require.NoError(t, db.Insert(ctx, &FleetTrial{Template: "go", Key: "anorak-trial-0123456789ab", Phase: FleetTrialReady, RunnerID: 9, Labels: []string{"go", "golang"}}))
	require.NoError(t, CheckRunnerFleetLabels(ctx, 9, []string{"go", "golang"}), "a trial's runner declares its template's labels, the fleet's own")
	assert.ErrorIs(t, CheckRunnerFleetLabels(ctx, 9, []string{"go", "golang", "linux"}), ErrFleetRunnerLabels)

	slots, err := ListFleetSlots(ctx, 0)
	require.NoError(t, err)
	assert.Len(t, slots, 1)
	require.NoError(t, db.Insert(ctx, &FleetApply{CommitSHA: "c", How: FleetHowMerge, State: FleetApplyPending}))
	pending, err := ListFleetApplies(ctx, 0, FleetApplyPending)
	require.NoError(t, err)
	assert.Len(t, pending, 1)
}

func TestFleetClaimSeesLateReservation(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	runner := &actions_model.ActionRunner{UUID: "late", Name: "plain", AgentLabels: []string{"go"}}
	require.NoError(t, db.Insert(ctx, runner))
	job := &actions_model.ActionRunJob{RunID: 9400, RepoID: 1, OwnerID: 2, Name: "test", JobID: "test", Status: actions_model.StatusWaiting, RunsOn: []string{"go"}}
	require.NoError(t, db.Insert(ctx, job))

	keep, ok, err := fleetClaimRule(ctx, runner, job)
	require.NoError(t, err)
	require.True(t, ok, "no reservation yet when the rule looks")
	trial := &FleetTrial{RunID: 9400, JobKey: "test", JobName: "test", Key: "anorak-trial-0123456789ab", Phase: FleetTrialBuilding}
	require.NoError(t, db.Insert(ctx, trial)) // a trial Start commits before the claim's keep
	assert.ErrorIs(t, keep(ctx, &actions_model.ActionTask{ID: 990001}), actions_model.ErrClaimRefused)

	_, err = db.GetEngine(ctx).ID(trial.ID).Cols("phase").Update(&FleetTrial{Phase: FleetTrialEnded})
	require.NoError(t, err)
	assert.NoError(t, keep(ctx, &actions_model.ActionTask{ID: 990001}), "an ended trial reserves nothing")
}
