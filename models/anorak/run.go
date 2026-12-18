// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strings"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"

	"xorm.io/builder"
)

type RunStatus string

const (
	RunRunning   RunStatus = "running"
	RunSuccess   RunStatus = "success"
	RunFailure   RunStatus = "failure"
	RunCancelled RunStatus = "cancelled"
)

func (s RunStatus) IsDone() bool {
	return s != RunRunning
}

// Run is one execution of a trigger's stages for one event. It keeps a copy of everything the later stages need,
// so editing or deleting the trigger does not change a run that is under way.
type Run struct {
	ID                int64              `xorm:"pk autoincr"`
	OwnerID           int64              `xorm:"INDEX NOT NULL"`
	TriggerID         int64              `xorm:"INDEX NOT NULL"`
	TriggerName       string             `xorm:"NOT NULL DEFAULT ''"` // names the commit status, and stays when the trigger is renamed or deleted
	RepoID            int64              `xorm:"INDEX NOT NULL"`
	CommitSHA         string             `xorm:"VARCHAR(64) NOT NULL"`
	CIRepoID          int64              `xorm:"INDEX(ci_pipeline) NOT NULL"`
	CICommitSHA       string             `xorm:"VARCHAR(64) NOT NULL"`
	Stage             int                `xorm:"NOT NULL DEFAULT 0"` // index into Stages that an older stage-line run reached; 0 since
	Status            RunStatus          `xorm:"VARCHAR(16) INDEX NOT NULL"`
	Message           string             `xorm:"TEXT"` // why it did not succeed
	Stages            [][]string         `xorm:"JSON TEXT"`
	Params            map[string]any     `xorm:"JSON TEXT"`
	Title             string             `xorm:"NOT NULL DEFAULT ''"`
	Ref               string             `xorm:"NOT NULL DEFAULT ''"`
	Event             string             `xorm:"NOT NULL DEFAULT ''"` // the webhook event type of the Actions runs
	TriggerEvent      string             `xorm:"NOT NULL DEFAULT ''"` // the Actions trigger name, like push
	EventPayload      string             `xorm:"LONGTEXT"`
	TriggerUserID     int64              `xorm:"NOT NULL DEFAULT 0"`
	Manual            bool               `xorm:"NOT NULL DEFAULT false"`                 // started from the Run form, so files that declare workflow_dispatch are dispatched
	Debug             bool               `xorm:"NOT NULL DEFAULT false"`                 // posts its own status, so it never overrides or satisfies the trigger's
	IsForkPullRequest bool               `xorm:"NOT NULL DEFAULT false"`                 // from a fork or AGit, so its Actions runs get no secrets and a read-only token
	NeedApproval      bool               `xorm:"NOT NULL DEFAULT false"`                 // its Actions run waits for approval
	RerunApproved     bool               `xorm:"NOT NULL DEFAULT false"`                 // a rerun of an outsider's run, directly or through other reruns: its rerunner is its approver
	RerunOfID         int64              `xorm:"NOT NULL DEFAULT 0"`                     // the run this one re-runs
	CausedByRunID     int64              `xorm:"NOT NULL DEFAULT 0"`                     // the run whose tool node's write caused its event (loop guard)
	Depth             int                `xorm:"NOT NULL DEFAULT 0"`                     // how many such writes in a row led to it, 0 for an event no node caused
	PipelinePath      string             `xorm:"INDEX(ci_pipeline) NOT NULL DEFAULT ''"` // the pipeline file it ran, when its line was that one file (PipelineFile), for the CI repo's Pipelines tab
	NoStatus          bool               `xorm:"NOT NULL DEFAULT false"`                 // its event has no commit of its own, so it posts no commit status
	Draft             bool               `xorm:"NOT NULL DEFAULT false"`                 // Try draft: a person's saved draft run once, as them; also Debug and NoStatus, with no trigger
	DraftBranch       string             `xorm:"NOT NULL DEFAULT ''"`                    // the draft it tried: the person's own or their agent task's
	UpdateTry         bool               `xorm:"NOT NULL DEFAULT false"`                 // Try it first: a pinned use's offered version once, as its admin; also Debug and NoStatus
	CreatedUnix       timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix       timeutil.TimeStamp `xorm:"updated"`
}

func (*Run) TableName() string {
	return "branci_run"
}

// RunFile is a run's CI file, and the Actions run that executes it. Stage is set only by older stage-line runs.
type RunFile struct {
	ID          int64  `xorm:"pk autoincr"`
	RunID       int64  `xorm:"INDEX NOT NULL"`
	Stage       int    `xorm:"NOT NULL"`
	File        string `xorm:"NOT NULL"`
	ActionRunID int64  `xorm:"INDEX NOT NULL"`
}

