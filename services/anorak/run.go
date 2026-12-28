// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"gitea.dev/actionslib/pkg/exprparser"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	"gitea.dev/services/convert"
)

// startRun records a run request and starts its pipeline file. Whatever stops it from running is saved on the run as its message.
// It returns nil when the run could not be recorded.
func startRun(ctx context.Context, req *RunRequest) *anorak_model.Run {
	run, err := insertRun(ctx, req)
	if err != nil {
		log.Error("%s record run of trigger %d in %s: %v", logPrefix, req.TriggerID, req.Repo.FullName(), err)
		return nil
	}
	beginRun(ctx, req, run)
	return run
}

// insertRun saves a run request's run, and its history row in the same transaction, so neither is kept without the other.
func insertRun(ctx context.Context, req *RunRequest) (*anorak_model.Run, error) {
	payload, err := eventPayload(ctx, req.Repo, req)
	if err != nil {
		return nil, fmt.Errorf("event payload: %w", err)
	}
	run := &anorak_model.Run{
		OwnerID: req.Repo.OwnerID, TriggerID: req.TriggerID, TriggerName: req.TriggerName, RepoID: req.Repo.ID, CommitSHA: req.CommitSHA,
		CICommitSHA: req.CICommitSHA, Status: anorak_model.RunRunning,
		Stages: req.Stages, Params: req.Params, Title: payload.Title, Ref: req.Ref.String(),
		Event: string(payload.HookEvent), TriggerEvent: payload.TriggerEvent, EventPayload: payload.JSON, Manual: req.Manual, Debug: req.Debug,
		IsForkPullRequest: req.ForkPullRequest, NeedApproval: req.NeedApproval, NoStatus: req.NoStatus, Draft: req.Draft, DraftBranch: req.DraftBranch, UpdateTry: req.UpdateTry,
	}
	if req.CIRepo != nil {
		run.CIRepoID = req.CIRepo.ID
	}
	if req.Cause != nil {
		run.CausedByRunID, run.Depth = req.Cause.ID, req.Cause.Depth+1
	}
	run.PipelinePath = run.PipelineFile()
	if req.Doer != nil {
		run.TriggerUserID = req.Doer.ID
	}
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if req.TriggerVersion != nil {
			version, err := anorak_model.LockTriggerVersion(ctx, req.Repo.ID, req.TriggerID)
			if errors.Is(err, util.ErrNotExist) || err == nil && version != *req.TriggerVersion {
				return ErrTriggerChanged
			} else if err != nil {
				return err
			}
		}
		if err := anorak_model.InsertRun(ctx, run); err != nil || req.History == nil {
			return err
		}
		req.History.RunID = run.ID
		return anorak_model.InsertTriggerHistory(ctx, req.History)
	}); err != nil {
		return nil, err
	}
	return run, nil
}

// beginRun starts a recorded run's pipeline file, or finishes it at once when its request says why it cannot run.
func beginRun(ctx context.Context, req *RunRequest, run *anorak_model.Run) {
	ciName := "<none>"
	if req.CIRepo != nil {
		ciName = req.CIRepo.FullName()
	}
	log.Info("%s event=RunStarted run=%d trigger=%d repo=%s sha=%s ci_repo=%s ci_sha=%s stages=%s",
		logPrefix, run.ID, run.TriggerID, req.Repo.FullName(), run.CommitSHA, ciName, run.CICommitSHA, pipeline.FormatStages(run.Stages))
	if req.LoopGuard != "" { // no status, as a skip string: a required check stays pending rather than pass or fail
		if _, err := anorak_model.FinishRun(ctx, run.ID, anorak_model.RunFailure, req.LoopGuard); err != nil {
			log.Error("%s finish run %d: %v", logPrefix, run.ID, err)
		}
		return
	}
	if _, err := runFile(run.Stages); err != nil || req.Err != nil {
		finishRun(ctx, run.ID, anorak_model.RunFailure, cmp.Or(err, req.Err).Error())
		return
	}
	if req.CancelOlder && !run.Manual && !run.Debug {
		supersedeRuns(ctx, run)
	}
	postRunStatus(ctx, run, commitstatus.CommitStatusPending, util.Iif(run.NeedApproval, "Waiting for approval", "Running"))
	startFile(ctx, run)
}

// ErrMultiFileTrigger is why a trigger or run whose stored line names several files does not run.
var ErrMultiFileTrigger = errors.New("this trigger has more than one file: pick a pipeline file in its Edit form")

