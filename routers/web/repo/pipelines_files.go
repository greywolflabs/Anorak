// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/routers/web/repo/actions"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelinesFiles templates.TplName = "repo/pipelines/files"

// workflowFile is one of the repo's own workflow files, as the Files page lists it.
type workflowFile struct {
	actions.WorkflowInfo
	Path     string
	Events   string
	Disabled bool
	Link     string
	LastRun  *actions_model.ActionRun // shown only to viewers who can read Actions
	Dot      string
}

// selectedWorkflow is the workflow the Files page shows: its graph and YAML, and what can be done with it.
type selectedWorkflow struct {
	*workflowFile
	Name     string // the ?workflow= asked for, also when this ref doesn't have it
	Missing  bool
	View     *pipelineFileView
	EditLink string
	CanRun   bool   // the dispatch form opens, starting on the branch shown
	RunNote  string // why Run is greyed, for a viewer who may run workflows
}

// workflowsShown reports whether the Files page lists the repo's own workflows: only while Actions runs them.
func workflowsShown(ctx *context.Context) bool {
	return setting.Actions.Enabled && !unit.TypeActions.UnitGlobalDisabled() && ctx.Repo.Repository.UnitEnabled(ctx, unit.TypeActions)
}

// codeWorkflowRef resolves a code repo's workflow ref, wf_ref_type and wf_ref, which keeps the linked pipeline repo's
// ref (ref_type and ref) its own. A ref that doesn't resolve is a 404.
func codeWorkflowRef(ctx *context.Context) (anorak_service.PipelineRef, bool) {
	ref, err := anorak_service.ResolvePipelineRef(ctx, ctx.Repo.Repository, ctx.FormString("wf_ref_type"), ctx.FormString("wf_ref"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return ref, false
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return ref, false
	}
	return ref, true
}

// workflowRefQuery is a code repo's workflow ref as links carry it: nothing for its default branch.
func workflowRefQuery(ctx *context.Context, ref anorak_service.PipelineRef) url.Values {
	q := url.Values{}
	if ref.Type != "branch" || ref.Name != ctx.Repo.Repository.DefaultBranch {
		q.Set("wf_ref_type", ref.Type)
		q.Set("wf_ref", ref.Name)
	}
	return q
}

// setWorkflowFiles lists the repo's own workflows at ref for the Files page and reads the selected one (?workflow=, else
// the first when pickFirst). Links go to link with the page's query, keep, which Run and Disable also come back with.
// Last runs show only to viewers who can read Actions.
func setWorkflowFiles(ctx *context.Context, ref anorak_service.PipelineRef, link string, keep url.Values, pickFirst bool) bool {
	if !workflowsShown(ctx) {
		return true
	}
	repo := ctx.Repo.Repository
	ctx.Data["ShowWorkflows"] = true
	ctx.Data["WorkflowFilesQuery"] = keep.Encode()
	ctx.Data["WorkflowRef"] = ref
	canWriteCode := ctx.Repo.Permission.CanWrite(unit.TypeCode) && !repo.IsArchived
	isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
	if !isCI && !setMoveCard(ctx) {
		return false
	}
	var files []*workflowFile
	dir := setting.Actions.WorkflowDirs[0]
	if !repo.IsEmpty {
		commit, err := ctx.Repo.GitRepo.GetCommit(ctx, ref.Commit)
		if err != nil {
			ctx.ServerError("GetCommit", err)
			return false
		}
		infos, cur := actions.PrepareWorkflowFiles(ctx, commit, pickFirst)
		if ctx.Written() {
			return false
		}
		if d, _ := ctx.Data["WorkflowsDir"].(string); d != "" {
			dir = d
		}
		latest := map[string]*actions_model.ActionRun{}
		if ctx.Repo.Permission.CanRead(unit.TypeActions) {
			if latest, err = anorak_service.LatestWorkflowRuns(ctx, repo.ID); err != nil {
				ctx.ServerError("LatestWorkflowRuns", err)
				return false
			}
		}
		cfg := repo.MustGetUnit(ctx, unit.TypeActions).ActionsConfig()
		for _, w := range infos {
			q := url.Values{"workflow": {w.EntryName}}
			maps.Copy(q, keep)
			f := &workflowFile{WorkflowInfo: w, Path: path.Join(dir, w.EntryName), Disabled: cfg.IsWorkflowDisabled(w.EntryName), Link: link + "?" + q.Encode()}
			if w.Workflow != nil {
				f.Events = workflowEvents(ctx, w.Workflow.On())
			}
			if r := latest[w.EntryName]; r != nil {
				f.LastRun, f.Dot = r, anorak_service.ActionRunDot(r.Status)
			}
			files = append(files, f)
		}
		if cur != "" {
			if !setSelectedWorkflow(ctx, ref, files, cur) {
				return false
			}
		}
	}
	ctx.Data["WorkflowFiles"] = files
	ctx.Data["WorkflowsDir"] = dir
	if canWriteCode && !isCI {
		branch := util.Iif(ref.Type == "branch", ref.Name, repo.DefaultBranch)
		ctx.Data["WorkflowNewLink"] = repo.Link() + "/_new/" + util.PathEscapeSegments(branch) + "/?filename=" + url.QueryEscape(dir+"/")
	}
	return true
}

// setSelectedWorkflow reads the workflow the page shows, and what its Run button does for this viewer.
func setSelectedWorkflow(ctx *context.Context, ref anorak_service.PipelineRef, files []*workflowFile, name string) bool {
	repo := ctx.Repo.Repository
	sel := &selectedWorkflow{Name: name}
	ctx.Data["SelectedWorkflow"] = sel
	i := slices.IndexFunc(files, func(f *workflowFile) bool { return f.EntryName == name })
	if i < 0 {
		sel.Missing = true // a ref without it still shows the picker
		return true
	}
	sel.workflowFile = files[i]
	site := workflowSiteOf(ctx)
	view, ok := readPipelineFileView(ctx, site, ref, sel.Path, nil, 0)
	if !ok {
		return false
	}
	sel.View = view
	ctx.Data["GraphFile"] = view
	ctx.Data["GraphNodeLink"] = site.NodeLink(ref.Type, ref.Name, sel.Path, "{node}", 0)
	if !view.TooLarge && (!setCanvasEditor(ctx, site, ref, view, nil, nil) || !setWorkflowTrace(ctx, site, ref, view, sel.LastRun)) {
		return false
	}
	if ref.Type == "branch" && ctx.Repo.Permission.CanWrite(unit.TypeCode) && !repo.IsArchived {
		sel.EditLink = repo.Link() + "/_edit/" + util.PathEscapeSegments(ref.Name) + "/" + util.PathEscapeSegments(sel.Path)
	}
	if ctx.Repo.Permission.CanWrite(unit.TypeActions) && !repo.IsArchived {
		switch {
		case sel.Workflow == nil:
			sel.RunNote = ctx.Locale.TrString("repo.pipelines_workflow_broken")
		case sel.Disabled:
			sel.RunNote = ctx.Locale.TrString("repo.pipelines_workflow_run_disabled")
		case ctx.Data["WorkflowDispatchConfig"] == nil:
			sel.RunNote = ctx.Locale.TrString("repo.pipelines_workflow_run_no_dispatch")
		case ref.Type == "commit": // a run starts from a branch or tag
			sel.RunNote = ctx.Locale.TrString("repo.pipelines_workflow_run_pick_ref")
		default: // the form starts on the ref shown, whose workflow its inputs come from
			sel.CanRun = true
			ctx.Data["WorkflowRunRef"] = util.Iif(ref.Type == "tag", "refs/tags/", "refs/heads/") + ref.Name
			ctx.Data["WorkflowRunRefName"] = ref.Name
		}
	}
	return true
}

// workflowEvents names a workflow's on: events as the trigger form names them, other events by their own name.
func workflowEvents(ctx *context.Context, events []string) string {
	names := make([]string, 0, len(events))
	for _, e := range events {
		if et := anorak_service.GetEventType(e); et != nil {
			names = append(names, ctx.Locale.TrString(et.DisplayName))
		} else {
			names = append(names, e)
		}
	}
	return strings.Join(names, ", ")
}

// PipelinesFilesOnly is the Files page of a code repo with no pipeline repo it can show, beside its own workflows: where
// Anorak pipelines live and how to get some when it links none, else which linked ones the viewer can't read.
func PipelinesFilesOnly(ctx *context.Context, unreadable []*repo_model.Repository) {
	ctx.Data["Title"] = ctx.Tr("repo.pipelines")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	setFilesOnlyLine(ctx, unreadable)
	if !setCodeWorkflowFiles(ctx, ctx.Repo.RepoLink+"/pipelines", "", url.Values{}, false) {
		return
	}
	if len(unreadable) == 0 && !setPipelinesEmpty(ctx) || len(unreadable) > 0 && !setLinkMenu(ctx) {
		return
	}
	ctx.HTML(http.StatusOK, tplPipelinesFiles)
}

// setFilesOnlyLine fills the line under a list with no pipeline repo to show: how many linked ones the viewer can't read,
// never their names.
func setFilesOnlyLine(ctx *context.Context, unreadable []*repo_model.Repository) {
	ctx.Data["CIUnreadable"] = len(unreadable)
	if len(unreadable) > 0 {
		ctx.Data["LinkedFoot"] = map[string]any{"Unreadable": len(unreadable)}
	}
}

// setCodeWorkflowFiles lists a code repo's workflows at its workflow ref, with the group's branch picker. Links go to
// link with keep (the pipeline repo's ref) and ci.
func setCodeWorkflowFiles(ctx *context.Context, link, ci string, keep url.Values, pickFirst bool) bool {
	ref := anorak_service.PipelineRef{Type: "branch", Name: ctx.Repo.Repository.DefaultBranch}
	if !ctx.Repo.Repository.IsEmpty {
		var ok bool
		if ref, ok = codeWorkflowRef(ctx); !ok {
			return false
		}
	}
	if ci != "" {
		keep.Set("ci", ci)
	}
	pageKeep := maps.Clone(keep)
	maps.Copy(pageKeep, workflowRefQuery(ctx, ref))
	if !setWorkflowFiles(ctx, ref, link, pageKeep, pickFirst) {
		return false
	}
	prefix := keep.Encode()
	if prefix != "" {
		prefix += "&"
	}
	ctx.Data["WorkflowRefLinkTemplate"] = link + "?" + prefix + "wf_ref_type={RefType}&wf_ref={RefShortName}"
	return setSharedRows(ctx) // every code repo list shows its workflows, and its shared pipelines above them
}

const tplPipelinesUsedBy templates.TplName = "repo/pipelines/used_by"

// PipelinesUsedBy is a pipeline repo's Used by page: the triggers in other repos that run its files, from repos the viewer
// can read, with nothing said about the others.
func PipelinesUsedBy(ctx *context.Context) {
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines_sub_used_by")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesUsedBy) {
		return
	}
	ctx.HTML(http.StatusOK, tplPipelinesUsedBy)
}
