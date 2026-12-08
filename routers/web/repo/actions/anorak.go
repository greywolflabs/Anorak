// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package actions

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	auth_service "gitea.dev/services/auth"
	context_module "gitea.dev/services/context"
)

// anorakRunOf is the trigger run an Actions run belongs to, nil for any other Actions run.
func anorakRunOf(ctx *context_module.Context, actionRun *actions_model.ActionRun) *anorak_model.Run {
	run, _, err := anorak_service.RunOfActionRun(ctx, actionRun)
	if err != nil {
		ctx.ServerError("RunOfActionRun", err)
	}
	return run
}

// setAnorakRunButtons makes the buttons of a trigger run's Actions run act on the whole trigger run, and reports whether
// it is one. Cancel shows only while this Actions run is going, since the page stops refreshing once it is done.
func setAnorakRunButtons(ctx *context_module.Context, resp *ViewResponse, actionRun *actions_model.ActionRun, isLatestAttempt bool) bool {
	run := anorakRunOf(ctx, actionRun)
	if run == nil {
		return false
	}
	canControl := anorak_service.CanControlRun(ctx.Repo.Permission, ctx.Repo.Repository, run)
	state := &resp.State.Run
	state.CanCancel = state.CanCancel && canControl
	state.CanApprove = state.CanApprove && !ctx.Repo.Repository.IsArchived && !run.Status.IsDone() // an ended run approves nothing
	state.CanRerun = isLatestAttempt && state.Done && ctx.Repo.Permission.CanWrite(unit.TypeActions) && canControl &&
		run.Status.IsDone() && run.CICommitSHA != "" && !run.Draft
	state.CanRerunFailed = false
	return true
}

// handleAnorakRerun starts a new trigger run for a trigger run's Actions run, and reports whether it handled the request.
// A trigger run re-runs only as a whole, so failedOnly is refused.
func handleAnorakRerun(ctx *context_module.Context, actionRun *actions_model.ActionRun, failedOnly bool) bool {
	run := anorakRunOf(ctx, actionRun)
	if ctx.Written() || run == nil {
		return ctx.Written()
	}
	if ctx.PathParam("job") != "" || failedOnly {
		ctx.JSONError(ctx.Tr("actions.runs.anorak_rerun_whole_run"))
		return true
	}
	if !anorak_service.CanControlRun(ctx.Repo.Permission, ctx.Repo.Repository, run) {
		ctx.NotFound(nil)
		return true
	}
	rerun, err := anorak_service.RerunRun(ctx, ctx.Doer, run)
	if errors.Is(err, util.ErrInvalidArgument) {
		ctx.JSONError(err.Error())
		return true
	} else if err != nil {
		ctx.ServerError("RerunRun", err)
		return true
	}
	link, ok, err := anorak_service.RunActionLink(ctx, ctx.Repo.Repository, rerun)
	if err != nil {
		ctx.ServerError("RunActionLink", err)
		return true
	} else if !ok {
		link = anorak_service.RunLink(ctx.Repo.Repository, rerun.ID)
	}
	ctx.JSONRedirect(link)
	return true
}

// handleAnorakCancel cancels the whole trigger run of a trigger run's Actions run, and reports whether it handled the request.
func handleAnorakCancel(ctx *context_module.Context, actionRun *actions_model.ActionRun) bool {
	run := anorakRunOf(ctx, actionRun)
	if ctx.Written() || run == nil {
		return ctx.Written()
	}
	if !anorak_service.CanControlRun(ctx.Repo.Permission, ctx.Repo.Repository, run) {
		ctx.NotFound(nil)
		return true
	}
	if err := anorak_service.CancelRun(ctx, ctx.Doer, run); err != nil {
		ctx.ServerError("CancelRun", err)
		return true
	}
	ctx.JSONOK()
	return true
}

