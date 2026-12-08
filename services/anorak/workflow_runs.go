// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

// LatestWorkflowRuns returns the newest run of each of a repo's own workflow files by workflow ID, leaving out the runs
// triggers and scoped workflows start, whose files live in another repo.
func LatestWorkflowRuns(ctx context.Context, repoID int64) (map[string]*actions_model.ActionRun, error) {
	latest := builder.Select("MAX(id)").From("action_run").Where(builder.Eq{"repo_id": repoID, "is_scoped_run": false}).GroupBy("workflow_id")
	runs := make([]*actions_model.ActionRun, 0, 8)
	if err := db.GetEngine(ctx).Where(builder.In("id", latest)).Find(&runs); err != nil {
		return nil, err
	}
	byWorkflow := make(map[string]*actions_model.ActionRun, len(runs))
	for _, r := range runs {
		byWorkflow[r.WorkflowID] = r
	}
	return byWorkflow, nil
}

// ActionRunDot is an Actions run's status as a file list's dot, the way a pipeline file's last run shows.
func ActionRunDot(s actions_model.Status) string {
	switch s {
	case actions_model.StatusSuccess:
		return "ok"
	case actions_model.StatusFailure, actions_model.StatusCancelled:
		return "fail"
	case actions_model.StatusWaiting, actions_model.StatusBlocked, actions_model.StatusPending:
		return "wait"
	case actions_model.StatusRunning, actions_model.StatusCancelling:
		return "run"
	}
	return ""
}

// WorkflowRunPath is the path of the file a workflow run ran: its WorkflowID in the workflow folder Actions used at its
// commit. util.ErrNotExist when that commit is gone or had none.
func WorkflowRunPath(ctx context.Context, repo *repo_model.Repository, run *actions_model.ActionRun) (string, error) {
	dir, err := ActiveWorkflowDir(ctx, repo, run.CommitSHA)
	if git.IsErrNotExist(err) || err == nil && dir == "" {
		return "", util.ErrNotExist
	} else if err != nil {
		return "", err
	}
	return dir + "/" + run.WorkflowID, nil
}

// WorkflowFileRun is a repo's own run of the workflow file at path: a run that isn't scoped (no trigger's or test's),
// whose WorkflowID is the file's path in the workflow folder Actions ran it from at its commit. Anything else is
// util.ErrNotExist.
func WorkflowFileRun(ctx context.Context, repo *repo_model.Repository, path string, id int64) (*actions_model.ActionRun, error) {
	run, err := actions_model.GetRunByRepoAndID(ctx, repo.ID, id)
	if err != nil {
		return nil, err
	}
	if run.IsScopedRun {
		return nil, util.ErrNotExist
	}
	ran, err := WorkflowRunPath(ctx, repo, run)
	if err != nil {
		return nil, err
	}
	if path != ran {
		return nil, util.ErrNotExist
	}
	return run, nil
}
