// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"context"
	"fmt"
	"slices"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/actions"
	"gitea.dev/modules/log"
)

// The in-process side of the runner API, for Anorak's own runner: the same writes as the UpdateTask and UpdateLog handlers.

// InputsForTask returns the typed `inputs.*` context of a claimed task's job.
func InputsForTask(ctx context.Context, task *actions_model.ActionTask) (map[string]any, error) {
	if err := task.LoadJob(ctx); err != nil {
		return nil, err
	}
	if err := task.Job.LoadRun(ctx); err != nil {
		return nil, err
	}
	return getInputsForJob(ctx, task.Job.Run, task.Job)
}

// AppendTaskLog adds rows to a task's log, unless the log is sealed already.
func AppendTaskLog(ctx context.Context, taskID int64, rows []*runnerv1.LogRow) error {
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if err != nil {
		return err
	}
	if task.LogInStorage || len(rows) == 0 && task.LogSize > 0 {
		return nil
	}
	ns, err := actions.WriteLogs(ctx, task.LogFilename, task.LogSize, rows) // with no rows at offset 0 it creates the file, for SealTaskLog to move
	if err != nil {
		return err
	}
	task.LogLength += int64(len(rows))
	for _, n := range ns {
		task.LogIndexes = append(task.LogIndexes, task.LogSize)
		task.LogSize += int64(n)
	}
	return actions_model.UpdateTask(ctx, task, "log_indexes", "log_length", "log_size")
}

// SealTaskLog moves a task's log to storage. It does nothing for a log sealed already, so a retry is safe.
func SealTaskLog(ctx context.Context, taskID int64) error {
	if err := AppendTaskLog(ctx, taskID, nil); err != nil {
		return err
	}
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if err != nil || task.LogInStorage {
		return err
	}
	remove, err := actions.TransferLogs(ctx, task.LogFilename)
	if err != nil {
		return fmt.Errorf("transfer logs: %w", err)
	}
	task.LogInStorage = true
	if err := actions_model.UpdateTask(ctx, task, "log_in_storage"); err != nil {
		return err
	}
	remove()
	return nil
}

// SettleTask stores a task's outputs and final state in one transaction, then tells everyone who waits on it.
// It returns a task left unchanged when a stop committed first.
func SettleTask(ctx context.Context, runnerID int64, state *runnerv1.TaskState, outputs map[string]string) (*actions_model.ActionTask, error) {
	task, err := actions_model.SettleTask(ctx, runnerID, state, outputs)
	if err != nil {
		return nil, err
	}
	return task, AfterTaskEnded(ctx, task)
}

// AfterTaskEnded posts statuses, notifies and emits the jobs that waited on a finished task. Each step is safe to repeat.
func AfterTaskEnded(ctx context.Context, task *actions_model.ActionTask) error {
	if err := task.LoadJob(ctx); err != nil {
		return err
	}
	if err := task.Job.LoadAttributes(ctx); err != nil {
		return err
	}
	CreateCommitStatusForRunJobs(ctx, task.Job.Run, task.Job)
	NotifyWorkflowJobStatusUpdateWithTask(ctx, task.Job, task)
	if err := EmitJobsIfReadyByRun(task.Job.RunID); err != nil {
		log.Error("Emit ready jobs of run %d: %v", task.Job.RunID, err)
	}
	if task.Job.Run.Status.IsDone() {
		NotifyWorkflowRunStatusUpdateWithReload(ctx, task.Job.RepoID, task.Job.RunID)
	}
	return nil
}

// NeedsOfJob returns the needs a job sees, as FindTaskNeeds resolves them for its runner: matrix results aggregated,
// outputs merged by completion, a reusable caller's outputs computed from its children.
func NeedsOfJob(ctx context.Context, job *actions_model.ActionRunJob) (map[string]*TaskNeed, error) {
	needs, _, err := FindTaskNeeds(ctx, job)
	return needs, err
}

// JobOutputs returns what jobs sharing one job ID pass to the jobs that need them, as FindTaskNeeds computes it.
func JobOutputs(ctx context.Context, jobs []*actions_model.ActionRunJob) (map[string]string, error) {
	if len(jobs) == 0 {
		return map[string]string{}, nil
	}
	all, err := actions_model.GetRunJobsByRunAndAttemptID(ctx, jobs[0].RunID, jobs[0].RunAttemptID)
	if err != nil {
		return nil, err
	}
	childrenByParent := map[int64][]*actions_model.ActionRunJob{}
	for _, j := range all {
		if j.ParentJobID != 0 {
			childrenByParent[j.ParentJobID] = append(childrenByParent[j.ParentJobID], j)
		}
	}
	sameID := slices.Clone(jobs)
	sortJobsByCompletion(sameID)
	merged := map[string]string{}
	for _, j := range sameID {
		if !j.Status.IsDone() || j.IsReusableCaller && j.Status != actions_model.StatusSuccess {
			continue
		}
		var outputs map[string]string
		if j.IsReusableCaller {
			outputs, err = computeReusableCallerOutputs(ctx, j, childrenByParent)
		} else {
			outputs, err = loadJobTaskOutputs(ctx, j)
		}
		if err != nil {
			return nil, err
		}
		merged = mergeTwoOutputs(outputs, merged)
	}
	return merged, nil
}
