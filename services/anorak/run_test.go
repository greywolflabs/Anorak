// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunFile(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&actions_service.EmitJobsIfReadyByRun, func(int64) error { return nil })() // CancelRun's emitter queue isn't started here
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	ciRepo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	var statuses []*git_model.CommitStatus
	defer test.MockVariableValue(&createStatus, func(_ context.Context, _ *repo_model.Repository, creator *user_model.User, sha string, status *git_model.CommitStatus) error {
		assert.Equal(t, user_model.GunterUserID, creator.ID)
		assert.Equal(t, "abc", sha)
		statuses = append(statuses, status)
		return nil
	})()
	lastStatus := func() *git_model.CommitStatus { return statuses[len(statuses)-1] }

	var actionRun *actions_model.ActionRun // of the latest run
	started := 0
	index := int64(1000)
	startErr := error(nil)
	defer test.MockVariableValue(&insertFileRun, func(ctx context.Context, run *anorak_model.Run, path string) error {
		started++
		if startErr != nil {
			return startErr
		}
		index++
		actionRun = &actions_model.ActionRun{RepoID: run.RepoID, Index: index, WorkflowID: path, Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(ctx, actionRun))
		return anorak_model.InsertRunFile(ctx, &anorak_model.RunFile{RunID: run.ID, File: path, ActionRunID: actionRun.ID})
	})()

	notifier := &Notifier{}
	finish := func(status actions_model.Status) {
		actionRun.Status = status
		_, err := db.GetEngine(t.Context()).ID(actionRun.ID).Cols("status").Update(actionRun)
		require.NoError(t, err)
		notifier.WorkflowRunStatusUpdate(t.Context(), repo, doer, actionRun)
	}
	startLine := func(stages [][]string) *anorak_model.Run {
		started, statuses = 0, nil
		startErr = nil
		startRun(t.Context(), &RunRequest{
			TriggerID: 7, TriggerName: "build", Repo: repo, Doer: doer, Event: "push", Ref: "refs/heads/main", CommitSHA: "abc", CIRepo: ciRepo, CICommitSHA: "def",
			Stages: stages, Params: map[string]any{"k": "v"},
			Payload: func() (*EventPayload, error) {
				return &EventPayload{HookEvent: webhook_module.HookEventPush, TriggerEvent: "push", Title: "a commit", JSON: "{}"}, nil
			},
		})
		run := &anorak_model.Run{}
		has, err := db.GetEngine(t.Context()).Desc("id").Get(run)
		require.NoError(t, err)
		require.True(t, has)
		return run
	}
	start := func() *anorak_model.Run { return startLine([][]string{{"build.yaml"}}) }
	reload := func(run *anorak_model.Run) *anorak_model.Run {
		run, err := anorak_model.GetRun(t.Context(), run.ID)
		require.NoError(t, err)
		return run
	}

	t.Run("a run records the request and ends with its file", func(t *testing.T) {
		run := start()
		assert.Equal(t, anorak_model.Run{
			ID: run.ID, OwnerID: repo.OwnerID, TriggerID: 7, TriggerName: "build", RepoID: repo.ID, CommitSHA: "abc", CIRepoID: ciRepo.ID, CICommitSHA: "def",
			Status: anorak_model.RunRunning, Stages: [][]string{{"build.yaml"}},
			Params: map[string]any{"k": "v"}, Title: "a commit", Ref: "refs/heads/main", Event: "push", TriggerEvent: "push", EventPayload: `{"sender_can_write":true,"sender_is_admin":true}`,
			TriggerUserID: doer.ID, PipelinePath: "build.yaml", CreatedUnix: run.CreatedUnix, UpdatedUnix: run.UpdatedUnix,
		}, *run)
		assert.Equal(t, 1, started)
		require.Len(t, statuses, 1)
		assert.Equal(t, commitstatus.CommitStatusPending, statuses[0].State)
		assert.Equal(t, "anorak/build", statuses[0].Context)
		finish(actions_model.StatusSuccess)
		finish(actions_model.StatusSuccess) // notified twice
		require.Len(t, statuses, 2)
		assert.Equal(t, commitstatus.CommitStatusSuccess, lastStatus().State)
		assert.Equal(t, fmt.Sprintf("%s/triggers/runs/%d", repo.Link(), run.ID), lastStatus().TargetURL, "the status links the run's address, which opens its Actions run")
		assert.Equal(t, anorak_model.RunSuccess, reload(run).Status)
	})

	t.Run("a failed file fails the run, and a re-run starts it again", func(t *testing.T) {
		run := start()
		finish(actions_model.StatusFailure)
		run = reload(run)
		assert.Equal(t, anorak_model.RunFailure, run.Status)
		assert.Equal(t, "build.yaml failed", run.Message)
		assert.Equal(t, commitstatus.CommitStatusFailure, lastStatus().State)
		assert.Equal(t, "build.yaml failed", lastStatus().Description)

		_, err := RerunRun(t.Context(), doer, start())
		require.Error(t, err, "a running run cannot be re-run")
		started, statuses = 0, nil
		rerun, err := RerunRun(t.Context(), doer, run)
		require.NoError(t, err)
		assert.Equal(t, run.ID, rerun.RerunOfID)
		assert.Equal(t, 1, started)
		require.Len(t, statuses, 1)
		assert.Equal(t, "anorak/build", statuses[0].Context, "a re-run posts the run's own status")
		finish(actions_model.StatusSuccess)
		assert.Equal(t, anorak_model.RunSuccess, reload(rerun).Status)
		assert.Equal(t, anorak_model.RunFailure, reload(run).Status, "the run it re-ran keeps its result")
	})

	t.Run("a line of several files does not start", func(t *testing.T) {
		run := startLine([][]string{{"build.yaml"}, {"test.yaml", "lint.yaml"}})
		assert.Zero(t, started)
		run = reload(run)
		assert.Equal(t, anorak_model.RunFailure, run.Status)
		assert.Equal(t, ErrMultiFileTrigger.Error(), run.Message)
		assert.Equal(t, ErrMultiFileTrigger.Error(), lastStatus().Description)
	})

	t.Run("recovery ends a run whose Actions run finished unnoticed", func(t *testing.T) {
		run := start()
		actionRun.Status = actions_model.StatusSuccess
		_, err := db.GetEngine(t.Context()).ID(actionRun.ID).Cols("status").Update(actionRun)
		require.NoError(t, err)
		require.NoError(t, RecoverRuns(t.Context()))
		assert.Equal(t, anorak_model.RunSuccess, reload(run).Status)
	})

	t.Run("recovery fails a run that never finished starting, once it is stale, and an older stage-line run", func(t *testing.T) {
		run := &anorak_model.Run{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TriggerName: "build", CommitSHA: "abc", CIRepoID: ciRepo.ID, CICommitSHA: "def",
			Status: anorak_model.RunRunning, Stages: [][]string{{"a.yaml"}},
		}
		require.NoError(t, anorak_model.InsertRun(t.Context(), run))
		staged := &anorak_model.Run{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TriggerName: "build", CommitSHA: "abc", CIRepoID: ciRepo.ID, CICommitSHA: "def",
			Status: anorak_model.RunRunning, Stages: [][]string{{"a.yaml"}, {"b.yaml"}},
		}
		require.NoError(t, anorak_model.InsertRun(t.Context(), staged))

		require.NoError(t, RecoverRuns(t.Context()))
		assert.Equal(t, anorak_model.RunRunning, reload(run).Status, "it may still be starting")
		staged = reload(staged)
		assert.Equal(t, anorak_model.RunFailure, staged.Status)
		assert.Equal(t, ErrMultiFileTrigger.Error(), staged.Message)

		run.UpdatedUnix = timeutil.TimeStamp(time.Now().Add(-time.Hour).Unix())
		_, err := db.GetEngine(t.Context()).ID(run.ID).Cols("updated_unix").NoAutoTime().Update(run)
		require.NoError(t, err)
		statuses = nil
		require.NoError(t, RecoverRuns(t.Context()))
		run = reload(run)
		assert.Equal(t, anorak_model.RunFailure, run.Status)
		assert.Equal(t, "it did not finish starting; re-run it", run.Message)
		require.Len(t, statuses, 1)
		assert.Equal(t, commitstatus.CommitStatusFailure, statuses[0].State)
	})

	t.Run("a cancelled file cancels the run", func(t *testing.T) {
		run := start()
		finish(actions_model.StatusCancelled)
		run = reload(run)
		assert.Equal(t, anorak_model.RunCancelled, run.Status)
		assert.Equal(t, "build.yaml was cancelled", run.Message)
		assert.Equal(t, commitstatus.CommitStatusFailure, lastStatus().State, "a status has no cancelled state")
	})

	t.Run("a file that cannot start fails the run with the reason", func(t *testing.T) {
		started, statuses = 0, nil
		startErr = errors.New("x.yaml is not in the pipeline repo")
		startRun(t.Context(), &RunRequest{
			TriggerID: 7, TriggerName: "build", Repo: repo, Doer: doer, CommitSHA: "abc", CIRepo: ciRepo, CICommitSHA: "def", Stages: [][]string{{"x.yaml"}},
			Payload: func() (*EventPayload, error) { return &EventPayload{JSON: "{}"}, nil },
		})
		run := &anorak_model.Run{}
		_, err := db.GetEngine(t.Context()).Desc("id").Get(run)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.RunFailure, run.Status)
		assert.Equal(t, "x.yaml is not in the pipeline repo", run.Message)
		require.Len(t, statuses, 2)
		assert.Equal(t, commitstatus.CommitStatusFailure, lastStatus().State)
		assert.Equal(t, "x.yaml is not in the pipeline repo", lastStatus().Description)
	})

	t.Run("a CI ref that cannot be resolved fails the run without starting it", func(t *testing.T) {
		started, statuses = 0, nil
		startRun(t.Context(), &RunRequest{
			TriggerID: 7, TriggerName: "build", Repo: repo, CommitSHA: "abc", CIRepo: ciRepo, Stages: [][]string{{"x.yaml"}}, Err: errors.New("branch gone does not exist"),
			Payload: func() (*EventPayload, error) { return &EventPayload{JSON: "{}"}, nil },
		})
		assert.Zero(t, started)
		require.Len(t, statuses, 1, "no pending status first")
		assert.Equal(t, commitstatus.CommitStatusFailure, lastStatus().State)
		assert.Equal(t, "branch gone does not exist", lastStatus().Description)
	})

	t.Run("a run of an event without a commit of its own posts no status anywhere and is in its trigger's History", func(t *testing.T) {
		startNoStatus := func(edit func(req *RunRequest)) *anorak_model.Run {
			started, startErr = 0, nil
			req := &RunRequest{
				TriggerID: 7, TriggerName: "build", Repo: repo, Doer: doer, Ref: "refs/heads/main", CommitSHA: "abc", CIRepo: ciRepo, CICommitSHA: "def",
				Stages: [][]string{{"build.yaml"}}, Payload: func() (*EventPayload, error) { return &EventPayload{TriggerEvent: "delete", JSON: "{}"}, nil }, NoStatus: true,
			}
			req.History = eventHistory(req, &matchEvent{typ: "delete", ref: "refs/heads/gone"})
			edit(req)
			run := startRun(t.Context(), req)
			require.NotNil(t, run)
			assert.True(t, reload(run).NoStatus)
			return run
		}
		statuses = nil

		run := startNoStatus(func(*RunRequest) {})
		assert.Equal(t, 1, started)
		finish(actions_model.StatusFailure)
		assert.Equal(t, anorak_model.RunFailure, reload(run).Status)
		rerun, err := RerunRun(t.Context(), doer, reload(run))
		require.NoError(t, err)
		assert.True(t, rerun.NoStatus, "a re-run keeps it")
		finish(actions_model.StatusSuccess)
		entries, err := db.Find[anorak_model.TriggerHistory](t.Context(), anorak_model.FindTriggerHistoryOptions{RepoID: repo.ID, TriggerID: 7})
		require.NoError(t, err)
		require.NotEmpty(t, entries)
		assert.Equal(t, anorak_model.TriggerHistory{
			ID: entries[0].ID, OwnerID: repo.OwnerID, RepoID: repo.ID, TriggerID: 7, Action: anorak_model.TriggerHistoryEvent, DoerID: doer.ID, RunID: run.ID,
			Changes:     []anorak_model.TriggerFieldChange{{Field: "event", After: "delete"}, {Field: "ref", After: "refs/heads/gone"}, {Field: "commit", After: "abc"}},
			CreatedUnix: entries[0].CreatedUnix,
		}, *entries[0], "the newest entry")

		startNoStatus(func(req *RunRequest) { req.NeedApproval = true })
		startNoStatus(func(req *RunRequest) { req.Err = errors.New("branch gone does not exist") })
		startNoStatus(func(*RunRequest) { startErr = errors.New("x.yaml is not in the pipeline repo") })
		startNoStatus(func(req *RunRequest) { req.LoopGuard = "Not started" })
		assert.Empty(t, statuses)
	})

	t.Run("Actions runs Anorak did not start are ignored", func(t *testing.T) {
		ar := &actions_model.ActionRun{RepoID: repo.ID, Index: 5000, WorkflowID: "other.yaml", Status: actions_model.StatusFailure}
		require.NoError(t, db.Insert(t.Context(), ar))
		notifier.WorkflowRunStatusUpdate(t.Context(), repo, doer, ar)
	})
}

