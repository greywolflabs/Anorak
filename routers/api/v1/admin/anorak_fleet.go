// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

// GetFleet answers the instance runner fleet's status
func GetFleet(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet admin adminGetFleet
	// ---
	// summary: Get the instance runner fleet's status
	// description: The fleet repository's head against the applied fleet with its pending changes, the applied
	//   templates and their runners with their current jobs, the last apply that isn't applied with its images, and
	//   the machine's capacity, as the Fleet page shows them.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetStatus"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	s, err := anorak_service.FleetStatusOf(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, anorak_service.ToAPIFleetStatus(ctx, s, ctx.Doer))
}

// ApplyFleet applies the fleet repository's head, as Apply on the Fleet page does
func ApplyFleet(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/apply admin adminApplyFleet
	// ---
	// summary: Apply the instance runner fleet at the fleet repository's head
	// description: The commit must still be the head of the fleet repository's default branch. It's checked, gated,
	//   approved and audited as Apply on the Fleet page is; a fleet with image recipes is approved and applied once
	//   its images are built.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/ApplyFleetOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetApplyResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/FleetApplyError"
	form := web.GetForm[*api.ApplyFleetOption](ctx)
	repo, gone, err := anorak_service.FleetRepo(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	} else if repo == nil || gone {
		ctx.APIErrorNotFound("the instance has no fleet repository yet")
		return
	}
	confirmed := 0
	if form.ConfirmLimits {
		confirmed |= anorak_model.FleetNeedsLimits
	}
	if form.ConfirmCapacity {
		confirmed |= anorak_model.FleetNeedsCapacity
	}
	row, err := anorak_service.ApplyFleet(ctx, ctx.Doer, repo.ID, form.Commit, confirmed)
	if errors.Is(err, util.ErrInvalidArgument) {
		res := api.FleetApplyError{Message: err.Error(), AlreadyApplied: errors.Is(err, anorak_service.ErrFleetUpToDate)}
		if needs, ok := errors.AsType[anorak_service.ErrFleetNeedsConfirm](err); ok {
			res.Needs = anorak_service.FleetNeedsNames(needs.Needs)
		}
		ctx.JSON(http.StatusUnprocessableEntity, res)
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, api.FleetApplyResult{ID: row.ID, Commit: row.CommitSHA, How: row.How, State: row.State, Message: row.Message})
}

// DeployFleet deploys runners of one runner template
func DeployFleet(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/deploy admin adminDeployFleet
	// ---
	// summary: Deploy runners of one runner template, as the Add runners form does
	// description: Writes the template and its count in runners/ of the fleet repository as one commit by you on its
	//   default branch, after making the hidden fleet repository (yours, fleet-<hex>) when there is none, and applies that commit.
	//   A default branch that takes no direct commit gets a pull request instead. With check, answers what a deploy
	//   would do and writes nothing.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/FleetDeployOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetDeployResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/error"
	//   "422":
	//     "$ref": "#/responses/FleetDeployResult"
	form := web.GetForm[*api.FleetDeployOption](ctx)
	res, err := anorak_service.DeployFleet(ctx, anorak_service.FleetDeployInputOf(ctx.Doer, form))
	switch {
	case errors.Is(err, runners.ErrNotEnabled):
		ctx.APIErrorNotFound(err.Error())
	case errors.Is(err, anorak_service.ErrFleetDeployStale):
		ctx.APIError(http.StatusConflict, err.Error())
	case errors.Is(err, anorak_service.ErrFleetDeployRefused):
		ctx.JSON(http.StatusUnprocessableEntity, apiFleetDeployResult(res))
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		ctx.APIErrorInternal(err)
	default:
		ctx.JSON(http.StatusOK, apiFleetDeployResult(res))
	}
}

func apiFleetDeployResult(r *anorak_service.FleetDeployResult) *api.FleetDeployResult {
	out := &api.FleetDeployResult{
		Repository: r.Repo, NewRepo: r.NewRepo, Template: r.Template, Count: r.Count, WasCount: r.WasCount, Protected: r.Protected,
		Problems: make([]string, 0, len(r.Problems)), Refusals: r.Refusals, Clashes: make([]api.FleetDeployClash, 0, len(r.Clashes)),
		Needs: r.Needs, Commit: r.Commit, Applied: r.Applied, ApplyError: r.ApplyError, Removed: r.Removed, RemoveErrors: r.RemoveErrors,
	}
	for _, p := range r.Problems {
		where := p.File
		if p.Line > 0 {
			where += ":" + strconv.Itoa(p.Line)
		}
		out.Problems = append(out.Problems, strings.TrimPrefix(strings.TrimSpace(where+" "+p.Field)+": "+p.Message, ": "))
	}
	for _, c := range r.Clashes {
		out.Clashes = append(out.Clashes, api.FleetDeployClash{ID: c.ID, Name: c.Name, Labels: c.Labels, Busy: c.Busy, Removable: c.Removable, Problem: c.Problem})
	}
	if r.Capacity != nil {
		out.Capacity = &api.FleetCapacity{CPUs: r.Capacity.CPUs, Memory: r.Capacity.Memory, PeakCPUs: r.Capacity.PeakCPUs, PeakMemory: r.Capacity.PeakMemory, LimitsEnforced: r.Capacity.Limits}
	}
	if r.Pull != nil {
		out.PullURL = r.Pull.URL
	}
	return out
}

