// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"errors"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	"gitea.dev/models/db"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// getTaskForWrite reads a task with a row lock where the database has one, so a stop and a report on it take turns.
func getTaskForWrite(ctx context.Context, id int64, task *ActionTask) (bool, error) {
	sess := db.GetEngine(ctx).ID(id)
	if setting.Database.Type.IsMySQL() || setting.Database.Type.IsPostgreSQL() {
		sess = sess.ForUpdate()
	}
	return sess.Get(task)
}

// LockRunningTask locks the task's row inside the caller's transaction, as a stop does, and reports whether it still runs.
func LockRunningTask(ctx context.Context, id int64) (bool, error) {
	task := &ActionTask{}
	has, err := getTaskForWrite(ctx, id, task)
	return has && task.Status == StatusRunning, err
}

var errTaskChanged = errors.New("the task changed while it was reported")

// updateTaskIfStatus writes task only while its stored status is still from, so a concurrent stop and a runner's report can't overwrite each other.
func updateTaskIfStatus(ctx context.Context, task *ActionTask, from Status, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).ID(task.ID).Where("status = ?", from).Cols(cols...).Update(task)
	if err != nil || n == 0 {
		return false, err
	}
	if task.Status.IsDone() && util.SliceContainsString(cols, "status") {
		return true, DeleteEphemeralRunner(ctx, task.RunnerID)
	}
	return true, nil
}

// SettleTask reports a task's final state like UpdateTaskByState, and stores its outputs in the same transaction when that ends it with success or failure.
func SettleTask(ctx context.Context, runnerID int64, state *runnerv1.TaskState, outputs map[string]string) (*ActionTask, error) {
	return updateTaskByState(ctx, runnerID, state, func(ctx context.Context, task *ActionTask) error {
		for k, v := range outputs {
			if err := InsertTaskOutputIfNotExist(ctx, task.ID, k, v); err != nil {
				return err
			}
		}
		return nil
	})
}

// TouchRunningTasks keeps a runner's running tasks off the zombie list, in one write.
func TouchRunningTasks(ctx context.Context, runnerID int64, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := db.GetEngine(ctx).In("id", ids).And(builder.Eq{"runner_id": runnerID, "status": StatusRunning}).Cols("updated").Update(&ActionTask{})
	return err
}

// TaskStatuses reads the status of each task, in one query.
func TaskStatuses(ctx context.Context, ids []int64) (map[int64]Status, error) {
	statuses := make(map[int64]Status, len(ids))
	if len(ids) == 0 {
		return statuses, nil
	}
	var tasks []*ActionTask
	if err := db.GetEngine(ctx).In("id", ids).Cols("id", "status").Find(&tasks); err != nil {
		return nil, err
	}
	for _, t := range tasks {
		statuses[t.ID] = t.Status
	}
	return statuses, nil
}

// OpenTasksOfRunner returns a runner's running and cancelling tasks.
func OpenTasksOfRunner(ctx context.Context, runnerID int64) ([]*ActionTask, error) {
	var tasks []*ActionTask
	return tasks, db.GetEngine(ctx).Where(builder.Eq{"runner_id": runnerID}.And(builder.In("status", StatusRunning, StatusCancelling))).Find(&tasks)
}

// UnsealedEndedTasksOfRunner returns a runner's ended tasks whose log isn't in storage yet.
func UnsealedEndedTasksOfRunner(ctx context.Context, runnerID int64) ([]*ActionTask, error) {
	var tasks []*ActionTask
	return tasks, db.GetEngine(ctx).Where(builder.Eq{"runner_id": runnerID, "log_in_storage": false}.And(builder.Gt{"stopped": 0})).Find(&tasks)
}

// UnfinishedRunsWithTasksEndedSince returns the runs, still going and with blocked jobs, of a runner's tasks that ended since then.
func UnfinishedRunsWithTasksEndedSince(ctx context.Context, runnerID int64, since timeutil.TimeStamp) ([]int64, error) {
	var runIDs []int64
	return runIDs, db.GetEngine(ctx).Table("action_task").Distinct("action_run_job.run_id").
		Join("INNER", "action_run_job", "action_run_job.id = action_task.job_id").
		Join("INNER", "action_run", "action_run.id = action_run_job.run_id").
		Where(builder.Eq{"action_task.runner_id": runnerID}.And(builder.Gte{"action_task.stopped": since})).
		And(builder.In("action_run.status", StatusWaiting, StatusRunning, StatusBlocked)).
		And(builder.In("action_run_job.run_id", builder.Select("run_id").From("action_run_job").Where(builder.Eq{"status": StatusBlocked}))).
		Find(&runIDs)
}