// handleAnorakApprove approves a trigger run's Actions run, which also posts its pending status,
// and reports whether it handled the request.
func handleAnorakApprove(ctx *context_module.Context, actionRun *actions_model.ActionRun) bool {
	run := anorakRunOf(ctx, actionRun)
	if ctx.Written() || run == nil {
		return ctx.Written()
	}
	if ctx.Repo.Repository.IsArchived {
		ctx.NotFound(nil)
		return true
	}
	if err := anorak_service.ApproveRun(ctx, ctx.Repo.Repository, ctx.Doer, run); err != nil {
		ctx.ServerError("ApproveRun", err)
		return true
	}
	ctx.JSONOK()
	return true
}

// ViewApproval is an approval node's card on its job's page.
type ViewApproval struct {
	Status    string   `json:"status"` // waiting, approved, rejected, timed_out, cancelled or unapprovable
	Message   string   `json:"message"`
	Approvers []string `json:"approvers"`
	Deadline  int64    `json:"deadline"` // unix seconds
	CanDecide bool     `json:"canDecide"`
	Why       string   `json:"why,omitempty"` // why the viewer can't decide
	DecidedBy string   `json:"decidedBy,omitempty"`
	DecidedAt int64    `json:"decidedAt,omitempty"`
	Comment   string   `json:"comment,omitempty"`
	Reason    string   `json:"reason,omitempty"` // why no one could approve
	Link      string   `json:"link"`             // where a decision posts
	DraftNote string   `json:"draftNote,omitempty"`
}

// fillAnorakApproval puts the approval card on the page of an approval node's job.
func fillAnorakApproval(ctx *context_module.Context, resp *ViewResponse, run *actions_model.ActionRun, current *actions_model.ActionRunJob) {
	a, err := anorak_service.ApprovalOfJob(ctx, current)
	if err != nil {
		ctx.ServerError("ApprovalOfJob", err)
		return
	}
	if a == nil || a.RunID != run.ID {
		return
	}
	v, err := anorak_service.ViewApproval(ctx, a, ctx.Repo.Repository, ctx.Doer)
	if err != nil {
		ctx.ServerError("ViewApproval", err)
		return
	}
	resp.State.CurrentJob.Approval = &ViewApproval{
		Status: string(a.Status), Message: a.Message, Approvers: v.Approvers, Deadline: int64(a.DeadlineUnix),
		CanDecide: v.CanDecide && isPersonRequest(ctx), Why: v.Why, DecidedBy: a.DecidedByName, DecidedAt: int64(a.DecidedUnix),
		Comment: a.Comment, Reason: a.Reason, Link: fmt.Sprintf("%s/jobs/%d/approval", run.Link(), current.ID),
	}
	if v.DraftOf != "" {
		resp.State.CurrentJob.Approval.DraftNote = ctx.Locale.TrString("actions.runs.anorak_approval_draft_run", v.DraftOf)
	}
	if a.Status == anorak_model.ApprovalWaiting {
		resp.State.CurrentJob.Detail = ctx.Locale.TrString("actions.runs.anorak_approval_waiting")
	}
}

// isPersonRequest reports whether a signed-in person at a browser made the request, never a token: tokens decide
// through the API's route, where an agent's token meets its task's groups.
func isPersonRequest(ctx *context_module.Context) bool {
	method, _ := ctx.Data["AuthedMethod"].(string)
	return ctx.IsSigned && !ctx.IsBasicAuth && slices.Contains([]string{(&auth_service.Session{}).Name(), auth_service.ReverseProxyMethodName, (&auth_service.SSPI{}).Name()}, method)
}

