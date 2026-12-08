// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"slices"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
)

// NodeRunStatus is one node of a pipeline file's run, as its graph trace shows it.
type NodeRunStatus struct {
	Status string `json:"st"`            // ok, fail, run, wait (for approval), skip or pend
	JobID  int64  `json:"job,omitzero"`  // the node's first job, whose log it links to; left out for a viewer without Actions read
	Secs   int64  `json:"secs,omitzero"` // how long a finished node took, or a running one has been running
}

// nodeSecs is how long a node's jobs took, first start to last stop, or have been running when one still is.
func nodeSecs(status string, jobs []*actions_model.ActionRunJob, now timeutil.TimeStamp) int64 {
	var start, stop timeutil.TimeStamp
	for _, j := range jobs {
		if j.Started > 0 && (start == 0 || j.Started < start) {
			start = j.Started
		}
		stop = max(stop, j.Stopped)
	}
	switch {
	case start == 0:
		return 0
	case status == "run":
		return max(int64(now-start), 0)
	case status == "ok" || status == "fail":
		return max(int64(stop-start), 0)
	}
	return 0
}

func nodeStatus(s actions_model.Status) string {
	switch s {
	case actions_model.StatusSuccess:
		return "ok"
	case actions_model.StatusFailure, actions_model.StatusCancelled:
		return "fail"
	case actions_model.StatusRunning, actions_model.StatusCancelling:
		return "run"
	case actions_model.StatusSkipped:
		return "skip"
	}
	return "pend"
}

// jobNodeStatus is nodeStatus, with a running job that waits for a person's approval as wait.
func jobNodeStatus(j *actions_model.ActionRunJob, approvals map[int64]bool) string {
	s := nodeStatus(j.Status)
	if s == "run" && approvals[j.ID] {
		return "wait"
	}
	return s
}

// rollUp gives a node with several jobs, like a matrix, one status: unfinished (running, waiting, then not started) before failed, then succeeded.
func rollUp(statuses []string) string {
	for _, want := range []string{"run", "wait", "pend", "fail", "ok"} {
		if slices.Contains(statuses, want) {
			return want
		}
	}
	return "skip"
}

// RunNodeStatuses returns each node of a pipeline file's Actions run by its job ID in the file, from its latest attempt.
func RunNodeStatuses(ctx context.Context, actionRun *actions_model.ActionRun) (map[string]NodeRunStatus, error) {
	jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
	if err != nil {
		return nil, err
	}
	return RunNodeStatusesOf(ctx, actionRun, jobs, actionRun.IsAwaitingApproval())
}

// RunNodeStatusesOf is RunNodeStatuses for one attempt's jobs, waiting telling whether that attempt waits for approval.
// A run through the generated caller has the file's nodes as the caller's children; a file run directly has them at
// the top. Before Actions expands the caller, as while the run waits for approval, the "" entry stands for every node.
func RunNodeStatusesOf(ctx context.Context, actionRun *actions_model.ActionRun, jobs []*actions_model.ActionRunJob, waiting bool) (map[string]NodeRunStatus, error) {
	var parent int64
	var top []*actions_model.ActionRunJob
	for _, j := range jobs {
		if j.ParentJobID == 0 {
			top = append(top, j)
		}
	}
	if len(top) == 1 && top[0].IsReusableCaller && top[0].JobID == pipelineCallerJob {
		parent = top[0].ID
		if !top[0].IsExpanded {
			s := nodeStatus(top[0].Status)
			if s == "pend" && waiting {
				s = "wait"
			}
			return map[string]NodeRunStatus{"": {Status: s, JobID: top[0].ID, Secs: nodeSecs(s, top, timeutil.TimeStampNow())}}, nil
		}
	}
	approvals, err := anorak_model.WaitingApprovalJobs(ctx, actionRun.ID)
	if err != nil {
		return nil, err
	}
	grouped := map[string][]string{}
	nodeJobs := map[string][]*actions_model.ActionRunJob{}
	out := map[string]NodeRunStatus{}
	for _, j := range jobs {
		if j.ParentJobID != parent {
			continue
		}
		grouped[j.JobID] = append(grouped[j.JobID], jobNodeStatus(j, approvals))
		nodeJobs[j.JobID] = append(nodeJobs[j.JobID], j)
		if _, ok := out[j.JobID]; !ok {
			out[j.JobID] = NodeRunStatus{JobID: j.ID}
		}
	}
	now := timeutil.TimeStampNow()
	for id, statuses := range grouped {
		s := rollUp(statuses)
		if s == "pend" && waiting {
			s = "wait"
		}
		out[id] = NodeRunStatus{Status: s, JobID: out[id].JobID, Secs: nodeSecs(s, nodeJobs[id], now)}
	}
	return out, nil
}

// RunActionRun returns a pipeline file's run's one Actions run, nil when it has none yet.
func RunActionRun(ctx context.Context, run *anorak_model.Run) (*actions_model.ActionRun, error) {
	if run.PipelinePath == "" {
		return nil, nil //nolint:nilnil // a stage-line run has no single Actions run
	}
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil || len(files) != 1 {
		return nil, err
	}
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, files[0].ActionRunID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, nil //nolint:nilnil // deleted with its run's Actions history
	}
	return actionRun, err
}