// runFile is the one file a run runs.
func runFile(stages [][]string) (string, error) {
	if files := slices.Concat(stages...); len(files) == 1 {
		return files[0], nil
	}
	return "", ErrMultiFileTrigger
}

// insertFileRun is replaced in tests, which have no CI repo to read files from.
var insertFileRun = insertActionRun

// startFile runs the run's file, then checks whether it already finished, since an Actions run that ends at once
// notifies before it is linked to the Anorak run.
func startFile(ctx context.Context, run *anorak_model.Run) {
	path, err := runFile(run.Stages)
	if err == nil {
		err = insertFileRun(ctx, run, path)
	}
	if err != nil {
		log.Warn("%s run %d did not start: %v", logPrefix, run.ID, err)
		finishRun(ctx, run.ID, anorak_model.RunFailure, err.Error())
		return
	}
	if current, err := anorak_model.GetRun(ctx, run.ID); err != nil {
		log.Error("%s run %d after starting: %v", logPrefix, run.ID, err)
	} else if current.Status.IsDone() {
		if err := cancelRunActionRuns(ctx, run, false); err != nil { // a cancel won meanwhile
			log.Error("%s cancel run %d started as it ended: %v", logPrefix, run.ID, err)
		}
		return
	}
	advanceRun(ctx, run.ID)
}

// supersedeRuns cancels the older runs run replaces, for a trigger that cancels older runs.
func supersedeRuns(ctx context.Context, run *anorak_model.Run) {
	older, err := anorak_model.OlderRunsOf(ctx, run)
	if err != nil {
		log.Error("%s older runs of run %d: %v", logPrefix, run.ID, err)
		return
	}
	for _, o := range older {
		if err := cancelRun(ctx, o.ID, fmt.Sprintf("superseded by run #%d", run.ID), false, false); err != nil {
			log.Error("%s cancel run %d for run %d: %v", logPrefix, o.ID, run.ID, err)
		}
	}
}

// insertActionRun reads and checks the run's file, then inserts its Actions run.
func insertActionRun(ctx context.Context, run *anorak_model.Run, path string) error {
	repo, err := repo_model.GetRepositoryByID(ctx, run.RepoID)
	if err != nil {
		return err
	}
	if err := repo.LoadUnits(ctx); err != nil {
		return err
	}
	if unit_model.TypeActions.UnitGlobalDisabled() || !repo.UnitEnabled(ctx, unit_model.TypeActions) {
		return errors.New("Actions is disabled for this repo")
	}
	ciRepo, err := repo_model.GetRepositoryByID(ctx, run.CIRepoID)
	if err != nil {
		return fmt.Errorf("the pipeline repo is gone: %w", err)
	}
	doerID := run.TriggerUserID
	if doerID == 0 {
		doerID = user_model.ActionsUserID
	}
	var approvedBy int64
	if run.RerunApproved {
		approvedBy = run.TriggerUserID // re-running needs code write, so a rerun of an outsider's run is its approval, as in Actions
	}

	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, ciRepo)
	if err != nil {
		return err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, run.CICommitSHA)
	if err != nil {
		return fmt.Errorf("the CI commit %s is gone: %w", run.CICommitSHA, err)
	}
	content, err := commit.GetFileContent(ctx, gitRepo, path, 0)
	if git.IsErrNotExist(err) {
		return fmt.Errorf("%s is not in %s at %s", path, ciRepo.FullName(), run.CICommitSHA[:min(len(run.CICommitSHA), 10)])
	} else if err != nil {
		return err
	}
	p, err := pipeline.ParseFile(path, []byte(content))
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	values := map[string]any{}
	for _, param := range p.Params {
		if v, ok := run.Params[param.Name]; ok {
			values[param.Name] = v
		}
	}
	if err := p.Validate(values); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	workflow, inputs, dispatch := []byte(content), actionInputs(p.Params, values), len(p.Params) > 0 || run.Manual && p.Dispatch
	if p.Called {
		if workflow, err = pipelineCaller(path, run.Event, callInputs(p.Params, inputs)); err != nil {
			return err
		}
		inputs, dispatch = nil, false
	}

	actionRun := &actions_model.ActionRun{
		Title: run.Title, RepoID: run.RepoID, OwnerID: run.OwnerID, WorkflowID: path, TriggerUserID: doerID,
		Ref: run.Ref, CommitSHA: run.CommitSHA, Event: webhook_module.HookEventType(run.Event), EventPayload: run.EventPayload,
		TriggerEvent: run.TriggerEvent, Status: actions_model.StatusWaiting,
		WorkflowRepoID: run.CIRepoID, WorkflowCommitSHA: run.CICommitSHA, IsScopedRun: true,
		IsForkPullRequest: run.IsForkPullRequest, NeedApproval: run.NeedApproval, ApprovedBy: approvedBy,
	}
	if dispatch {
		// Actions only gives a job its inputs.* for a workflow_dispatch run, read from the event payload
		_, doer, err := user_model.GetPossibleUserByID(ctx, doerID)
		if err != nil {
			return err
		}
		actionRun.Event, actionRun.TriggerEvent = dispatchEvent, dispatchEvent
		if actionRun.EventPayload, err = dispatchPayload(ctx, repo, doer, path, run.Ref, inputs); err != nil {
			return err
		}
		if actionRun.EventPayload, err = withEventFields(actionRun.EventPayload, run.EventPayload); err != nil {
			return err
		}
	}
	if prefix := draftConcurrencyPrefix(run); prefix != "" { // its run file isn't in yet while Actions evaluates the groups of the jobs it starts at once
		ctx = context.WithValue(ctx, draftConcurrencyKey{}, prefix)
	}
	if err := actions_service.PrepareRunAndInsert(ctx, workflow, actionRun, inputs); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return anorak_model.InsertRunFile(ctx, &anorak_model.RunFile{RunID: run.ID, File: path, ActionRunID: actionRun.ID})
}

