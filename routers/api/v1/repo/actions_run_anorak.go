// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// handleAnorakRerun re-runs the whole trigger run of a trigger run's Actions run, as its Actions run page does, and
// reports whether it handled the request. A trigger run re-runs only as a whole, so a job's or the failed jobs' re-run
// is refused.
func handleAnorakRerun(ctx *context.APIContext, actionRun *actions_model.ActionRun, whole bool) bool {
	run, ok, err := anorak_service.RunOfActionRun(ctx, actionRun)
	if err != nil {
		ctx.APIErrorInternal(err)
		return true
	} else if !ok {
		return false
	}
	if !whole {
		ctx.APIError(http.StatusConflict, fmt.Sprintf("a trigger run re-runs only as a whole: POST %s/pipelines/runs/%d/rerun", ctx.Repo.Repository.APIURL(ctx), run.ID))
		return true
	}
	rerun, err := anorak_service.APIRerunRun(ctx, ctx.Repo.Repository, ctx.Doer, ctx.Repo.Permission, run)
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
		ctx.APIError(ae.Status, ae.Msg)
		return true
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return true
	}
	// the re-run exists from here on, so it answers success even when it ended before starting an Actions run
	ctx.Resp.Header().Set("Location", fmt.Sprintf("%s/pipelines/runs/%d", ctx.Repo.Repository.APIURL(ctx), rerun.ID))
	answer, started, err := anorak_service.FirstActionRunOf(ctx, rerun)
	if err != nil || !started {
		answer = actionRun
	}
	answer.Repo = ctx.Repo.Repository
	converted, err := convert.ToActionWorkflowRun(ctx, answer, nil, false)
	if err != nil {
		log.Error("ToActionWorkflowRun(%d) after re-running trigger run %d as %d: %v", answer.ID, run.ID, rerun.ID, err)
		ctx.Status(http.StatusCreated) // a retry would start another run
		return true
	}
	ctx.JSON(http.StatusCreated, converted)
	return true
}

// handleAnorakCancel cancels the trigger run of a trigger run's Actions run, and reports whether it handled the request.
func handleAnorakCancel(ctx *context.APIContext, actionRun *actions_model.ActionRun, force bool) bool {
	run, ok, err := anorak_service.RunOfActionRun(ctx, actionRun)
	if err != nil {
		ctx.APIErrorInternal(err)
		return true
	} else if !ok {
		return false
	}
	if !anorak_service.CanControlRun(ctx.Repo.Permission, ctx.Repo.Repository, run) {
		ctx.APIError(http.StatusForbidden, "cancelling a trigger run needs write access to the code (repository admin for a debug run)")
		return true
	}
	going, err := anorak_service.RunGoing(ctx, run)
	if err != nil {
		ctx.APIErrorInternal(err)
		return true
	} else if !going {
		ctx.APIError(http.StatusConflict, "nothing left to cancel in this trigger run")
		return true
	}
	cancel := anorak_service.CancelRun
	if force {
		cancel = anorak_service.ForceCancelRun
	}
	if err := cancel(ctx, ctx.Doer, run); err != nil {
		ctx.APIErrorInternal(err)
		return true
	}
	respondAnorakActionRun(ctx, actionRun.ID)
	return true
}

// handleAnorakApprove approves a trigger run's Actions run, which also sets its status pending, and reports whether it
// handled the request.
func handleAnorakApprove(ctx *context.APIContext, actionRun *actions_model.ActionRun) bool {
	run, ok, err := anorak_service.RunOfActionRun(ctx, actionRun)
	if err != nil {
		ctx.APIErrorInternal(err)
		return true
	} else if !ok {
		return false
	}
	switch {
	case !actionRun.IsAwaitingApproval() && actionRun.ApprovedBy == 0:
		ctx.APIError(http.StatusConflict, "run is not waiting for approval")
		return true
	case ctx.Repo.Repository.IsArchived:
		ctx.APIError(http.StatusForbidden, "the repository is archived")
		return true
	case run.Status.IsDone() && actionRun.ApprovedBy != 0:
		respondRepoActionWorkflowRun(ctx, actionRun) // approved before the trigger run ended
		return true
	case run.Status.IsDone():
		ctx.APIError(http.StatusConflict, "trigger run already ended")
		return true
	}
	if err := anorak_service.ApproveRun(ctx, ctx.Repo.Repository, ctx.Doer, run); err != nil {
		ctx.APIErrorInternal(err)
		return true
	}
	respondAnorakActionRun(ctx, actionRun.ID)
	return true
}

func respondAnorakActionRun(ctx *context.APIContext, id int64) {
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, id)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	respondRepoActionWorkflowRun(ctx, actionRun)
}
