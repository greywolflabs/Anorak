// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	shared_actions "gitea.dev/routers/web/shared/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// workflowRunParam is the query key of a workflow run's ID on Files and node pages; run= is a pipeline run's.
const workflowRunParam = "wf_run"

// workflowRunLink adds a workflow run to a page's link.
func workflowRunLink(link string, run *actions_model.ActionRun) string {
	return withQueryParam(link, workflowRunParam, strconv.FormatInt(run.ID, 10))
}

// workflowGraphLink is a workflow run's Show on graph: Files with the workflow at the run's commit, so a workflow since
// renamed or deleted still opens, and the run drawn.
func workflowGraphLink(ctx *context.Context, run *actions_model.ActionRun) string {
	q := url.Values{"workflow": {run.WorkflowID}, workflowRunParam: {strconv.FormatInt(run.ID, 10)}}
	prefix := "wf_" // a code repo's workflows keep their own ref beside the pipeline repo's
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isCI {
		prefix = ""
	}
	q.Set(prefix+"ref_type", "commit")
	q.Set(prefix+"ref", run.CommitSHA)
	return ctx.Repo.RepoLink + "/pipelines?" + q.Encode()
}

// pickedWorkflowRun is the workflow run ?wf_run= names, checked on every request: the repo's own run of this file, for
// viewers who can read its Actions; nil without one. Anything else is a 404.
func pickedWorkflowRun(ctx *context.Context, site *pipelineSite, file string) (*actions_model.ActionRun, bool) {
	id := ctx.FormInt64(workflowRunParam)
	if id == 0 {
		return nil, true
	}
	if !ctx.Repo.Permission.CanRead(unit.TypeActions) {
		ctx.NotFound(nil)
		return nil, false
	}
	run, err := anorak_service.WorkflowFileRun(ctx, site.Repo, file, id)
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return nil, false
	} else if err != nil {
		ctx.ServerError("WorkflowFileRun", err)
		return nil, false
	}
	return run, true
}

// setWorkflowTrace gives a workflow's Files page its newest run, drawn on the graph while it runs, or with ?wf_run= that
// run: the file at the run's commit with each job's status. A finished newest run is only linked, as View latest run.
// Only viewers who can read the repo's Actions see runs.
func setWorkflowTrace(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, view *pipelineFileView, last *actions_model.ActionRun) bool {
	if !ctx.Repo.Permission.CanRead(unit.TypeActions) {
		return true
	}
	run, ok := pickedWorkflowRun(ctx, site, view.Path)
	picked := run != nil
	if !ok {
		return false
	} else if picked {
		ctx.Data["TracePicked"] = true
	} else {
		run = last
	}
	if run == nil {
		return true
	}
	ctx.Data["WorkflowTraceRun"] = run
	if !picked && run.Status.IsDone() {
		return true
	}
	file, err := anorak_service.WorkflowRunPath(ctx, site.Repo, run) // the workflow folder may have moved since
	if errors.Is(err, util.ErrNotExist) {
		ctx.Data["TraceUnavailable"] = run.Index
		return true
	} else if err != nil {
		ctx.ServerError("WorkflowRunPath", err)
		return false
	}
	content, err := anorak_service.ReadPipelineSource(ctx, site.Repo, run.CommitSHA, file)
	if errors.Is(err, util.ErrNotExist) || errors.Is(err, anorak_service.ErrPipelineFileTooLarge) || err == nil && len(content) == 0 {
		ctx.Data["TraceUnavailable"] = run.Index
		return true
	} else if err != nil {
		ctx.ServerError("ReadPipelineSource", err)
		return false
	}
	g, err := pipeline.ParseGraph(file, content)
	if err != nil {
		ctx.Data["TraceUnavailable"] = run.Index
		return true
	}
	statuses, err := anorak_service.RunNodeStatuses(ctx, run)
	if err != nil {
		ctx.ServerError("RunNodeStatuses", err)
		return false
	}
	at := anorak_service.PipelineRef{Type: "commit", Name: run.CommitSHA, Commit: run.CommitSHA}
	graph, err := json.Marshal(map[string]any{"graph": g, "startsOn": startsOnCard(ctx, site, at, file, content)})
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	nodes, err := json.Marshal(statuses)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["TraceGraphJSON"], ctx.Data["TraceStatuses"] = string(graph), string(nodes)
	ctx.Data["TraceNodeLink"] = workflowRunLink(site.NodeLink("commit", run.CommitSHA, file, "{node}", 0), run)
	if !run.Status.IsDone() {
		ctx.Data["TraceLive"] = site.Page("/trace", url.Values{"file": {file}, workflowRunParam: {strconv.FormatInt(run.ID, 10)}})
		ctx.Data["TraceLiveIntervalMs"] = shared_actions.RefreshIntervalMs(true)
	}
	link := ""
	if run.CommitSHA == ref.Commit {
		link = workflowRunLink(site.NodeLink(ref.Type, ref.Name, view.Path, "{node}", 0), run)
	}
	return setTraceSince(ctx, site, view, run.CommitSHA, link)
}

