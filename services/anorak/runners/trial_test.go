// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runners

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFleetTrialRunner(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	home := t.TempDir()
	conf := filepath.Join(home, "containers.json")
	require.NoError(t, os.WriteFile(conf, []byte(`{"mode":"single","engine":"podman"}`), 0o644))
	defer test.MockVariableValue(&ConfigPath, conf)()
	fake := &fakeExec{states: map[string]string{}, volumes: map[string]string{}}
	stream := &fakeStream{loaded: map[string]string{}}
	acc := Account{UID: "1000", Name: "me", Home: home}
	defer test.MockVariableValue[Commands](&Exec, fake)()
	defer test.MockVariableValue[Streamer](&Stream, stream)()
	defer test.MockVariableValue(&CurrentAccount, func() (Account, error) { return acc, nil })()
	defer test.MockVariableValue(&Controllers, func(string) ([]string, error) { return []string{"cpu", "memory", "pids"}, nil })()
	defer test.MockVariableValue(&setting.AppURL, "http://anorak.example:3000/")()
	defer test.MockVariableValue(&setting.AppDataPath, t.TempDir())()
	defer test.MockVariableValue(&ExportTrialImage, func(_ context.Context, tr *anorak_model.FleetTrial, w io.Writer) error {
		_, err := io.WriteString(w, "archive of "+tr.Image)
		return err
	})()
	var cancelled []int64
	defer test.MockVariableValue(&CancelJob, func(_ context.Context, jobID int64) error {
		cancelled = append(cancelled, jobID)
		return nil
	})()

	run := &actions_model.ActionRun{RepoID: 1, OwnerID: 2, TriggerUserID: 2, Index: 9600, Ref: "refs/heads/main", Event: "push", TriggerEvent: "push", Status: actions_model.StatusWaiting, CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0"}
	require.NoError(t, db.Insert(ctx, run))
	job := func(name string, attemptID int64) *actions_model.ActionRunJob {
		j := &actions_model.ActionRunJob{
			RunID: run.ID, RepoID: 1, OwnerID: 2, CommitSHA: run.CommitSHA, Name: name, JobID: "test", Attempt: 1, RunAttemptID: attemptID,
			Status: actions_model.StatusWaiting, RunsOn: []string{"go"}, WorkflowPayload: []byte("on: push\njobs:\n  test:\n    runs-on: go\n    steps:\n      - run: echo hi\n"),
		}
		require.NoError(t, db.Insert(ctx, j))
		return j
	}
	const image = "fleet.anorak.invalid/trial-1@sha256:2b582bf529ef3d12ae46c35978ccad7eff4ba4946646026ce6eaa18951b3f2b0"
	newTrial := func(key string, tr *anorak_model.FleetTrial) *anorak_model.FleetTrial {
		tr.Template, tr.Labels, tr.Image, tr.CPU, tr.Memory, tr.Key = "go", []string{"go"}, image, 2, gib, key
		tr.Branch, tr.CommitSHA, tr.DoerID, tr.JobRepoID, tr.RunID, tr.JobKey = "try", "c", 1, 1, run.ID, "test"
		tr.Phase, tr.Deadline = anorak_model.FleetTrialCreating, timeutil.TimeStampNow().Add(3600)
		require.NoError(t, anorak_model.InsertFleetTrial(ctx, tr))
		return tr
	}
	get := func(tr *anorak_model.FleetTrial) *anorak_model.FleetTrial {
		cur, err := anorak_model.GetFleetTrial(ctx, tr.ID)
		require.NoError(t, err)
		return cur
	}
	pass := func() {
		t.Helper()
		require.NoError(t, FleetPass(ctx))
	}

	bound := job("test", 0)
	tr := newTrial("anorak-trial-0123456789ab", &anorak_model.FleetTrial{JobID: bound.ID, JobName: bound.Name})
	orphan := filepath.Join(acc.unitDir(), "anorak-trial-aaaaaaaaaaaa.container")
	require.NoError(t, os.MkdirAll(acc.unitDir(), 0o700))
	require.NoError(t, os.WriteFile(orphan, []byte("[Container]\n"), 0o600))

	pass()
	cur := get(tr)
	assert.Equal(t, anorak_model.FleetTrialLoading, cur.Phase)
	assert.NoFileExists(t, orphan, "a trial unit no active trial owns")
	r, err := actions_model.GetRunnerByID(ctx, cur.RunnerID)
	require.NoError(t, err)
	assert.True(t, r.Ephemeral, "one job")
	assert.True(t, r.IsDisabled, "no job before its image is in")
	assert.Equal(t, tr.Key, r.Name)
	var reg registration
	data, err := os.ReadFile(filepath.Join(acc.stateDir(tr.Key), ".runner"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, &reg))
	assert.True(t, reg.Ephemeral)
	assert.Equal(t, []string{"go:docker://" + image}, reg.Labels)
	config, err := os.ReadFile(filepath.Join(acc.stateDir(tr.Key), "config.yaml"))
	require.NoError(t, err)
	assert.Equal(t, "container:\n    force_pull: false\n", string(config), "Docker in its job, like a per-job runner; no caches, no pulls")
	unit, err := os.ReadFile(acc.unitFile(tr.Key))
	require.NoError(t, err)
	assert.Contains(t, string(unit), "PodmanArgs=--privileged --memory 1024m --cpus 2 --pids-limit 4096\n")
	assert.Contains(t, string(unit), "Network=slirp4netns\n")

	pass()
	cur = get(tr)
	assert.Equal(t, anorak_model.FleetTrialReady, cur.Phase)
	assert.Equal(t, "archive of "+image, stream.loaded[tr.Key], "its own archive, into its own runner")
	r, err = actions_model.GetRunnerByID(ctx, cur.RunnerID)
	require.NoError(t, err)
	assert.False(t, r.IsDisabled)

	stale := get(tr) // a pass read it ready, then its runner claimed its job
	task, _, err := actions_model.CreateTaskForRunner(ctx, r)
	require.NoError(t, err)
	require.NotNil(t, task)
	stalePass := &fleetPass{ctx: ctx, acc: acc, exec: fake, have: []string{"cpu", "memory", "pids"}}
	require.NoError(t, stalePass.runTrial(stale, "active"), "its job now has a task, which a ready trial reads as another runner's")
	assert.Equal(t, anorak_model.FleetTrialReady, stale.Phase, "the failed end leaves what the pass read")
	assert.Equal(t, anorak_model.FleetTrialRunning, get(tr).Phase)
	assert.FileExists(t, acc.unitFile(tr.Key), "its runner isn't taken apart mid-job")
	_, err = actions_model.GetRunnerByID(ctx, cur.RunnerID)
	require.NoError(t, err)
	pass()
	assert.Equal(t, anorak_model.FleetTrialRunning, get(tr).Phase)
	_, err = db.GetEngine(ctx).ID(task.ID).Cols("status").Update(&actions_model.ActionTask{Status: actions_model.StatusSuccess})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(bound.ID).Cols("status").Update(&actions_model.ActionRunJob{Status: actions_model.StatusSuccess})
	require.NoError(t, err)
	require.NoError(t, actions_model.DeleteRunner(ctx, r.ID)) // as a one-job runner's final report does
	pass()
	cur = get(tr)
	assert.Equal(t, anorak_model.FleetTrialEnded, cur.Phase)
	assert.Equal(t, "success", cur.Outcome)
	assert.NoFileExists(t, acc.unitFile(tr.Key))
	assert.NoDirExists(t, acc.stateDir(tr.Key))
	assert.Empty(t, cancelled)

	// a re-run's job not taken in time is cancelled with the trial, which goes
	attempt := &actions_model.ActionRunAttempt{RepoID: 1, RunID: run.ID, Attempt: 2, Status: actions_model.StatusWaiting}
	require.NoError(t, db.Insert(ctx, attempt))
	rerun := job("test", attempt.ID)
	late := newTrial("anorak-trial-ba9876543210", &anorak_model.FleetTrial{AttemptID: attempt.ID, JobName: rerun.Name})
	require.NoError(t, os.MkdirAll(late.Dir(), 0o700))
	pass()
	pass()
	assert.Equal(t, anorak_model.FleetTrialReady, get(late).Phase)
	_, err = db.GetEngine(ctx).ID(late.ID).Cols("deadline").Update(&anorak_model.FleetTrial{Deadline: timeutil.TimeStampNow() - 1})
	require.NoError(t, err)
	pass()
	cur = get(late)
	assert.Equal(t, anorak_model.FleetTrialEnded, cur.Phase)
	assert.Equal(t, anorak_model.FleetTrialTimedOut, cur.Outcome)
	assert.Equal(t, []int64{rerun.ID}, cancelled)
	assert.NoFileExists(t, acc.unitFile(late.Key))
	assert.NoDirExists(t, late.Dir(), "its archive goes with it")
	_, err = actions_model.GetRunnerByID(ctx, cur.RunnerID)
	assert.Error(t, err, "its runner row goes too")

	// a re-run trial whose attempt was never saved cancels nothing of any attempt
	unsaved := newTrial("anorak-trial-cccccccccccc", &anorak_model.FleetTrial{JobName: rerun.Name, Phase: anorak_model.FleetTrialDeleting, Outcome: anorak_model.FleetTrialFailed})
	_, err = db.GetEngine(ctx).ID(unsaved.ID).Cols("phase").Update(&anorak_model.FleetTrial{Phase: anorak_model.FleetTrialDeleting})
	require.NoError(t, err)
	_, err = db.GetEngine(ctx).ID(rerun.ID).Cols("status").Update(&actions_model.ActionRunJob{Status: actions_model.StatusWaiting})
	require.NoError(t, err)
	pass()
	assert.Equal(t, anorak_model.FleetTrialEnded, get(unsaved).Phase)
	assert.Equal(t, []int64{rerun.ID}, cancelled, "no new cancel")
}
