// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/actions"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

const (
	pipelineRunsLimit = 10
	pipelineRunsMax   = 50
	jobLogLines       = 40
	jobLogMax         = 4 * 1024
	jobLogExcerpts    = 10 // a run's, so a failed matrix can't flood the answer
	jobLogHidden      = "needs read access to Actions"
)

var errNoSuchRun = agentErr(http.StatusNotFound, "not_found", "no such run")

func agentTime(ts timeutil.TimeStamp) string {
	if ts.IsZero() {
		return ""
	}
	return ts.AsTime().UTC().Format(time.RFC3339)
}

// pipelineRuns answers runs as the pipeline tools give them, with their starters and the agent tasks that started them.
func pipelineRuns(ctx context.Context, repo *repo_model.Repository, triggerID int64, runs []*anorak_model.Run) ([]agent.PipelineRun, error) {
	ids, userIDs := make([]int64, 0, len(runs)), make([]int64, 0, len(runs))
	for _, r := range runs {
		ids, userIDs = append(ids, r.ID), append(userIDs, r.TriggerUserID)
	}
	tasks, err := anorak_model.RunAgentTasks(ctx, repo.ID, triggerID, ids)
	if err != nil {
		return nil, err
	}
	users, err := user_model.GetPossibleUserByIDs(ctx, userIDs)
	if err != nil {
		return nil, err
	}
	out := make([]agent.PipelineRun, 0, len(runs))
	for _, r := range runs {
		p := agent.PipelineRun{
			ID: r.ID, Status: string(r.Status), Event: r.Event, Manual: r.Manual, Debug: r.Debug, Draft: r.Draft, Ref: r.Ref, SHA: r.CommitSHA,
			Task: tasks[r.ID], StartedAt: agentTime(r.CreatedUnix), URL: repo.HTMLURL() + "/triggers/runs/" + strconv.FormatInt(r.ID, 10),
		}
		if !r.Debug {
			p.TriggerID = util.Iif(r.Manual, dispatchEvent, r.TriggerEvent) // a manual run's Actions runs see a push
		}
		if r.Status.IsDone() {
			p.FinishedAt = agentTime(r.UpdatedUnix)
		}
		if r.TriggerUserID != 0 {
			p.StartedBy = user_model.NewGhostUser().Name
			if i := slices.IndexFunc(users, func(u *user_model.User) bool { return u.ID == r.TriggerUserID }); i >= 0 {
				p.StartedBy = users[i].Name
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// AgentLeasePipelineRuns lists a pipeline's latest runs, newest first, for the turn's driver.
func AgentLeasePipelineRuns(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, id int64, limit int) (*agent.PipelineRunList, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	return d.runs(ctx, id, limit)
}

func (d *pipelineDriver) runs(ctx context.Context, id int64, limit int) (*agent.PipelineRunList, error) {
	repo := d.repo
	if _, err := d.trigger(ctx, id); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = pipelineRunsLimit
	}
	opts := anorak_model.FindRunsOptions{RepoID: repo.ID, TriggerID: id}
	runs := make([]*anorak_model.Run, 0, min(limit, pipelineRunsMax))
	if err := db.GetEngine(ctx).Where(opts.ToConds()).OrderBy(opts.ToOrders()).Omit("event_payload").Limit(min(limit, pipelineRunsMax)).Find(&runs); err != nil {
		return nil, err
	}
	list, err := pipelineRuns(ctx, repo, id, runs)
	if err != nil {
		return nil, err
	}
	return &agent.PipelineRunList{Runs: list}, nil
}

// AgentLeasePipelineRun reads one of the repo's runs for the turn's driver: its stages and its files' Actions jobs, as
// its page shows them to a code reader, and a failed job's last log lines only to a driver who may read Actions.
func AgentLeasePipelineRun(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen, runID int64) (*agent.PipelineRunDetail, error) {
	d, err := leasePipelineDriver(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	return d.run(ctx, runID)
}

func (d *pipelineDriver) run(ctx context.Context, runID int64) (*agent.PipelineRunDetail, error) {
	repo, perm := d.repo, d.perm
	run, err := d.repoRun(ctx, runID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, errNoSuchRun
	} else if err != nil {
		return nil, err
	}
	list, err := pipelineRuns(ctx, repo, run.TriggerID, []*anorak_model.Run{run})
	if err != nil {
		return nil, err
	}
	stages, err := RunStages(ctx, run)
	if err != nil {
		return nil, err
	}
	out := &agent.PipelineRunDetail{
		PipelineRun: list[0], Pipeline: agent.PipelineName{ID: run.TriggerID, Name: run.TriggerName}, Message: run.Message, File: run.PipelinePath,
		Stages: make([][]agent.PipelineRunFile, 0, len(stages)), Jobs: []agent.PipelineRunJob{},
	}
	if out.File != "" && len(stages) == 1 && len(stages[0]) == 1 && stages[0][0].ActionRun != nil && stages[0][0].ActionRun.ApprovedBy != 0 {
		if _, u, err := user_model.GetPossibleUserByID(ctx, stages[0][0].ActionRun.ApprovedBy); err == nil {
			out.ApprovedBy = u.Name
		}
	}
	jobsByRun, err := latestAttemptJobs(ctx, stages)
	if err != nil {
		return nil, err
	}
	canReadLogs, excerpts := perm.CanRead(unit_model.TypeActions), 0
	for i, files := range stages {
		answered := make([]agent.PipelineRunFile, 0, len(files))
		for _, f := range files {
			answered = append(answered, agent.PipelineRunFile{File: f.Path, Status: f.Status})
			if f.ActionRun == nil {
				continue
			}
			for _, job := range jobsByRun[f.ActionRun.ID] {
				j := agent.PipelineRunJob{
					Stage: i + 1, File: f.Path, Name: job.Name, Status: job.Status.String(),
					StartedAt: agentTime(job.Started), FinishedAt: agentTime(job.Stopped),
				}
				switch {
				case !job.Status.IsFailure():
				case !canReadLogs:
					j.LogHidden = jobLogHidden
				case excerpts >= jobLogExcerpts:
					j.LogNote = "left out: read it on the run's Actions page"
				default:
					excerpts++
					if j.LogExcerpt, j.LogNote, err = jobLogExcerpt(ctx, job.EffectiveTaskID()); err != nil {
						return nil, err
					}
					if j.LogExcerpt != "" {
						j.RunsOn, j.MissingCommands = job.RunsOn, runnerfleet.MissingCommands(j.LogExcerpt)
					}
				}
				out.Jobs = append(out.Jobs, j)
			}
		}
		out.Stages = append(out.Stages, answered)
	}
	return out, nil
}

// latestAttemptJobs reads the latest attempt's jobs of every Actions run of the stages in one query, by run ID, as
// actions_model.GetLatestAttemptJobsByRun reads one run's.
func latestAttemptJobs(ctx context.Context, stages [][]*RunStageFile) (map[int64][]*actions_model.ActionRunJob, error) {
	cond := builder.NewCond()
	for _, files := range stages {
		for _, f := range files {
			if f.ActionRun != nil {
				cond = cond.Or(builder.Eq{"repo_id": f.ActionRun.RepoID, "run_id": f.ActionRun.ID, "run_attempt_id": f.ActionRun.LatestAttemptID})
			}
		}
	}
	byRun := map[int64][]*actions_model.ActionRunJob{}
	if !cond.IsValid() {
		return byRun, nil
	}
	var jobs []*actions_model.ActionRunJob
	if err := db.GetEngine(ctx).Where(cond).OrderBy("id").Find(&jobs); err != nil {
		return nil, err
	}
	for _, j := range jobs {
		byRun[j.RunID] = append(byRun[j.RunID], j)
	}
	return byRun, nil
}

// jobLogExcerpt is the last lines of a task's log, at most jobLogLines and jobLogMax bytes, or why there are none.
func jobLogExcerpt(ctx context.Context, taskID int64) (excerpt, note string, _ error) {
	const unavailable = "not available"
	if taskID == 0 {
		return "", unavailable, nil
	}
	task, err := actions_model.GetTaskByID(ctx, taskID)
	if errors.Is(err, util.ErrNotExist) {
		return "", unavailable, nil
	} else if err != nil {
		return "", "", err
	}
	if task.LogExpired {
		return "", "expired", nil
	}
	from := max(0, task.LogLength-jobLogLines)
	if from >= int64(len(task.LogIndexes)) {
		return "", unavailable, nil
	}
	rows, err := actions.ReadLogs(ctx, task.LogInStorage, task.LogFilename, task.LogIndexes[from], jobLogLines)
	if err != nil || len(rows) == 0 {
		return "", unavailable, nil
	}
	lines, size := make([]string, 0, len(rows)), 0
	for _, row := range slices.Backward(rows) {
		if size+len(row.Content)+1 > jobLogMax {
			if len(lines) == 0 {
				lines = append(lines, cut(row.Content, jobLogMax))
			}
			break
		}
		lines, size = append(lines, row.Content), size+len(row.Content)+1
	}
	slices.Reverse(lines)
	return strings.Join(lines, "\n"), "", nil
}
