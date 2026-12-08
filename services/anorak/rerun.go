// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
)

// RerunRun starts a new run with run's commit, CI commit, file, params and event, which posts the same status.
func RerunRun(ctx context.Context, doer *user_model.User, run *anorak_model.Run) (*anorak_model.Run, error) {
	if run.Draft {
		return nil, util.NewInvalidArgumentErrorf("a draft run isn't re-run: click Try draft again")
	}
	if !run.Status.IsDone() {
		return nil, util.NewInvalidArgumentErrorf("run %d is still running", run.ID)
	}
	rerun := *run
	rerun.ID, rerun.Stage, rerun.Status, rerun.Message, rerun.CreatedUnix, rerun.UpdatedUnix = 0, 0, anorak_model.RunRunning, "", 0, 0
	rerun.TriggerUserID, rerun.RerunOfID = doer.ID, run.ID
	rerun.CausedByRunID, rerun.Depth = 0, 0 // a person started it
	rerun.RerunApproved = run.NeedApproval || run.RerunApproved
	rerun.NeedApproval = false // re-running is an approval, as in Actions
	if err := anorak_model.InsertRun(ctx, &rerun); err != nil {
		return nil, err
	}
	log.Info("%s event=RunStarted run=%d rerun_of=%d trigger=%d sha=%s ci_sha=%s stages=%s",
		logPrefix, rerun.ID, run.ID, rerun.TriggerID, rerun.CommitSHA, rerun.CICommitSHA, pipeline.FormatStages(rerun.Stages))
	postRunStatus(ctx, &rerun, commitstatus.CommitStatusPending, "Running")
	startFile(ctx, &rerun)
	return &rerun, nil
}

// CancelRun ends run as cancelled, then cancels its Actions runs, whose notifications find it ended.
func CancelRun(ctx context.Context, doer *user_model.User, run *anorak_model.Run) error {
	return cancelRun(ctx, run.ID, "cancelled by "+doer.Name, true, false)
}

// ForceCancelRun is CancelRun with Actions' force-cancel, which settles the files' jobs at once, without waiting for
// their runners.
func ForceCancelRun(ctx context.Context, doer *user_model.User, run *anorak_model.Run) error {
	return cancelRun(ctx, run.ID, "cancelled by "+doer.Name, true, true)
}

// RunGoing reports whether any Actions run of run is still going, which a cancel can still stop.
func RunGoing(ctx context.Context, run *anorak_model.Run) (bool, error) {
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return false, err
	}
	for _, f := range files {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return false, err
		}
		if !actionRun.Status.IsDone() {
			return true, nil
		}
	}
	return false, nil
}

// cancelRun ends a running run as cancelled, then cancels its Actions runs, read after it ended, so one that started
// meanwhile is cancelled too. always cancels them also when the run had already ended, which a person's Cancel does for
// an Actions run left going.
func cancelRun(ctx context.Context, id int64, message string, always, force bool) error {
	if !finishRun(ctx, id, anorak_model.RunCancelled, message) && !always {
		return nil
	}
	run, err := anorak_model.GetRun(ctx, id)
	if err != nil {
		return err
	}
	return cancelRunActionRuns(ctx, run, force)
}

func cancelRunActionRuns(ctx context.Context, run *anorak_model.Run, force bool) error {
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return err
	}
	for _, f := range files {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if actionRun.Status.IsDone() {
			continue
		}
		jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, actionRun)
		if err != nil {
			return err
		}
		cancel := actions_service.CancelRun
		if force {
			cancel = actions_service.ForceCancelRun
		}
		if _, err := cancel(ctx, actionRun, jobs); err != nil {
			return err
		}
	}
	return nil
}