// ListFleetTrials lists the runner template trials
func ListFleetTrials(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/trials admin adminListFleetTrials
	// ---
	// summary: List the runner template trials
	// description: The active trials, then the last 10 that ended, newest first.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetTrialList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	trials, err := anorak_model.ListFleetTrials(ctx)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.FleetTrial, 0, len(trials))
	for _, t := range trials {
		at, err := anorak_service.ToAPIFleetTrial(ctx, t, ctx.Doer)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		out = append(out, at)
	}
	ctx.JSON(http.StatusOK, out)
}

// ListFleetTrialJobs lists the jobs a runner template on a branch could try
func ListFleetTrialJobs(ctx *context.APIContext) {
	// swagger:operation GET /admin/actions/fleet/trials/jobs admin adminListFleetTrialJobs
	// ---
	// summary: List the jobs a runner template trial could take
	// description: Jobs from every repository whose runs-on labels are all the template's, newest first, at most 50,
	//   waiting jobs first, then jobs that finished in the last 7 days in finished runs, which a trial re-runs. The
	//   commit is the branch head they were read at, which starting a trial needs.
	// produces:
	// - application/json
	// parameters:
	// - name: branch
	//   in: query
	//   description: a branch of the fleet repository
	//   type: string
	//   required: true
	// - name: template
	//   in: query
	//   description: a runner template on that branch
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetTrialJobs"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	branch, template := ctx.FormString("branch"), ctx.FormString("template")
	head, labels, jobs, err := anorak_service.FleetTrialJobs(ctx, branch, "", template)
	if trialAPIError(ctx, err) {
		return
	}
	ctx.JSON(http.StatusOK, anorak_service.ToAPIFleetTrialJobs(ctx, branch, head, template, labels, jobs))
}

// StartFleetTrial starts a runner template trial
func StartFleetTrial(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/trials admin adminStartFleetTrial
	// ---
	// summary: Start a runner template trial on one job
	// description: The template is built at the branch head, which must still be the commit given, into an image only
	//   the trial's runner gets. That runner takes the job only, with no secrets and read-only access to the job's
	//   repository, and is removed after the job or an hour. At most 4 trials run at once.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/StartFleetTrialOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/FleetTrial"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	form := web.GetForm[*api.StartFleetTrialOption](ctx)
	t, err := anorak_service.StartFleetTrial(ctx, ctx.Doer, anorak_service.FleetTrialStart{
		Branch: form.Branch, Commit: form.Commit, Template: form.Template, JobID: form.JobID,
	})
	if trialAPIError(ctx, err) {
		return
	}
	writeFleetTrial(ctx, http.StatusCreated, t)
}

// StopFleetTrial stops a runner template trial
func StopFleetTrial(ctx *context.APIContext) {
	// swagger:operation POST /admin/actions/fleet/trials/{trial_id}/stop admin adminStopFleetTrial
	// ---
	// summary: Stop a runner template trial
	// description: Its job is cancelled and its runner removed.
	// produces:
	// - application/json
	// parameters:
	// - name: trial_id
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/FleetTrial"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	t, err := anorak_service.StopFleetTrial(ctx, ctx.Doer, ctx.PathParamInt64("trial_id"))
	if trialAPIError(ctx, err) {
		return
	}
	writeFleetTrial(ctx, http.StatusOK, t)
}

func trialAPIError(ctx *context.APIContext, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, util.ErrNotExist):
		ctx.APIErrorNotFound(err.Error())
	case errors.Is(err, util.ErrPermissionDenied):
		ctx.APIError(http.StatusForbidden, err.Error())
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
	default:
		ctx.APIErrorInternal(err)
	}
	return true
}

func writeFleetTrial(ctx *context.APIContext, status int, t *anorak_model.FleetTrial) {
	out, err := anorak_service.ToAPIFleetTrial(ctx, t, ctx.Doer)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(status, out)
}