func (*RunFile) TableName() string {
	return "branci_run_file"
}

func init() {
	db.RegisterModel(new(Run))
	db.RegisterModel(new(RunFile))
}

func InsertRun(ctx context.Context, r *Run) error {
	return db.Insert(ctx, r)
}

func GetRun(ctx context.Context, id int64) (*Run, error) {
	r := &Run{}
	has, err := db.GetEngine(ctx).ID(id).Get(r)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return r, nil
}

func ListRunningRuns(ctx context.Context) ([]*Run, error) {
	runs := make([]*Run, 0, 8)
	return runs, db.GetEngine(ctx).Where("status = ?", RunRunning).Asc("id").Find(&runs)
}

// HasRunningScheduledRun reports whether a scheduled run of the trigger is still running, on any ref or commit.
func HasRunningScheduledRun(ctx context.Context, triggerID int64) (bool, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"status": RunRunning, "trigger_id": triggerID, "trigger_event": "schedule"}).Exist(&Run{})
}

// OlderRunsOf are the automatic runs of run's trigger still running for its ref and Actions event, inserted before it,
// on other commits, which a trigger that cancels older runs ends when run starts.
func OlderRunsOf(ctx context.Context, run *Run) ([]*Run, error) {
	runs := make([]*Run, 0, 2)
	return runs, db.GetEngine(ctx).Where(builder.Eq{
		"status": RunRunning, "trigger_id": run.TriggerID, "ref": run.Ref, "trigger_event": run.TriggerEvent, "manual": false, "debug": false,
	}.And(builder.Lt{"id": run.ID}, builder.Neq{"commit_sha": run.CommitSHA})).Asc("id").Find(&runs)
}

// DraftRunCIRepoIDs are the CI repos of the draft runs of draft, each once.
func DraftRunCIRepoIDs(ctx context.Context, draft string) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(Run)).Where(builder.Eq{"draft": true, "draft_branch": draft}).Distinct("ci_repo_id").Find(&ids)
}

// OlderDraftRunsOf are the draft runs of run's person, draft and pipeline still running, inserted before it, which a new
// try replaces.
func OlderDraftRunsOf(ctx context.Context, run *Run) ([]*Run, error) {
	runs := make([]*Run, 0, 1)
	return runs, db.GetEngine(ctx).Where(builder.Eq{
		"status": RunRunning, "draft": true, "trigger_user_id": run.TriggerUserID, "ci_repo_id": run.CIRepoID, "pipeline_path": run.PipelinePath, "draft_branch": run.DraftBranch,
	}.And(builder.Lt{"id": run.ID})).Asc("id").Find(&runs)
}

// DraftRunsOf are a person's draft runs of one pipeline file from one draft, newest first, a page of limit from start;
// codeRepoID narrows them to one code repo when not 0.
func DraftRunsOf(ctx context.Context, userID, ciRepoID, codeRepoID int64, file, branch string, start, limit int) ([]*Run, error) {
	cond := builder.Eq{"draft": true, "trigger_user_id": userID, "ci_repo_id": ciRepoID, "pipeline_path": file, "draft_branch": branch}
	if codeRepoID != 0 {
		cond["repo_id"] = codeRepoID
	}
	runs := make([]*Run, 0, limit)
	return runs, db.GetEngine(ctx).Where(cond).Desc("id").Limit(limit, start).Find(&runs)
}

// OlderUpdateTriesOf are the person's update tries of run's use still running, inserted before it, which a new try
// replaces.
func OlderUpdateTriesOf(ctx context.Context, run *Run) ([]*Run, error) {
	runs := make([]*Run, 0, 1)
	return runs, db.GetEngine(ctx).Where(builder.Eq{
		"status": RunRunning, "update_try": true, "trigger_user_id": run.TriggerUserID, "trigger_id": run.TriggerID,
	}.And(builder.Lt{"id": run.ID})).Asc("id").Find(&runs)
}

// LatestUpdateTry is the person's newest update try of a use at a pipeline commit, nil for none.
func LatestUpdateTry(ctx context.Context, triggerID, userID int64, ciCommit string) (*Run, error) {
	r := &Run{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"update_try": true, "trigger_id": triggerID, "trigger_user_id": userID, "ci_commit_sha": ciCommit}).Desc("id").Get(r)
	if err != nil || !has {
		return nil, err
	}
	return r, nil
}

// FinishRun ends a running run. Of several callers, only one gets true.
func FinishRun(ctx context.Context, id int64, status RunStatus, message string) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND status = ?", id, RunRunning).Cols("status", "message").Update(&Run{Status: status, Message: message})
	return n > 0, err
}

