// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"path"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
	shared_actions "gitea.dev/routers/web/shared/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ActionRunGraph answers the Actions run page's graph: the run's pipeline or workflow file at the run's commit, with the
// shown attempt's trace, or a null graph when the page keeps Gitea's own. A trigger run's file is drawn for anyone who
// can see the run, without checking the pipeline repo (TJ). With trace=1 it answers the live trace's poll alone.
func ActionRunGraph(ctx *context.Context) {
	actionRun, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("run"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("GetRunByRepoAndID", err)
		return
	}
	attempt, jobs, ok := runGraphAttempt(ctx, actionRun)
	if !ok {
		return
	}
	status, latest := actionRun.Status, true
	if attempt != nil {
		status, latest = attempt.Status, attempt.ID == actionRun.LatestAttemptID
	}
	statuses, err := anorak_service.RunNodeStatusesOf(ctx, actionRun, jobs, latest && actionRun.IsAwaitingApproval())
	if err != nil {
		ctx.ServerError("RunNodeStatusesOf", err)
		return
	}
	if ctx.FormBool("trace") {
		ctx.JSON(http.StatusOK, map[string]any{"done": status.IsDone(), "statuses": statuses})
		return
	}
	trigger, _, err := anorak_service.RunOfActionRun(ctx, actionRun)
	if err != nil {
		ctx.ServerError("RunOfActionRun", err)
		return
	}
	file, g, ok := runGraphFile(ctx, actionRun, trigger)
	if !ok {
		return
	} else if g == nil {
		ctx.JSON(http.StatusOK, map[string]any{"graph": nil})
		return
	}
	graph := map[string]any{"graph": g}
	var sub, filesLink string
	if trigger != nil {
		graph["errors"], graph["startedByName"] = comingNodes(g), trigger.TriggerName
		ci, err := repo_model.GetRepositoryByID(ctx, trigger.CIRepoID)
		if err != nil {
			ctx.ServerError("GetRepositoryByID", err)
			return
		}
		sub = ctx.Locale.TrString("actions.runs.graph_started_by", ci.FullName(), trigger.TriggerName)
		links, ok := runsGraphSites(ctx, []*anorak_model.Run{trigger})
		if !ok {
			return
		}
		filesLink = links[trigger.ID]
	} else {
		graph["startsOn"] = map[string]string{"summary": runStartsOn(ctx, actionRun)}
		sub = "on: " + actionRun.TriggerEvent
		if ctx.Repo.Permission.CanRead(unit.TypeCode) { // Files needs it
			filesLink = workflowGraphLink(ctx, actionRun)
		}
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"graph": graph, "statuses": statuses, "done": status.IsDone(), "file": path.Base(file), "path": file, "sub": sub,
		"filesLink": filesLink, "interval": shared_actions.RefreshIntervalMs(true), "texts": runGraphTexts(ctx),
	})
}

// runGraphAttempt is the attempt the run page shows (?attempt=, else the latest; nil for a run older than attempts) and
// its jobs.
func runGraphAttempt(ctx *context.Context, run *actions_model.ActionRun) (*actions_model.ActionRunAttempt, []*actions_model.ActionRunJob, bool) {
	var attempt *actions_model.ActionRunAttempt
	var err error
	if n := ctx.FormInt64("attempt"); n > 0 {
		attempt, err = actions_model.GetRunAttemptByRunIDAndAttemptNum(ctx, run.ID, n)
	} else {
		attempt, _, err = run.GetLatestAttempt(ctx)
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return nil, nil, false
	} else if err != nil {
		ctx.ServerError("GetRunAttempt", err)
		return nil, nil, false
	}
	var attemptID int64
	if attempt != nil {
		attemptID = attempt.ID
	}
	jobs, err := actions_model.GetRunJobsByRunAndAttemptID(ctx, run.ID, attemptID)
	if err != nil {
		ctx.ServerError("GetRunJobsByRunAndAttemptID", err)
		return nil, nil, false
	}
	return attempt, jobs, true
}