type draftConcurrencyKey struct{}

// draftConcurrencyPrefix is the prefix of a draft run's or an update try's Actions concurrency groups, "" for a real run.
func draftConcurrencyPrefix(run *anorak_model.Run) string {
	switch {
	case run.Draft:
		return fmt.Sprintf("anorak-draft-%d-", run.TriggerUserID)
	case run.UpdateTry:
		return fmt.Sprintf("anorak-try-%d-", run.TriggerUserID)
	}
	return ""
}

// concurrencyPrefix keeps a draft run's or an update try's Actions concurrency groups, its file's and those of the
// files it calls, apart from real runs', so it never cancels one or is cancelled by one.
func concurrencyPrefix(ctx context.Context, actionRun *actions_model.ActionRun) (string, error) {
	if prefix, ok := ctx.Value(draftConcurrencyKey{}).(string); ok {
		return prefix, nil
	}
	if !actionRun.IsScopedRun || actionRun.ID == 0 {
		return "", nil
	}
	run, ok, err := RunOfActionRun(ctx, actionRun)
	if err != nil || !ok {
		return "", err
	}
	return draftConcurrencyPrefix(run), nil
}

const dispatchEvent = "workflow_dispatch"

func dispatchPayload(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, path, ref string, inputs map[string]any) (string, error) {
	eventInputs := make(map[string]any, len(inputs))
	for name, value := range inputs {
		eventInputs[name] = exprparser.CoerceToString(value) // github.event.inputs holds strings
	}
	payload, err := json.Marshal(&api.WorkflowDispatchPayload{
		Workflow: path, Ref: ref, Inputs: eventInputs,
		Repository: convert.ToRepo(ctx, repo, access_model.Permission{AccessMode: perm_model.AccessModeNone}),
		Sender:     convert.ToUserWithAccessMode(ctx, doer, perm_model.AccessModeNone),
	})
	return string(payload), err
}

// actionInputs are a file's inputs as Actions gives them to a dispatched workflow: the value given or else the default, as a string, or a bool for a boolean.
func actionInputs(params []pipeline.Param, values map[string]any) map[string]any {
	inputs := make(map[string]any, len(params))
	for _, p := range params {
		v, ok := values[p.Name]
		if s, isStr := v.(string); ok && isStr && s == "" && p.Type != pipeline.ParamString {
			ok = false
		}
		switch {
		case ok && p.Type == pipeline.ParamBoolean:
			if b, isBool := v.(bool); isBool {
				inputs[p.Name] = b
			} else {
				inputs[p.Name] = util.ParseYamlBool(fmt.Sprint(v))
			}
		case ok:
			inputs[p.Name] = fmt.Sprint(v)
		case p.HasDefault && p.Type == pipeline.ParamBoolean:
			inputs[p.Name] = util.ParseYamlBool(p.Default)
		case p.HasDefault:
			inputs[p.Name] = p.Default
		}
	}
	return inputs
}