// DecideApproval approves or rejects the waiting approval of a pipeline's approval node, from its card. A form from the
// node page sends redirect_to and gets a flash; the run page gets JSON.
func DecideApproval(ctx *context_module.Context) {
	fail := func(msg string) {
		if to := ctx.FormString("redirect_to"); to != "" {
			ctx.Flash.Error(msg)
			ctx.RedirectToCurrentSite(to)
			return
		}
		ctx.JSONError(msg)
	}
	if !isPersonRequest(ctx) {
		fail(ctx.Locale.TrString("actions.runs.anorak_approval_browser_only"))
		return
	}
	run := getCurrentRunByPathParam(ctx)
	if ctx.Written() {
		return
	}
	job, err := actions_model.GetRunJobByRunAndID(ctx, run.ID, ctx.PathParamInt64("job"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetRunJobByRunAndID", err)
		return
	}
	a, err := anorak_service.ApprovalOfJob(ctx, job)
	if err != nil {
		ctx.ServerError("ApprovalOfJob", err)
		return
	}
	if a == nil || a.RunID != run.ID || a.JobID != job.ID || a.RepoID != ctx.Repo.Repository.ID {
		ctx.NotFound(nil)
		return
	}
	decision := ctx.FormString("decision")
	if decision != "approve" && decision != "reject" {
		fail(ctx.Locale.TrString("actions.runs.anorak_approval_bad_decision"))
		return
	}
	err = anorak_service.DecideApproval(ctx, ctx.Doer, ctx.Repo.Repository, a, decision == "approve", ctx.FormString("comment"))
	if e, ok := anorak_service.AsApprovalError(err); ok {
		fail(e.Message)
		return
	} else if err != nil {
		ctx.ServerError("DecideApproval", err)
		return
	}
	if to := ctx.FormString("redirect_to"); to != "" {
		ctx.RedirectToCurrentSite(to)
		return
	}
	ctx.JSONOK()
}

// fleetWaitingReason says why a waiting job waits when the only runners matching its labels are fleet runners whose
// template refuses it or long-lived runner containers that refuse its options. It names no repository but the job's own, as anyone who reads that one sees it.
func fleetWaitingReason(ctx *context_module.Context, job *actions_model.ActionRunJob, runners []*actions_model.ActionRunner, slots map[int64]*anorak_model.FleetSlot) string {
	template, policy, why, options, ok := anorak_model.FleetRefusalFor(job, runners, slots)
	if !ok {
		return ""
	}
	switch why {
	case anorak_model.FleetRefusesOptions:
		return ctx.Locale.TrString("actions.runs.fleet_refuses_options", options)
	case anorak_model.FleetRefusesRepo:
		return ctx.Locale.TrString("actions.runs.fleet_refuses_repo", template)
	case anorak_model.FleetRefusesFork:
		return ctx.Locale.TrString("actions.runs.fleet_refuses_fork", template)
	case anorak_model.FleetRefusesRefOrEvent:
		refs, events := strings.Join(policy.Refs, " or "), strings.Join(policy.Events, " or ")
		switch {
		case refs == "":
			return ctx.Locale.TrString("actions.runs.fleet_takes_events", template, events)
		case events == "":
			return ctx.Locale.TrString("actions.runs.fleet_takes_refs", template, refs)
		}
		return ctx.Locale.TrString("actions.runs.fleet_takes_refs_events", template, refs, events)
	}
	return ctx.Locale.TrString("actions.runs.fleet_refuses_provenance", template)
}

// trialWaitingReason says a waiting job is reserved for a runner template trial, "" when it isn't
func trialWaitingReason(ctx *context_module.Context, job *actions_model.ActionRunJob) string {
	trial, err := anorak_model.ActiveFleetTrialFor(ctx, job)
	if err != nil {
		log.Error("ActiveFleetTrialFor job %d: %v", job.ID, err)
		return ""
	} else if trial == nil {
		return ""
	}
	_, doer, err := user_model.GetPossibleUserByID(ctx, trial.DoerID)
	if err != nil {
		log.Error("GetPossibleUserByID %d: %v", trial.DoerID, err)
		return ""
	}
	return ctx.Locale.TrString("actions.runs.fleet_trial_reserved", trial.Template, doer.Name)
}

// fleetWaitingReasonOf is fleetWaitingReason with the fleet's slots read for it; on an error it says nothing more
func fleetWaitingReasonOf(ctx *context_module.Context, job *actions_model.ActionRunJob, runners []*actions_model.ActionRunner) string {
	if err := job.LoadRun(ctx); err != nil {
		log.Error("LoadRun of job %d: %v", job.ID, err)
		return ""
	}
	slots, err := anorak_model.FleetRunnerIDs(ctx)
	if err != nil {
		log.Error("FleetRunnerIDs: %v", err)
		return ""
	}
	return fleetWaitingReason(ctx, job, runners, slots)
}

// PrepareWorkflowFiles readies the Pipelines tab's Files page with the repo's workflows at commit, checked as the Actions
// list checks them, and for the selected one (?workflow=, else the first when pickFirst) its dispatch form and status
// badge.
func PrepareWorkflowFiles(ctx *context_module.Context, commit *git.Commit, pickFirst bool) ([]WorkflowInfo, string) {
	workflows, cur := prepareWorkflowTemplate(ctx, commit)
	if ctx.Written() {
		return nil, ""
	}
	if cur == "" && pickFirst && len(workflows) > 0 {
		cur = workflows[0].EntryName
		ctx.Data["CurWorkflow"] = cur
		ctx.Data["CurWorkflowDisabled"] = ctx.Repo.Repository.MustGetUnit(ctx, unit.TypeActions).ActionsConfig().IsWorkflowDisabled(cur)
	}
	if cur == "" {
		return workflows, ""
	}
	if prepareWorkflowDispatchTemplate(ctx, workflows, cur, 0); ctx.Written() {
		return nil, ""
	}
	name := cur
	if i := slices.IndexFunc(workflows, func(w WorkflowInfo) bool { return w.EntryName == cur }); i >= 0 {
		name = workflows[i].DisplayName()
	}
	if !ctx.Repo.Permission.CanRead(unit.TypeActions) { // the badge shows runs, and its branches are those with runs
		return workflows, cur
	}
	prepareWorkflowBadgeTemplate(ctx, cur, name)
	runBranches, err := actions_model.GetRunBranches(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("GetRunBranches", err)
		return nil, ""
	}
	ctx.Data["RunBranches"] = runBranches
	return workflows, cur
}

// pipelinesFilesLink is where a workflow's Run and Disable forms go back to when the Pipelines tab's Files page sent them:
// that page with its query (pipelines_query), of which only its own keys are kept.
func pipelinesFilesLink(ctx *context_module.Context, workflow string) (string, bool) {
	if ctx.FormString("from") != "pipelines" {
		return "", false
	}
	back, _ := url.ParseQuery(ctx.FormString("pipelines_query"))
	q := url.Values{"workflow": {workflow}}
	for _, k := range []string{"ci", "ref_type", "ref", "wf_ref_type", "wf_ref"} {
		if v := back.Get(k); v != "" {
			q.Set(k, v)
		}
	}
	return ctx.Repo.RepoLink + "/pipelines?" + q.Encode(), true
}

// RunWaitReasons says why each of runs that is still going waits, as the Actions list says it.
func RunWaitReasons(ctx *context_module.Context, runs []*actions_model.ActionRun) (map[int64]string, bool) {
	data := &actionRunListData{ActionRuns: runs}
	if !data.processActionRuns(ctx) {
		return nil, false
	}
	return data.RunErrors, true
}

// redirectListToRuns sends a link to the Actions run list to Pipelines › Runs with the same filters (workflow becomes
// file, the status number its name, branch ref; actor stays), and reports whether it did. The list's own refresh and
// links to a scoped workflow's runs stay here.
func redirectListToRuns(ctx *context_module.Context) bool {
	if ctx.FormInt64("scoped_workflow_source_repo_id") != 0 || ctx.Req.Form.Has("run_ids") {
		return false
	}
	q := url.Values{}
	if v := ctx.FormString("workflow"); v != "" {
		q.Set("file", v)
	}
	if n := ctx.FormInt("status"); n != 0 {
		q.Set("status", anorak_service.RunsPageStatus(&anorak_service.RunsPageRow{ActionRun: &actions_model.ActionRun{Status: actions_model.Status(n)}}, nil))
	}
	if v := ctx.FormString("branch"); v != "" {
		q.Set("ref", v)
	}
	if v := ctx.FormInt64("actor"); v > 0 {
		q.Set("actor", strconv.FormatInt(v, 10))
	}
	link := ctx.Repo.RepoLink + "/pipelines/runs"
	if len(q) > 0 {
		link += "?" + q.Encode()
	}
	ctx.Redirect(link, http.StatusFound)
	return true
}
