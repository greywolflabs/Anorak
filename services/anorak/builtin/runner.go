// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"

	"google.golang.org/protobuf/types/known/timestamppb"
)

// Tests shorten these.
var (
	PollInterval      = 2 * time.Second
	ReconcileInterval = time.Minute
	MaxLive           = 256
)

// Runner is the one owner of the built-in runner's tasks: a task is run, settled or sealed only while it's in live.
// The loop claims, registers and reconciles one after the other, so a reconcile never sees a claimed task unregistered.
type Runner struct {
	mu   sync.Mutex
	live map[int64]context.CancelCauseFunc
	row  *actions_model.ActionRunner
	root context.Context // ends when Anorak shuts down
}

// Start runs the built-in runner until ctx ends.
func Start(ctx context.Context) *Runner {
	r := &Runner{live: map[int64]context.CancelCauseFunc{}, root: ctx}
	go r.loop(ctx)
	return r
}

func (r *Runner) runnerID() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.row.ID
}

func heartbeatInterval() time.Duration {
	return max(100*time.Millisecond, min(30*time.Second, setting.Actions.ZombieTaskTimeout/3))
}

func (r *Runner) loop(ctx context.Context) {
	var lastReconcile, lastBeat time.Time
	for {
		if err := r.refreshRow(ctx); err != nil {
			log.Error("Anorak's built-in runner: %v", err)
		} else {
			if time.Since(lastReconcile) >= ReconcileInterval {
				r.reconcile(ctx)
				lastReconcile = time.Now()
			}
			r.checkStops(ctx)
			if time.Since(lastBeat) >= heartbeatInterval() {
				r.heartbeat(ctx)
				lastBeat = time.Now()
			}
			r.pick(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(PollInterval):
		}
	}
}

// refreshRow re-reads the runner row, and brings it back when something removed it.
func (r *Runner) refreshRow(ctx context.Context) error {
	row, err := actions_model.GetRunnerByUUID(ctx, actions_model.BuiltinRunnerUUID)
	if errors.Is(err, util.ErrNotExist) {
		row, err = actions_model.EnsureBuiltinRunner(ctx)
	}
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.row = row
	r.mu.Unlock()
	return nil
}

func (r *Runner) liveIDs() []int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := make([]int64, 0, len(r.live))
	for id := range r.live {
		ids = append(ids, id)
	}
	return ids
}

func (r *Runner) owns(taskID int64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.live[taskID]
	return ok
}

// register takes ownership of a task, false when someone already owns it.
func (r *Runner) register(ctx context.Context, taskID int64) (context.Context, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.live[taskID]; ok {
		return nil, false
	}
	stop, cancel := context.WithCancelCause(ctx)
	r.live[taskID] = cancel
	return stop, true
}

func (r *Runner) release(taskID int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cancel, ok := r.live[taskID]; ok {
		cancel(nil)
		delete(r.live, taskID)
	}
}

func (r *Runner) pick(ctx context.Context) {
	for range 16 {
		r.mu.Lock()
		full, row := len(r.live) >= MaxLive, r.row
		r.mu.Unlock()
		if full {
			return
		}
		payload, ok, _, err := actions_service.TryPickTask(ctx, row)
		if err != nil {
			log.Error("Anorak's built-in runner: pick a task: %v", err)
			return
		}
		if !ok {
			return
		}
		stop, _ := r.register(ctx, payload.GetId())
		go r.runTask(stop, payload, 0)
	}
}