func InsertRunFile(ctx context.Context, f *RunFile) error {
	return db.Insert(ctx, f)
}

// GetRunFileByActionRun returns util.ErrNotExist for an Actions run Anorak did not start.
func GetRunFileByActionRun(ctx context.Context, actionRunID int64) (*RunFile, error) {
	f := &RunFile{}
	has, err := db.GetEngine(ctx).Where("action_run_id = ?", actionRunID).Get(f)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return f, nil
}

// GetRunByRepo returns util.ErrNotExist when the run is not one of repoID's.
func GetRunByRepo(ctx context.Context, repoID, id int64) (*Run, error) {
	r := &Run{}
	has, err := db.GetEngine(ctx).Where("id = ? AND repo_id = ?", id, repoID).Get(r)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return r, nil
}

// FindRunsOptions filter a repo's runs, newest first. Ref is a full ref, or a branch or tag name.
type FindRunsOptions struct {
	db.ListOptions
	RepoID    int64
	TriggerID int64
	Status    RunStatus
	Ref       string
}

func (opts FindRunsOptions) ToConds() builder.Cond {
	cond := builder.NewCond().And(builder.Eq{"repo_id": opts.RepoID})
	if opts.TriggerID > 0 {
		cond = cond.And(builder.Eq{"trigger_id": opts.TriggerID})
	}
	if opts.Status != "" {
		cond = cond.And(builder.Eq{"status": opts.Status})
	}
	if strings.HasPrefix(opts.Ref, "refs/") {
		cond = cond.And(builder.Eq{"ref": opts.Ref})
	} else if opts.Ref != "" {
		cond = cond.And(builder.In("ref", "refs/heads/"+opts.Ref, "refs/tags/"+opts.Ref))
	}
	return cond
}

func (opts FindRunsOptions) ToOrders() string {
	return "id DESC"
}

// LatestRuns returns the newest run of each trigger of repoID, by trigger ID.
func LatestRuns(ctx context.Context, repoID int64) (map[int64]*Run, error) {
	return latestRuns(ctx, builder.Eq{"repo_id": repoID})
}

// LatestShownRuns is LatestRuns without debug runs, which no list or graph draws as a trigger's last run.
func LatestShownRuns(ctx context.Context, repoID int64) (map[int64]*Run, error) {
	return latestRuns(ctx, builder.Eq{"repo_id": repoID, "debug": false})
}

func latestRuns(ctx context.Context, cond builder.Cond) (map[int64]*Run, error) {
	runs := make([]*Run, 0, 8)
	latest := builder.Select("MAX(id)").From("branci_run").Where(cond).GroupBy("trigger_id")
	if err := db.GetEngine(ctx).Where(builder.In("id", latest)).Cols("id", "trigger_id", "status").Find(&runs); err != nil {
		return nil, err
	}
	byTrigger := make(map[int64]*Run, len(runs))
	for _, r := range runs {
		byTrigger[r.TriggerID] = r
	}
	return byTrigger, nil
}

// GetLatestRunFileByActionRun is the newest run's file for an Actions run. A re-run from a failed stage shares the earlier
// stages' Actions runs, so one Actions run can belong to several runs.
func GetLatestRunFileByActionRun(ctx context.Context, actionRunID int64) (*RunFile, error) {
	f := &RunFile{}
	has, err := db.GetEngine(ctx).Where("action_run_id = ?", actionRunID).Desc("run_id").Get(f)
	if err != nil {
		return nil, err
	} else if !has {
		return nil, util.ErrNotExist
	}
	return f, nil
}

// ListRunFiles lists a run's files with their Actions runs, in the order they started: one for a run since stage
// lines went, every stage's for an older run.
func ListRunFiles(ctx context.Context, runID int64) ([]*RunFile, error) {
	files := make([]*RunFile, 0, 1)
	return files, db.GetEngine(ctx).Where("run_id = ?", runID).Asc("id").Find(&files)
}

// TaskRuns are repoID's newest runs on one of refs or started by hand by its agent task taskIndex.
func TaskRuns(ctx context.Context, repoID, taskIndex int64, refs []string, limit int) ([]*Run, error) {
	byTask := builder.Select("run_id").From("anorak_trigger_history").
		Where(builder.Eq{"repo_id": repoID, "agent_task": taskIndex, "action": TriggerHistoryRun})
	belongs := builder.In("id", byTask)
	if len(refs) > 0 {
		belongs = belongs.Or(builder.In("ref", refs))
	}
	runs := make([]*Run, 0, limit)
	return runs, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(belongs)).
		Cols("id", "trigger_name", "status", "ref", "created_unix").Desc("id").Limit(limit).Find(&runs)
}