func TestActionInputs(t *testing.T) {
	params := []pipeline.Param{
		{Name: "env", Type: pipeline.ParamChoice, Choices: []string{"dev", "prod"}, HasDefault: true, Default: "dev"},
		{Name: "n", Type: pipeline.ParamNumber},
		{Name: "debug", Type: pipeline.ParamBoolean, HasDefault: true, Default: "true"},
		{Name: "fast", Type: pipeline.ParamBoolean},
		{Name: "note", Type: pipeline.ParamString, HasDefault: true, Default: "hi"},
		{Name: "unset", Type: pipeline.ParamString},
	}
	got := actionInputs(params, map[string]any{"env": "prod", "n": float64(3), "fast": true, "note": ""})
	assert.Equal(t, map[string]any{"env": "prod", "n": "3", "debug": true, "fast": true, "note": ""}, got,
		"given values win, defaults fill the rest, numbers are strings, booleans are bools, and an input with neither is left out")
}

// TestCancelOlderRuns: a trigger that cancels older runs ends its running automatic runs of the same ref and Actions
// event on other commits when a new one starts, before the new one's pending status.
func TestCancelOlderRuns(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	var statuses []string
	defer test.MockVariableValue(&createStatus, func(_ context.Context, _ *repo_model.Repository, _ *user_model.User, sha string, status *git_model.CommitStatus) error {
		statuses = append(statuses, sha+" "+string(status.State)+" "+status.Description)
		return nil
	})()
	defer test.MockVariableValue(&insertFileRun, func(context.Context, *anorak_model.Run, string) error { return nil })()
	var debug, needApproval bool
	start := func(sha, ref, triggerEvent string, cancelOlder, manual bool) *anorak_model.Run {
		return startRun(t.Context(), &RunRequest{
			TriggerID: 9, TriggerName: "build", Repo: repo, Doer: doer, Ref: git.RefName(ref), CommitSHA: sha, CICommitSHA: "ci",
			Stages: [][]string{{"build.yaml"}}, CancelOlder: cancelOlder, Manual: manual, Debug: debug, NeedApproval: needApproval,
			Payload: func() (*EventPayload, error) {
				return &EventPayload{HookEvent: webhook_module.HookEventType(triggerEvent), TriggerEvent: triggerEvent, JSON: "{}"}, nil
			},
		})
	}
	status := func(run *anorak_model.Run) string {
		run, err := anorak_model.GetRun(t.Context(), run.ID)
		require.NoError(t, err)
		return string(run.Status) + " " + run.Message
	}

	first := start("a1", "refs/heads/main", "push", false, false)
	manual := start("a2", "refs/heads/main", "push", false, true)
	debug = true
	debugRun := start("a3", "refs/heads/main", "push", false, false)
	debug, needApproval = false, true
	waiting := start("a4", "refs/heads/main", "push", false, false)
	needApproval = false
	other := start("b1", "refs/heads/dev", "push", false, false)
	opened := start("p1", "refs/pull/1/head", "pull_request", false, false)
	again := start("c1", "refs/heads/main", "push", false, false)
	assert.Equal(t, "running ", status(first), "a trigger that doesn't cancel older runs keeps them")

	statuses = nil
	latest := start("c2", "refs/heads/main", "push", true, false)
	assert.Equal(t, fmt.Sprintf("cancelled superseded by run #%d", latest.ID), status(first))
	assert.Equal(t, fmt.Sprintf("cancelled superseded by run #%d", latest.ID), status(again))
	assert.Equal(t, "running ", status(manual), "a manual run stays")
	assert.Equal(t, "running ", status(debugRun), "a debug run stays")
	assert.Equal(t, fmt.Sprintf("cancelled superseded by run #%d", latest.ID), status(waiting), "one waiting for approval goes too")
	assert.Equal(t, "running ", status(other), "another branch's stays")
	assert.Equal(t, "running ", status(opened))
	assert.Equal(t, "c2 pending Running", statuses[len(statuses)-1], "the new run's pending status comes last")

	start("c2", "refs/heads/main", "push", true, false)
	assert.Equal(t, "running ", status(latest), "an older run of the same commit stays")

	synced := start("p2", "refs/pull/1/head", "pull_request", true, false) // a pull_request_sync run is a pull_request one to Actions
	assert.Equal(t, fmt.Sprintf("cancelled superseded by run #%d", synced.ID), status(opened))
}
