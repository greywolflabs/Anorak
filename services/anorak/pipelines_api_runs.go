// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"net/http"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/util"
)

// The REST actions on a run, as the buttons of its Actions run page take them: re-run, cancel and approve.

// canControlRunOverAPI reports whether perm may re-run or cancel run, as the Actions run page's buttons: Actions write,
// and CanControlRun.
func canControlRunOverAPI(perm access_model.Permission, repo *repo_model.Repository, run *anorak_model.Run) bool {
	return perm.CanWrite(unit_model.TypeActions) && CanControlRun(perm, repo, run)
}

// canApproveRunOverAPI reports whether perm may approve an outsider's run, as the Actions run page's Approve.
func canApproveRunOverAPI(perm access_model.Permission, repo *repo_model.Repository) bool {
	return perm.CanWrite(unit_model.TypeActions) && !repo.IsArchived
}

func (d *pipelineDriver) repoRun(ctx context.Context, runID int64) (*anorak_model.Run, error) {
	run, err := anorak_model.GetRunByRepo(ctx, d.repo.ID, runID)
	if errors.Is(err, util.ErrNotExist) {
		return nil, errNoSuchRun
	} else if err != nil {
		return nil, err
	}
	if own, err := OwnRunIn(ctx, d.repo, run, d.ciRepo); err != nil {
		return nil, err
	} else if !own {
		return nil, errNoSuchRun
	}
	return run, nil
}

func (d *pipelineDriver) controllable(run *anorak_model.Run, verb string) error {
	switch {
	case d.repo.IsArchived:
		return agentErr(http.StatusForbidden, "refused", "the repository is archived")
	case !canControlRunOverAPI(d.perm, d.repo, run) && run.Debug:
		return agentErr(http.StatusForbidden, "refused", "%s can't %s run %d: a debug run needs a repository admin with write access to Actions", d.driver.Name, verb, run.ID)
	case !canControlRunOverAPI(d.perm, d.repo, run):
		return agentErr(http.StatusForbidden, "refused", "%s can't %s run %d: that needs write access to the code and to Actions", d.driver.Name, verb, run.ID)
	}
	return nil
}

// rerun starts a new run with run's commits, file and params, as Re-run on its Actions run page does.
func (d *pipelineDriver) rerun(ctx context.Context, run *anorak_model.Run) (*anorak_model.Run, error) {
	if err := d.controllable(run, "re-run"); err != nil {
		return nil, err
	}
	if !run.Status.IsDone() {
		return nil, agentErr(http.StatusConflict, "conflict", "run %d is still running: cancel it or wait for it to end", run.ID)
	}
	if run.CICommitSHA == "" {
		return nil, agentErr(http.StatusConflict, "conflict", "run %d never resolved its CI commit, so there is nothing to re-run: start a new run", run.ID)
	}
	rerun, err := RerunRun(ctx, d.driver, run)
	if errors.Is(err, util.ErrInvalidArgument) {
		return nil, agentErr(http.StatusConflict, "conflict", "run %d is still running: cancel it or wait for it to end", run.ID)
	}
	return rerun, err
}

// APIRerunPipelineRun re-runs the repo's run runID as the token's user.
func APIRerunPipelineRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, runID int64) (*agent.PipelineRunStarted, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	run, err := d.repoRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	rerun, err := d.rerun(ctx, run)
	if err != nil {
		return nil, err
	}
	return pipelineRunStarted(ctx, repo, rerun), nil
}

// APIRerunRun re-runs run, the trigger run of an Actions run the Actions API re-runs, as the token's user.
func APIRerunRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, run *anorak_model.Run) (*anorak_model.Run, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	return d.rerun(ctx, run)
}

// APICancelPipelineRun cancels the repo's run runID as the token's user, as Cancel on its Actions run page does, and
// answers it as read_pipeline_run does then. It refuses only a run that had ended with nothing of it going when asked.
func APICancelPipelineRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, runID int64) (*agent.PipelineRunDetail, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	run, err := d.repoRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if err := d.controllable(run, "cancel"); err != nil {
		return nil, err
	}
	if run.Status.IsDone() {
		if going, err := RunGoing(ctx, run); err != nil {
			return nil, err
		} else if !going {
			return nil, agentErr(http.StatusConflict, "conflict", "nothing left to cancel in run %d: it ended as %s", run.ID, run.Status)
		}
	}
	if err := CancelRun(ctx, doer, run); err != nil {
		return nil, err
	}
	return d.run(ctx, run.ID)
}

// APIApprovePipelineRun approves the repo's run runID as the token's user, when it waits for approval as an outsider's
// run, as Approve on its Actions run page does, and answers it as read_pipeline_run does then. A run approved before
// answers as it is, as the Actions API's approve does.
func APIApprovePipelineRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, perm access_model.Permission, runID int64) (*agent.PipelineRunDetail, error) {
	d, err := apiPipelineDriver(ctx, repo, doer, perm)
	if err != nil {
		return nil, err
	}
	run, err := d.repoRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	switch {
	case repo.IsArchived:
		return nil, agentErr(http.StatusForbidden, "refused", "the repository is archived")
	case !canApproveRunOverAPI(perm, repo):
		return nil, agentErr(http.StatusForbidden, "refused", "%s can't approve run %d: that needs write access to Actions", doer.Name, run.ID)
	}
	waiting, approved, err := runApproval(ctx, run)
	switch {
	case err != nil:
		return nil, err
	case !waiting && approved:
		return d.run(ctx, run.ID)
	case !waiting:
		return nil, agentErr(http.StatusConflict, "conflict", "run %d is not waiting for approval", run.ID)
	case run.Status.IsDone():
		return nil, agentErr(http.StatusConflict, "conflict", "run %d already ended", run.ID)
	}
	if err := ApproveRun(ctx, repo, doer, run); err != nil {
		return nil, err
	}
	return d.run(ctx, run.ID)
}

// runApproval reports whether an Actions run of run waits for approval, and whether one was approved.
func runApproval(ctx context.Context, run *anorak_model.Run) (waiting, approved bool, _ error) {
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return false, false, err
	}
	for _, f := range files {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return false, false, err
		}
		waiting = waiting || actionRun.IsAwaitingApproval()
		approved = approved || actionRun.ApprovedBy != 0
	}
	return waiting, approved, nil
}

// FirstActionRunOf is run's first Actions run, false when it has none.
func FirstActionRunOf(ctx context.Context, run *anorak_model.Run) (*actions_model.ActionRun, bool, error) {
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return nil, false, err
	}
	for _, f := range files {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, false, err
		}
		return actionRun, true, nil
	}
	return nil, false, nil
}