// workflowTraceJSON answers the live trace's poll for a workflow run: its jobs' statuses and whether it has ended.
func workflowTraceJSON(ctx *context.Context, file string) {
	run, ok := pickedWorkflowRun(ctx, workflowSiteOf(ctx), file)
	if !ok {
		return
	} else if run == nil {
		ctx.JSONErrorNotFound()
		return
	}
	statuses, err := anorak_service.RunNodeStatuses(ctx, run)
	if err != nil {
		ctx.ServerError("RunNodeStatuses", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"done": run.Status.IsDone(), "statuses": util.Iif(statuses == nil, map[string]anorak_service.NodeRunStatus{}, statuses)})
}

// setWorkflowNodeLastRun fills a workflow job's Last run panel: ?wf_run=, else the file's last run, for viewers who can
// read the repo's Actions. A run at another commit links to the job there instead.
func setWorkflowNodeLastRun(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string, node *pipeline.Node) bool {
	if !ctx.Repo.Permission.CanRead(unit.TypeActions) {
		return true
	}
	run, ok := pickedWorkflowRun(ctx, site, file)
	if !ok {
		return false
	}
	if run == nil {
		entry, ok := activeWorkflowEntry(ctx, site, ref, file)
		if !ok {
			return false
		}
		latest, err := anorak_service.LatestWorkflowRuns(ctx, site.Repo.ID)
		if err != nil {
			ctx.ServerError("LatestWorkflowRuns", err)
			return false
		}
		if run = latest[entry]; run == nil {
			return true
		}
	}
	ctx.Data["NodeRunLink"], ctx.Data["NodeRunNumber"], ctx.Data["NodeWorkflowRun"] = run.Link(), run.Index, run
	if run.CommitSHA != ref.Commit {
		ran, err := anorak_service.WorkflowRunPath(ctx, site.Repo, run)
		if errors.Is(err, util.ErrNotExist) {
			return true
		} else if err != nil {
			ctx.ServerError("WorkflowRunPath", err)
			return false
		}
		ctx.Data["NodeRunElsewhere"] = workflowRunLink(site.NodeLink("commit", run.CommitSHA, ran, node.ID, 0), run)
		return true
	}
	nodeRun, err := anorak_service.GetNodeRun(ctx, run, node.ID, true)
	if err != nil {
		ctx.ServerError("GetNodeRun", err)
		return false
	}
	ctx.Data["NodeRun"] = nodeRun
	if !run.Status.IsDone() && nodeRunLive(nodeRun) {
		ctx.Data["NodeRunStarting"], ctx.Data["NodeRunRefresh"] = nodeRun == nil, lastRunPart(ctx, workflowRunParam, run.ID)
	}
	return true
}