// checkStops cancels the nodes whose task was cancelled or stopped meanwhile.
func (r *Runner) checkStops(ctx context.Context) {
	statuses, err := actions_model.TaskStatuses(ctx, r.liveIDs())
	if err != nil {
		log.Error("Anorak's built-in runner: read task statuses: %v", err)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, status := range statuses {
		if status == actions_model.StatusCancelling || status.IsDone() {
			if cancel, ok := r.live[id]; ok {
				cancel(errStopped)
			}
		}
	}
}

func (r *Runner) heartbeat(ctx context.Context) {
	if err := actions_model.TouchRunningTasks(ctx, r.runnerID(), r.liveIDs()); err != nil {
		log.Error("Anorak's built-in runner: heartbeat: %v", err)
	}
}

// reconcile resumes or settles the tasks no one owns (left by a restart or a failed settle), seals logs left unsealed
// and emits the jobs of runs whose emit was lost.
func (r *Runner) reconcile(ctx context.Context) {
	runnerID := r.runnerID()
	open, err := actions_model.OpenTasksOfRunner(ctx, runnerID)
	if err != nil {
		log.Error("Anorak's built-in runner: reconcile: %v", err)
		return
	}
	for _, task := range open {
		stop, ok := r.register(ctx, task.ID)
		if !ok {
			continue
		}
		payload, err := resumable(ctx, task)
		switch {
		case err != nil: // the next reconcile tries again
			log.Error("Anorak's built-in runner: resume task %d: %v", task.ID, err)
		case payload != nil:
			go r.runTask(stop, payload, task.LogLength)
			continue
		default:
			r.settleOrphan(ctx, runnerID, task)
		}
		r.release(task.ID)
	}
	for _, res := range resumers() {
		res.Sweep(ctx, r.owns)
	}

	unsealed, err := actions_model.UnsealedEndedTasksOfRunner(ctx, runnerID)
	if err != nil {
		log.Error("Anorak's built-in runner: reconcile: %v", err)
		return
	}
	for _, task := range unsealed {
		if _, ok := r.register(ctx, task.ID); !ok {
			continue
		}
		if err := actions_service.SealTaskLog(ctx, task.ID); err != nil {
			log.Error("Anorak's built-in runner: seal the log of task %d: %v", task.ID, err)
		}
		r.release(task.ID)
	}

	runIDs, err := actions_model.UnfinishedRunsWithTasksEndedSince(ctx, runnerID, timeutil.TimeStamp(time.Now().Add(-24*time.Hour).Unix()))
	if err != nil {
		log.Error("Anorak's built-in runner: reconcile: %v", err)
		return
	}
	for _, id := range slices.Compact(runIDs) {
		if err := actions_service.EmitJobsIfReadyByRun(id); err != nil {
			log.Error("Anorak's built-in runner: emit the jobs of run %d: %v", id, err)
		}
	}
}

// resumable is the payload to run a lost task again with, or nil when no executor resumes it.
func resumable(ctx context.Context, task *actions_model.ActionTask) (*runnerv1.Task, error) {
	for _, res := range resumers() {
		if ok, err := res.Resumes(ctx, task); err != nil || ok {
			if err != nil {
				return nil, err
			}
			return actions_service.BuildRunnerTask(ctx, task)
		}
	}
	return nil, nil //nolint:nilnil // nothing resumes it
}

func (r *Runner) settleOrphan(ctx context.Context, runnerID int64, task *actions_model.ActionTask) {
	result := util.Iif(task.Status == actions_model.StatusCancelling, runnerv1.Result_RESULT_CANCELLED, runnerv1.Result_RESULT_FAILURE)
	if err := actions_service.AppendTaskLog(ctx, task.ID, []*runnerv1.LogRow{{Time: timestamppb.Now(), Content: "Anorak lost this node while it ran (a restart, or its result couldn't be saved)"}}); err != nil {
		log.Error("Anorak's built-in runner: log task %d: %v", task.ID, err)
	}
	state := &runnerv1.TaskState{Id: task.ID, Result: result, StoppedAt: timestamppb.Now(), Steps: []*runnerv1.StepState{{Id: 0, Result: result, StoppedAt: timestamppb.Now()}}}
	if _, err := actions_service.SettleTask(ctx, runnerID, state, nil); err != nil {
		log.Error("Anorak's built-in runner: settle task %d: %v", task.ID, err)
		return
	}
	if err := actions_service.SealTaskLog(ctx, task.ID); err != nil {
		log.Error("Anorak's built-in runner: seal the log of task %d: %v", task.ID, err)
	}
}