// runGraphFile reads and parses the file a run ran: a trigger run's one pipeline file in its pipeline repo, or a repo's
// own workflow run's file. A nil graph is a run the graph can't draw: a stage-line or scoped run, a file gone, too large
// or not understood.
func runGraphFile(ctx *context.Context, actionRun *actions_model.ActionRun, trigger *anorak_model.Run) (string, *pipeline.Graph, bool) {
	var file, commit string
	var repo *repo_model.Repository
	switch {
	case trigger != nil:
		if trigger.PipelinePath == "" || trigger.CICommitSHA == "" {
			return "", nil, true
		}
		ci, err := repo_model.GetRepositoryByID(ctx, trigger.CIRepoID)
		if errors.Is(err, util.ErrNotExist) {
			return "", nil, true
		} else if err != nil {
			ctx.ServerError("GetRepositoryByID", err)
			return "", nil, false
		}
		file, commit, repo = trigger.PipelinePath, trigger.CICommitSHA, ci
	case actionRun.IsScopedRun:
		return "", nil, true
	default:
		ran, err := anorak_service.WorkflowRunPath(ctx, ctx.Repo.Repository, actionRun)
		if errors.Is(err, util.ErrNotExist) {
			return "", nil, true
		} else if err != nil {
			ctx.ServerError("WorkflowRunPath", err)
			return "", nil, false
		}
		file, commit, repo = ran, actionRun.CommitSHA, ctx.Repo.Repository
	}
	content, err := anorak_service.ReadPipelineSource(ctx, repo, commit, file)
	if errors.Is(err, util.ErrNotExist) || git.IsErrNotExist(err) || errors.Is(err, anorak_service.ErrPipelineFileTooLarge) || err == nil && len(content) == 0 {
		return "", nil, true
	} else if err != nil {
		ctx.ServerError("ReadPipelineSource", err)
		return "", nil, false
	}
	g, err := pipeline.ParseGraph(file, content)
	if err != nil {
		return "", nil, true
	}
	return file, g, true
}

// comingNodes marks the nodes of a kind, or calling a tool, that isn't built yet.
func comingNodes(g *pipeline.Graph) []pipeline.Finding {
	kinds := pipeline.Kinds()
	var coming []pipeline.Finding
	for _, n := range g.Nodes {
		if spec, ok := kinds[n.Kind]; ok && (!spec.Implemented || n.Kind == pipeline.KindTool && toolComing(n)) {
			coming = append(coming, pipeline.Finding{Field: "jobs." + n.ID, Code: "unavailable"})
		}
	}
	return coming
}

// runStartsOn says what started a workflow run, as its start card shows it: push to main, Pull request #6.
func runStartsOn(ctx *context.Context, run *actions_model.ActionRun) string {
	event, ref := runEventName(ctx, run.TriggerEvent), run.PrettyRef()
	switch {
	case ref == "":
		return event
	case git.RefName(run.Ref).IsPull():
		return event + " " + ref
	}
	return ctx.Locale.TrString("actions.runs.graph_starts_on", event, ref)
}

// runGraphTexts are the graph's words on the run page, from the keys graph_pane.tmpl gives Files.
func runGraphTexts(ctx *context.Context) map[string]string {
	tr := ctx.Locale.TrString
	return map[string]string{
		"job": "Job", "workflow": "Workflow", "agent": "Agent", "prompt": "Prompt", "approval": "Approval", "tool": "Tool", "coming": "coming",
		"startsOn":        tr("repo.pipelines_starts_on"),
		"startedBy":       tr("repo.pipelines_builder_started_by"),
		"startedByOne":    tr("repo.pipelines_builder_started_by_one"),
		"startedByMany":   tr("repo.pipelines_builder_started_by_many"),
		"findings":        tr("repo.pipelines_builder_findings"),
		"findingsOne":     tr("repo.pipelines_builder_findings_one"),
		"traceRunning":    tr("repo.pipelines_builder_trace_running"),
		"traceWaiting":    tr("repo.pipelines_builder_trace_waiting"),
		"traceNotStarted": tr("repo.pipelines_builder_trace_not_started"),
		"traceSkipped":    tr("repo.pipelines_builder_trace_skipped"),
		"live":            tr("actions.runs.graph_live"),
		"open":            tr("actions.runs.graph_open"),
	}
}
