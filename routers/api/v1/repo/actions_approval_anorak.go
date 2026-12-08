// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/context"
)

// jobApproval loads the approval of the path's job, answering 404 when the job has none.
func jobApproval(ctx *context.APIContext) (*actions_model.ActionRun, *anorak_model.NodeApproval, *actions_model.ActionRunJob) {
	run, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("run"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.APIErrorNotFound("workflow run not found")
		return nil, nil, nil
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return nil, nil, nil
	}
	job, err := actions_model.GetRunJobByRunAndID(ctx, run.ID, ctx.PathParamInt64("job_id"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.APIErrorNotFound("workflow job not found")
		return nil, nil, nil
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return nil, nil, nil
	}
	a, err := anorak_service.ApprovalOfJob(ctx, job)
	if err != nil {
		ctx.APIErrorInternal(err)
		return nil, nil, nil
	}
	if a == nil || a.RunID != run.ID || a.JobID != job.ID || a.RepoID != ctx.Repo.Repository.ID {
		ctx.APIErrorNotFound("this job has no approval")
		return nil, nil, nil
	}
	return run, a, job
}

func writeJobApproval(ctx *context.APIContext, status int, a *anorak_model.NodeApproval, job *actions_model.ActionRunJob) {
	v, err := anorak_service.ViewApproval(ctx, a, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := &api.ActionApproval{
		ID: a.ID, RunID: a.RunID, JobID: a.JobID, Node: job.JobID, Status: string(a.Status), Message: a.Message,
		Approvers: v.Approvers, Deadline: a.DeadlineUnix.AsTime().UTC(), CanDecide: v.CanDecide, Why: v.Why,
		DecidedBy: a.DecidedByName, Comment: a.Comment, Reason: a.Reason,
	}
	if out.Approvers == nil {
		out.Approvers = []string{}
	}
	if a.DecidedUnix != 0 {
		at := a.DecidedUnix.AsTime().UTC()
		out.DecidedAt = &at
	}
	ctx.JSON(status, out)
}

// GetActionJobApproval answers the approval of a job that runs a pipeline's approval node.
func GetActionJobApproval(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/actions/runs/{run}/jobs/{job_id}/approval repository getActionJobApproval
	// ---
	// summary: Get the approval of a job that runs an approval node
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: run
	//   in: path
	//   description: id of the run
	//   type: integer
	//   format: int64
	//   required: true
	// - name: job_id
	//   in: path
	//   description: id of the job
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionApproval"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if _, a, job := jobApproval(ctx); a != nil {
		writeJobApproval(ctx, http.StatusOK, a, job)
	}
}

// DecideActionJobApproval approves or rejects a waiting approval as its card on the job's page does. An agent's token
// decides only as its task's groups allow, and never an approval its own task's run waits on.
func DecideActionJobApproval(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/actions/runs/{run}/jobs/{job_id}/approval repository decideActionJobApproval
	// ---
	// summary: Approve or reject a waiting approval node, as one of its approvers
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: run
	//   in: path
	//   description: id of the run
	//   type: integer
	//   format: int64
	//   required: true
	// - name: job_id
	//   in: path
	//   description: id of the job
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/DecideActionApprovalOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionApproval"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt := web.GetForm[*api.DecideActionApprovalOption](ctx)
	run, a, job := jobApproval(ctx)
	if a == nil {
		return
	}
	attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string)
	if err := anorak_service.CheckAgentApprovalDecision(ctx, attemptID, run); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.APIError(ae.Status, ae.Msg)
		} else {
			ctx.APIErrorInternal(err)
		}
		return
	}
	if opt.Decision != "approve" && opt.Decision != "reject" {
		ctx.APIError(http.StatusUnprocessableEntity, "decision must be approve or reject")
		return
	}
	if opt.ApprovalID != 0 && opt.ApprovalID != a.ID {
		ctx.APIError(http.StatusConflict, "the job waits on another approval now: read it again")
		return
	}
	err := anorak_service.DecideApproval(ctx, ctx.Doer, ctx.Repo.Repository, a, opt.Decision == "approve", opt.Comment)
	if e, ok := anorak_service.AsApprovalError(err); ok {
		ctx.APIError(e.Status, e.Message)
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	a, err = anorak_model.GetNodeApprovalByID(ctx, a.ID)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	writeJobApproval(ctx, http.StatusOK, a, job)
}