// advanceRun ends the run once its file's Actions run has. It is safe to call any number of times and concurrently.
func advanceRun(ctx context.Context, runID int64) {
	run, err := anorak_model.GetRun(ctx, runID)
	if err != nil {
		log.Error("%s advance run %d: %v", logPrefix, runID, err)
		return
	}
	if run.Status.IsDone() {
		return
	}
	if _, err := runFile(run.Stages); err != nil {
		if finishRun(ctx, run.ID, anorak_model.RunFailure, err.Error()) {
			if err := cancelRunActionRuns(ctx, run, false); err != nil {
				log.Error("%s cancel the Actions runs of run %d: %v", logPrefix, run.ID, err)
			}
		}
		return
	}
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		log.Error("%s advance run %d: %v", logPrefix, runID, err)
		return
	}
	if len(files) == 0 {
		return // still being started
	}
	f := files[0]
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
	if errors.Is(err, util.ErrNotExist) {
		finishRun(ctx, run.ID, anorak_model.RunFailure, f.File+": the Actions run was deleted")
		return
	} else if err != nil {
		log.Error("%s advance run %d: %v", logPrefix, runID, err)
		return
	}
	switch {
	case actionRun.Status.IsCancelled():
		finishRun(ctx, run.ID, anorak_model.RunCancelled, f.File+" was cancelled")
	case actionRun.Status.IsFailure():
		finishRun(ctx, run.ID, anorak_model.RunFailure, f.File+" failed")
	case actionRun.Status.IsSuccess() || actionRun.Status.IsSkipped():
		finishRun(ctx, run.ID, anorak_model.RunSuccess, "")
	}
}

// finishRun ends the run and posts its final status. It reports whether this call ended it.
func finishRun(ctx context.Context, id int64, status anorak_model.RunStatus, message string) bool {
	done, err := anorak_model.FinishRun(ctx, id, status, message)
	if err != nil {
		log.Error("%s finish run %d: %v", logPrefix, id, err)
		return false
	} else if !done {
		return false
	}
	log.Info("%s event=RunFinished run=%d status=%s message=%q", logPrefix, id, status, strings.TrimSpace(message))
	run, err := anorak_model.GetRun(ctx, id)
	if err != nil {
		log.Error("%s finish run %d: %v", logPrefix, id, err)
		return true
	}
	state, description := commitstatus.CommitStatusSuccess, "Succeeded"
	if status != anorak_model.RunSuccess {
		state, description = commitstatus.CommitStatusFailure, message // a cancelled run is a failure, since a status has no cancelled state
	}
	postRunStatus(ctx, run, state, description)
	matchFinishedRun(ctx, run)
	beforePipelineEnded(ctx, run)
	return true
}

// RunStageFile is one file of a run's stage, with the Actions run that ran it.
type RunStageFile struct {
	Path      string
	Status    string // an Actions status name, for the status icon
	ActionRun *actions_model.ActionRun
	Duration  time.Duration
}

// RunStages lists each stage's files with the Actions run that ran each one. A file without one is pending
// in the stage being started, blocked in a later stage of a running run, and skipped once the run has ended.
func RunStages(ctx context.Context, run *anorak_model.Run) ([][]*RunStageFile, error) {
	runFiles, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	actionRunIDs := make([]int64, 0, len(runFiles))
	for _, f := range runFiles {
		actionRunIDs = append(actionRunIDs, f.ActionRunID)
	}
	actionRuns := make(map[int64]*actions_model.ActionRun, len(actionRunIDs))
	if err := db.GetEngine(ctx).Where("repo_id = ?", run.RepoID).In("id", actionRunIDs).Find(&actionRuns); err != nil {
		return nil, err
	}

	stages := make([][]*RunStageFile, len(run.Stages))
	for i, paths := range run.Stages {
		for _, path := range paths {
			f := &RunStageFile{Path: path}
			j := slices.IndexFunc(runFiles, func(rf *anorak_model.RunFile) bool { return rf.Stage == i && rf.File == path })
			switch {
			case j >= 0:
				f.Status = actions_model.StatusUnknown.String() // its Actions run was deleted
				if ar := actionRuns[runFiles[j].ActionRunID]; ar != nil {
					f.ActionRun, f.Status, f.Duration = ar, ar.Status.String(), ar.Duration()
				}
			case run.Status.IsDone():
				f.Status = actions_model.StatusSkipped.String()
			case i == run.Stage:
				f.Status = actions_model.StatusPending.String()
			default:
				f.Status = actions_model.StatusBlocked.String()
			}
			stages[i] = append(stages[i], f)
		}
	}
	return stages, nil
}
