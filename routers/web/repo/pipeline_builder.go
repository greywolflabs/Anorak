// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/highlight"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_actions "gitea.dev/routers/web/shared/actions"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// PipelinesTab serves the pipeline builder: on a CI repo its own files, on a code repo the files of a CI repo it links.
// A code repo's other paths are the Triggers page's old URLs, which keep redirecting.
func PipelinesTab(ctx *context.Context) {
	rest := ctx.PathParam("*")
	if rest == "" && anorak_service.IsWorkflowFilePath(ctx.FormString("file")) {
		redirectToWorkflow(ctx, ctx.FormString("file"))
		return
	}
	if file, ok := startsOnPath(rest); ok {
		ctx.Data["PipelineSite"] = workflowSiteOf(ctx)
		PipelineStartsOn(ctx, file)
		return
	}
	if file, node := path.Dir(rest), path.Base(rest); anorak_service.IsWorkflowFilePath(file) && pipeline.IsNodeID(node) {
		ctx.Data["PipelineSite"] = workflowSiteOf(ctx) // the repo's own file, never the linked pipeline repo's
		PipelineNode(ctx, file, node)
		return
	}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		if !isBuilderPath(rest) {
			PipelinesRedirect(ctx)
			return
		}
		site, unreadable, ok := codePipelineSite(ctx)
		if !ok {
			return
		}
		if site == nil {
			if rest == "" {
				PipelinesFilesOnly(ctx, unreadable)
			} else {
				ctx.NotFound(nil)
			}
			return
		}
		ctx.Data["PipelineSite"] = site
	}
	site := pipelineSiteOf(ctx)
	if refType, name, ok := strings.Cut(strings.TrimPrefix(rest, "ref/"), "/"); strings.HasPrefix(rest, "ref/") && ok {
		// the branch picker fills a path template; this puts its ref in the query, escaped as one
		link := site.Link + "?" + site.RefQuery(refType, name)
		if wf := refQueryWithPrefix(ctx, "wf_"); len(wf) > 0 { // a code repo's workflows keep their own ref
			link += "&" + wf.Encode()
		}
		ctx.Redirect(link, http.StatusFound)
		return
	}
	switch rest {
	case "":
		PipelineBuilder(ctx)
	case "node": // the node page's address before it moved into the path
		file, ok := pipelineFileParam(ctx, ctx.FormString("file"))
		if !ok {
			return
		}
		if node := ctx.FormString("node"); pipeline.IsNodeID(node) {
			ctx.Redirect(site.NodeLink(ctx.FormString("ref_type"), ctx.FormString("ref"), file, node, ctx.FormInt64("run")), http.StatusFound)
			return
		}
		ctx.NotFound(nil)
	case "graph":
		PipelineGraphJSON(ctx)
	default:
		if pipeline.IsNodeFilePath(rest) {
			PipelineNodeFile(ctx, rest)
			return
		}
		if pipeline.IsMCPServerPath(rest) {
			PipelineMCPServer(ctx, rest)
			return
		}
		if file, ok := pipelineStartsOnPath(rest); ok {
			PipelineStartsOn(ctx, file)
			return
		}
		file, node := path.Dir(rest), path.Base(rest)
		if file == "." || !pipeline.IsNodeID(node) {
			ctx.NotFound(nil)
			return
		}
		PipelineNode(ctx, file, node)
	}
}

// isBuilderPath reports whether a code repo's /pipelines/<rest> is a builder page rather than an old Triggers page URL:
// pipeline files end in .yml or .yaml, node files sit in nodes/ and server files in mcp/, which no trigger URL (runs/1,
// 1/edit, new) does.
func isBuilderPath(rest string) bool {
	switch {
	case rest == "", strings.HasPrefix(rest, "ref/"), pipeline.IsNodeFilePath(rest), pipeline.IsMCPServerPath(rest):
		return true
	}
	if _, ok := pipelineStartsOnPath(rest); ok {
		return true
	}
	file := path.Dir(rest)
	return file != "." && path.Clean(file) == file && pipeline.IsPipelinePath(file) && pipeline.IsNodeID(path.Base(rest))
}

// pipelineRef resolves the page's ref once; a ref that doesn't resolve is a 404.
func pipelineRef(ctx *context.Context) (anorak_service.PipelineRef, bool) {
	return pipelineSiteOf(ctx).Ref(ctx)
}

// pipelineFileParam accepts a file only when it names one of the site's files by its canonical path: a pipeline file,
// or on a workflow site a workflow file. Anything else is a 404.
func pipelineFileParam(ctx *context.Context, file string) (string, bool) {
	ok := path.Clean(file) == file && pipeline.IsPipelinePath(file)
	if pipelineSiteOf(ctx).Workflows {
		ok = anorak_service.IsWorkflowFilePath(file)
	}
	if !ok {
		ctx.NotFound(nil)
		return "", false
	}
	return file, true
}

// redirectToWorkflow opens a workflow file the way the Files page lists it, ?workflow=<its path in the workflow folder>,
// keeping the rest of the query: links built from a file's path, like the editor's, land on its workflow.
func redirectToWorkflow(ctx *context.Context, file string) {
	site := workflowSiteOf(ctx)
	ref, ok := site.Ref(ctx)
	if !ok {
		return
	}
	entry, ok := activeWorkflowEntry(ctx, site, ref, file)
	if !ok {
		return
	}
	q := ctx.Req.URL.Query()
	q.Del("file")
	q.Set("workflow", entry)
	ctx.Redirect(ctx.Repo.RepoLink+"/pipelines?"+q.Encode(), http.StatusFound)
}

// activeWorkflowEntry is a workflow file's path inside the folder Actions runs at ref, which the Files list, its runs and
// the code view know it by. A file in another workflow folder doesn't run and isn't offered: a 404.
func activeWorkflowEntry(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string) (string, bool) {
	dir, err := anorak_service.ActiveWorkflowDir(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("ActiveWorkflowDir", err)
		return "", false
	}
	entry, ok := strings.CutPrefix(file, dir+"/")
	if dir == "" || !ok {
		ctx.NotFound(nil)
		return "", false
	}
	return entry, true
}

// PipelineGraphJSON returns a pipeline file's graph and findings at a ref. A file that isn't YAML at all still answers
// 200, with no graph and the parse error as its finding, so the page can say what's wrong.
func PipelineGraphJSON(ctx *context.Context) {
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	file, ok := pipelineFileParam(ctx, ctx.FormString("file"))
	if !ok {
		return
	}
	g, errs, warnings, err := anorak_service.ReadPipelineGraph(ctx, pipelineSiteOf(ctx).Repo, ref.Commit, file)
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("ReadPipelineGraph", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"ref": ref, "graph": g, "errors": errs, "warnings": warnings, "fleet": anorak_service.PipelineFleetFor(ctx, ctx.Doer)})
}

const (
	tplPipelineBuilder templates.TplName = "repo/pipelines/builder"
	tplPipelineNode    templates.TplName = "repo/pipelines/node"
)

// pipelineFileView is the selected file as the page shows it: highlighted YAML and its graph for the Vue canvas.
type pipelineFileView struct {
	Path      string
	Base      string
	Missing   bool // not at this ref; the page says so instead of 404ing, so the ref picker still works
	TooLarge  bool
	YAMLLines []template.HTML
	Graph     *pipeline.Graph
	GraphJSON string
	Content   []byte
	CalledBy  []string // the other files whose workflow nodes call it
}

// readPipelineFileView draws useCard as the graph's Starts on card: that of the use standing in for the file's own start rule, nil for none.
func readPipelineFileView(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string, calledBy []string, startedBy int, useCard *startsOnCardData) (*pipelineFileView, bool) {
	view := &pipelineFileView{Path: file, Base: path.Base(file), CalledBy: calledBy}
	content, err := anorak_service.ReadPipelineSource(ctx, site.Repo, ref.Commit, file)
	switch {
	case errors.Is(err, util.ErrNotExist):
		view.Missing = true // a writer's canvas draws the file from the changeset
		data, err := json.Marshal(map[string]any{"graph": nil, "fleet": anorak_service.PipelineFleetFor(ctx, ctx.Doer)})
		if err != nil {
			ctx.ServerError("Marshal", err)
			return nil, false
		}
		view.GraphJSON = string(data)
		return view, true
	case errors.Is(err, anorak_service.ErrPipelineFileTooLarge):
		view.TooLarge = true
		return view, true
	case err != nil:
		ctx.ServerError("ReadPipelineSource", err)
		return nil, false
	}
	view.Content = content
	view.YAMLLines, _ = highlight.RenderFullFile(file, "", content)
	g, errs, warnings, err := anorak_service.ReadPipelineGraph(ctx, site.Repo, ref.Commit, file)
	if err != nil {
		ctx.ServerError("ReadPipelineGraph", err)
		return nil, false
	}
	view.Graph = g
	graph := map[string]any{"graph": g, "errors": errs, "warnings": warnings, "calledBy": calledBy, "startedBy": startedBy, "fleet": anorak_service.PipelineFleetFor(ctx, ctx.Doer)}
	if !site.Workflows {
		graph["marks"] = draftMarks(ctx, site, site.draftShown(ctx, ref), file, content)
	}
	if useCard != nil {
		graph["startsOn"] = useCard
	} else if home, _ := site.startRuleHome(); site.Workflows || home != nil && startsOnSpec(ctx, site.Repo, file) == pipeline.PipelineOn {
		graph["startsOn"] = startsOnCard(ctx, site, ref, file, content)
	}
	data, err := json.Marshal(graph)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return nil, false
	}
	view.GraphJSON = string(data)
	return view, true
}

// PipelineBuilder is the builder page: the CI repo's pipeline files at a ref, the selected one drawn as a graph.
func PipelineBuilder(ctx *context.Context) {
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines")
	site := pipelineSiteOf(ctx)
	if site.Code != nil && site.Repo.IsEmpty { // a code repo's page still offers its other CI repos
		if setEmptyCIList(ctx, site, true) {
			ctx.HTML(http.StatusOK, tplPipelineBuilder)
		}
		return
	}
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	files, err := anorak_service.ListPipelineFiles(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("ListPipelineFiles", err)
		return
	}
	if !setListWorkflows(ctx, site, ref, site.Code == nil && ctx.FormString("file") == "" && len(files.Files) == 0) {
		return
	}
	setPipelineRef(ctx, ref)
	file := ctx.FormString("file")
	if ctx.Data["SelectedWorkflow"] != nil { // one file open at a time
		file = ""
	} else if file == "" && len(files.Files) > 0 {
		file = files.Files[0].Path
	}
	if file != "" {
		if file, ok = pipelineFileParam(ctx, file); !ok {
			return
		}
	}
	fileRuns, ok := setPipelineList(ctx, site, ref, files, file)
	if !ok {
		return
	}
	if site.Code != nil && file == "" && ctx.Data["SelectedWorkflow"] == nil {
		if _, ok := setPipelinesWelcome(ctx); !ok {
			return
		}
	}
	if file != "" {
		ctx.Data["ListFile"] = file
		use, ok := foldedUseOf(ctx, site, file)
		if !ok {
			return
		}
		var useCard *startsOnCardData
		if use != nil {
			useCard = useStartsOnCard(ctx, use)
		}
		view, ok := readPipelineFileView(ctx, site, ref, file, files.CalledBy[file], len(fileRuns[file].Triggers), useCard)
		if !ok {
			return
		}
		if use != nil {
			ownRule := site.Page("/"+util.PathEscapeSegments(file)+"/"+startsOnSegment, site.RefValues(ref.Type, ref.Name))
			if _, _, _, ok := setUseTab(ctx, use, ownRule); !ok {
				return
			}
		}
		ctx.Data["PipelineFile"], ctx.Data["GraphFile"] = view, view
		ctx.Data["GraphNodeLink"] = site.Link + "/" + util.PathEscapeSegments(file) + "/{node}?" + site.RefQuery(ref.Type, ref.Name)
		if !view.TooLarge && !setCanvasEditor(ctx, site, ref, view, files, fileRuns[file]) {
			return
		}
		selected := fileRuns[file]
		if branch := site.draftRunsBranch(ctx, ref); branch != "" {
			if selected, ok = setDraftRuns(ctx, site, ref, file, branch, selected); !ok {
				return
			}
		} else if id := ctx.FormInt64("run"); id != 0 { // Show on graph from Runs: that run's trace, opened
			picked, err := anorak_service.PickedPipelineRun(ctx, ctx.Doer, site.Repo, site.Code, file, id)
			if errors.Is(err, util.ErrNotExist) {
				ctx.NotFound(nil)
				return
			} else if err != nil {
				ctx.ServerError("PickedPipelineRun", err)
				return
			}
			picked.Triggers, selected = selected.Triggers, picked
			ctx.Data["TracePicked"] = true
			if picked.LastRun.Draft {
				ctx.Data["TraceDraftOn"] = pipelineRefLabel(git.RefName(picked.LastRun.Ref))
			}
		}
		setFileVersion(ctx, site, ref, file)
		ctx.Data["SelectedRuns"] = selected
		runnable := slices.DeleteFunc(slices.Clone(selected.Triggers), func(t *anorak_service.PipelineFileTrigger) bool { return !t.CanRun })
		ctx.Data["RunnableTriggers"] = runNowItems(ctx, site.Repo, runnable)
		if !setLastRunTrace(ctx, file, selected) || !setPipelineTraceSince(ctx, site, ref, view, selected.LastRun) {
			return
		}
	}
	ctx.HTML(http.StatusOK, tplPipelineBuilder)
}

// runNowItem is one ▶ Run now of the Run menu, saying which version of the pipeline it runs.
type runNowItem struct {
	*anorak_service.PipelineFileTrigger
	Desc string
}

// runNowItems name each use's version: the live one, by number, for a use following production, else the version,
// tag or branch it keeps to.
func runNowItems(ctx *context.Context, ciRepo *repo_model.Repository, triggers []*anorak_service.PipelineFileTrigger) []runNowItem {
	items := make([]runNowItem, 0, len(triggers))
	live, liveRead := 0, false
	for _, t := range triggers {
		var desc string
		switch tr := t.Trigger; {
		case anorak_service.FollowsProduction(tr, ciRepo):
			if !liveRead {
				liveRead = true
				if v, err := anorak_service.ProductionVersion(ctx, ciRepo); err != nil {
					log.Error("ProductionVersion(%s): %v", ciRepo.FullName(), err)
				} else if v != nil {
					live = v.Number
				}
			}
			desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc")
			if live > 0 {
				desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_live", live)
			}
		case tr.CIRefType == anorak_model.CIRefVersion:
			v, err := anorak_service.VersionAt(ctx, ciRepo, tr.CIRef)
			if err != nil && !errors.Is(err, util.ErrNotExist) {
				log.Error("VersionAt(%s, %s): %v", ciRepo.FullName(), tr.CIRef, err)
			}
			if v != nil {
				desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_version", v.Number)
			} else {
				desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_commit", util.TruncateRunes(tr.CIRef, 10))
			}
		case tr.CIRefType == anorak_model.CIRefTag:
			desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_tag", tr.CIRef)
		case tr.CIRefType == anorak_model.CIRefNewestTag:
			desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_newest_tag", tr.CIRef)
		default:
			desc = ctx.Locale.TrString("repo.pipelines_builder_run_now_desc_branch", tr.CIRef)
		}
		items = append(items, runNowItem{PipelineFileTrigger: t, Desc: desc})
	}
	return items
}

// setListWorkflows fills the Files list's workflows: a code repo's at their own ref, kept apart from the pipeline repo's
// ref, or a pipeline repo's self- workflows at its ref.
func setListWorkflows(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, pickFirst bool) bool {
	if site.Code == nil {
		return setWorkflowFiles(ctx, ref, site.Link, refQuery(ref.Type, ref.Name), pickFirst)
	}
	keep := url.Values{}
	if r := ctx.FormString("ref"); r != "" { // the pipeline repo's ref stays when the workflows' changes
		keep = refQuery(ctx.FormString("ref_type"), r)
	}
	return setCodeWorkflowFiles(ctx, site.Link, site.CI, keep, pickFirst)
}

// setEmptyCIList fills the Files list beside an empty pipeline repo: the code repo's workflows and the pipeline repo
// picker, whose links keep the workflows' ref.
func setEmptyCIList(ctx *context.Context, site *pipelineSite, pickFirst bool) bool {
	if !setListWorkflows(ctx, site, anorak_service.PipelineRef{}, pickFirst) {
		return false
	}
	ctx.Data["ListSite"], ctx.Data["PipelineCIEmpty"] = site, true
	ctx.Data["ListWorkflowQuery"] = listWorkflowRef(ctx, site).Encode()
	return setPipelineGroups(ctx, site, nil, 0)
}

// setPipelineList fills the Files list's pipeline repo side at ref: its files with their runs, Your nodes and MCP servers,
// and the editor data New pipeline opens with. file is the open pipeline file, listed also when past the list's cap.
func setPipelineList(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, files *anorak_service.PipelineFiles, file string) (map[string]*anorak_service.PipelineFileRuns, bool) {
	ctx.Data["ListSite"], ctx.Data["ListRef"] = site, ref
	query, wf := site.RefQuery(ref.Type, ref.Name), listWorkflowRef(ctx, site).Encode()
	if wf != "" {
		query += "&" + wf
	}
	ctx.Data["ListWorkflowQuery"] = wf
	ctx.Data["PipelineFiles"] = files
	paths := make([]string, 0, len(files.Files)+1)
	for _, f := range files.Files {
		paths = append(paths, f.Path)
	}
	if file != "" && !slices.Contains(paths, file) {
		paths = append(paths, file)
	}
	l, err := listFiles(ctx, site, ref, files, paths)
	if err != nil {
		ctx.ServerError("listFiles", err)
		return nil, false
	}
	rows := fileRows(anorak_service.Folders(files.Files), l, site.Link+"?"+query+"&file=")
	ctx.Data["ListRows"] = rows
	if r := l.Rules[file]; r != nil && len(r.Events) > 0 && (!l.Shared || r.RunsHere) { // the open pipeline's header says it too
		ctx.Data["StartsOnLine"] = eventsSummary(ctx, r.Events)
	}
	if !setFilesEditor(ctx, ref, files) {
		return nil, false
	}
	setNodeFileRows(ctx, ref, files, file)
	return l.Runs, setMCPServerRows(ctx, ref, file) && setPipelineGroups(ctx, site, rows, files.More)
}

// pipelineGroup is one linked pipeline repo on a code repo's list, under "From <repo>".
type pipelineGroup struct {
	Repo     *repo_model.Repository
	Selected bool            // the page's own: the list's files are the page's
	Rows     []fileRowFolder // its files, with the pipelines the code repo uses from it
	More     int
	NewLink  string // + New pipeline in it, for its code writers
}

// newPipelinePlace is a linked pipeline repo the top + New pipeline offers: Here opens the page's dialog, else Link the
// group's page with it open.
type newPipelinePlace struct {
	Repo string
	Here bool
	Link string
}

// setPipelineGroups fills a code repo's list with every linked pipeline repo the doer can read, the page's own (its
// files' rows are own, more of them left out) in place, the others on their live version, each with the pipelines the
// code repo uses from it; and its foot, which names them all.
func setPipelineGroups(ctx *context.Context, site *pipelineSite, own []fileRowFolder, more int) bool {
	if site.Code == nil {
		return true
	}
	links, unreadable, err := codeLinks(ctx)
	if err != nil {
		ctx.ServerError("codeLinks", err)
		return false
	}
	uses, ok := listUses(ctx)
	if !ok {
		return false
	}
	groups := make([]*pipelineGroup, 0, len(links))
	for _, l := range links {
		if l.Repo.ID == site.Repo.ID {
			g := &pipelineGroup{Repo: l.Repo, Selected: true, More: more}
			if g.Rows, ok = groupRows(ctx, l.Repo, own, uses); !ok {
				return false
			}
			groups = append(groups, g)
			continue
		}
		other := &pipelineSite{Repo: l.Repo, Perm: l.Perm, Link: site.Link, CI: l.Repo.FullName(), Code: site.Code, Keep: listWorkflowRef(ctx, site)}
		g := &pipelineGroup{Repo: l.Repo}
		if _, why := other.fork(ctx); ctx.Doer != nil && why == "" && !l.Repo.IsEmpty && !l.Repo.IsArchived && !site.Code.IsArchived { // writers, and readers proposing through a fork; an empty repo needs a first commit
			g.NewLink = other.Page("", url.Values{"new": {"1"}})
		}
		groups = append(groups, g)
		if l.Repo.IsEmpty {
			if g.Rows, ok = groupRows(ctx, l.Repo, nil, uses); !ok {
				return false
			}
			continue
		}
		ref, err := anorak_service.ResolvePipelineRef(ctx, l.Repo, "branch", l.Repo.DefaultBranch)
		if err != nil {
			ctx.ServerError("ResolvePipelineRef", err)
			return false
		}
		files, err := anorak_service.ListPipelineFiles(ctx, l.Repo, ref.Commit)
		if err != nil {
			ctx.ServerError("ListPipelineFiles", err)
			return false
		}
		paths := make([]string, 0, len(files.Files))
		for _, f := range files.Files {
			paths = append(paths, f.Path)
		}
		listed, err := listFiles(ctx, other, ref, files, paths)
		if err != nil {
			ctx.ServerError("listFiles", err)
			return false
		}
		g.More = files.More
		if g.Rows, ok = groupRows(ctx, l.Repo, fileRows(anorak_service.Folders(files.Files), listed, other.Page("", url.Values{})+"&file="), uses); !ok {
			return false
		}
	}
	ctx.Data["PipelineGroups"] = groups
	var places []newPipelinePlace // the top + New pipeline asks which when it can go to several
	empty, _ := ctx.Data["PipelineCIEmpty"].(bool)
	for _, g := range groups {
		if here := g.Selected && ctx.Data["FilesEditor"] != nil && !empty; here || g.NewLink != "" {
			places = append(places, newPipelinePlace{Repo: g.Repo.FullName(), Here: here, Link: g.NewLink})
		}
	}
	ctx.Data["NewPipelinePlaces"] = places
	return setLinkedFoot(ctx, links, unreadable)
}

// setLinkedFoot fills the foot of a code repo's list: the pipeline repos it links, those the doer can't read named
// as such, and Link another for its admins.
func setLinkedFoot(ctx *context.Context, links []codeLink, unreadable []*repo_model.Repository) bool {
	readable := make([]*repo_model.Repository, len(links))
	for i, l := range links {
		readable[i] = l.Repo
	}
	ctx.Data["LinkedFoot"] = map[string]any{"Readable": readable, "Unreadable": len(unreadable)} // only counted: no names it can't read
	return setLinkMenu(ctx)
}

// listedFiles is what a site's list shows under its pipeline files: their runs, the line under each, and live or off.
type listedFiles struct {
	Runs      map[string]*anorak_service.PipelineFileRuns
	Subtitles map[string]string
	Tags      map[string]string
	Rules     map[string]*anorak_service.StartRule // nil without a start-rule home
	Shared    bool
}

// listFiles reads what site's list shows of paths, its files at ref.
func listFiles(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, files *anorak_service.PipelineFiles, paths []string) (*listedFiles, error) {
	runs, err := anorak_service.ListPipelineFileRuns(ctx, ctx.Doer, site.Repo, site.Code, paths)
	if err != nil {
		return nil, err
	}
	l := &listedFiles{Runs: runs, Subtitles: pipelineFileSubtitles(ctx, site, runs)}
	var runsHere []string
	home, shared := site.startRuleHome()
	if home != nil && ref.Commit != "" {
		if l.Rules, err = anorak_service.ReadStartRules(ctx, site.Repo, ref.Commit); err != nil {
			return nil, err
		}
		for _, p := range paths {
			switch r := l.Rules[p]; {
			case !shared:
				l.Subtitles[p] = startRuleSubtitle(ctx, r, len(files.CalledBy[p]), runs[p])
			case r != nil && r.RunsHere && r.HasRow(): // the others keep who uses them
				l.Subtitles[p] = ctx.Locale.TrString("repo.pipelines_file_runs_here") + " · " + startRuleSubtitle(ctx, r, 0, runs[p])
				runsHere = append(runsHere, p)
			}
		}
	}
	l.Shared, l.Tags = shared, fileTags(site, ref, runs, runsHere)
	return l, nil
}

// listWorkflowRef is the code repo's workflow ref the list shows, as the list's pipeline links carry it so the
// workflows don't go back to the default branch: nothing on a pipeline repo or for the default branch.
func listWorkflowRef(ctx *context.Context, site *pipelineSite) url.Values {
	if ref, ok := ctx.Data["WorkflowRef"].(anorak_service.PipelineRef); ok && site.Code != nil {
		return workflowRefQuery(ctx, ref)
	}
	return url.Values{}
}

// refQueryWithPrefix is the request's ref_type and ref under prefix, as given.
func refQueryWithPrefix(ctx *context.Context, prefix string) url.Values {
	q := url.Values{}
	for _, k := range []string{prefix + "ref_type", prefix + "ref"} {
		if v := ctx.FormString(k); v != "" {
			q.Set(k, v)
		}
	}
	return q
}

// setPageList fills the Files list beside a node, node file or MCP server page as Files shows it for the request: the
// code repo's workflows at their own ref and its linked pipeline repo the viewer can read at that repo's ref, also on a
// workflow node page, whose own site is the repo's workflows. file is the pipeline file whose row is highlighted.
func setPageList(ctx *context.Context, file string) bool {
	site := pipelineSiteOf(ctx)
	if site.Workflows {
		if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isCI {
			site = &pipelineSite{Repo: ctx.Repo.Repository, Perm: ctx.Repo.Permission, Link: ctx.Repo.RepoLink + "/pipelines"}
		} else {
			ci, unreadable, ok := codePipelineSite(ctx)
			if !ok {
				return false
			}
			if ci == nil {
				return setFilesOnlyLine(ctx, unreadable) && setCodeWorkflowFiles(ctx, ctx.Repo.RepoLink+"/pipelines", "", url.Values{}, false)
			}
			site = ci
		}
		own := ctx.Data["PipelineSite"]
		ctx.Data["PipelineSite"] = site // the list's helpers read the pipeline repo's site
		defer func() { ctx.Data["PipelineSite"] = own }()
	}
	if site.Code != nil && site.Repo.IsEmpty {
		return setEmptyCIList(ctx, site, false)
	}
	ref, ok := site.Ref(ctx)
	if !ok {
		return false
	}
	files, err := anorak_service.ListPipelineFiles(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("ListPipelineFiles", err)
		return false
	}
	if !setListWorkflows(ctx, site, ref, false) {
		return false
	}
	_, ok = setPipelineList(ctx, site, ref, files, file)
	return ok
}

// startRuleSubtitle says under a repository's own pipeline what starts it, in the version the page shows: its start
// rule, or that other pipelines call it, or that only ▶ Run now starts it, and whether its last run is going.
func startRuleSubtitle(ctx *context.Context, rule *anorak_service.StartRule, callers int, fr *anorak_service.PipelineFileRuns) string {
	text := ctx.Locale.TrString("repo.pipelines_file_starts_on_none")
	switch {
	case rule != nil && rule.Starts():
		text = eventsSummary(ctx, rule.Events)
	case callers > 0:
		text = ctx.Locale.TrString("repo.pipelines_file_called_by", callers)
	case rule != nil && rule.HasRow():
		text = ctx.Locale.TrString("repo.pipelines_files_starts_on_manual")
	}
	if fr != nil {
		text += dotSuffix(ctx, fr.Dot)
	}
	return text
}

// pipelineFileSubtitles says under each pipeline file who starts it: on a code repo's page how many of its triggers do
// and whether the last run is going, on a pipeline repo which readable code repos have triggers for it.
func pipelineFileSubtitles(ctx *context.Context, site *pipelineSite, fileRuns map[string]*anorak_service.PipelineFileRuns) map[string]string {
	out := make(map[string]string, len(fileRuns))
	for file, fr := range fileRuns {
		if site.Code == nil {
			n := usedBy(site.Repo, fr)
			out[file] = util.Iif(n == 0, ctx.Locale.TrString("repo.pipelines_file_not_used"), string(ctx.Locale.TrN(n, "repo.pipelines_file_used_by_1", "repo.pipelines_file_used_by_n", n)))
			continue
		}
		n := len(fr.Triggers)
		text := ctx.Locale.TrString("repo.pipelines_file_no_triggers")
		if n > 0 {
			text = string(ctx.Locale.TrN(n, "repo.pipelines_file_triggers_1", "repo.pipelines_file_triggers_n", n))
		}
		out[file] = text + dotSuffix(ctx, fr.Dot)
	}
	return out
}

// usedBy counts the other repositories the viewer can read that use a pipeline repo's file.
func usedBy(ciRepo *repo_model.Repository, fr *anorak_service.PipelineFileRuns) int {
	repos := map[int64]bool{}
	for _, t := range fr.Triggers {
		if t.Repo.ID != ciRepo.ID {
			repos[t.Repo.ID] = true
		}
	}
	return len(repos)
}

// nodeFileRow is a node file under Your nodes.
type nodeFileRow struct {
	anorak_service.NodeFileSummary
	Link string
	Text string
}

// setNodeFileRows fills Your nodes: one row per node file read, and the line under them, which counts what + Add node
// offers for code writers on a branch and the node files for everyone else.
func setNodeFileRows(ctx *context.Context, ref anorak_service.PipelineRef, files *anorak_service.PipelineFiles, selected string) {
	q := listWorkflowRef(ctx, pipelineSiteOf(ctx))
	q.Set("ref_type", ref.Type)
	q.Set("ref", ref.Name)
	if selected != "" {
		q.Set("file", selected)
	}
	rows := make([]nodeFileRow, 0, len(files.Nodes))
	for _, n := range files.Nodes {
		r := nodeFileRow{NodeFileSummary: n, Link: pipelineSiteOf(ctx).Page("/"+util.PathEscapeSegments(n.Path), q)}
		switch {
		case n.Broken:
			r.Text = ctx.Locale.TrString("repo.pipelines_builder_broken")
		case files.UsesUnknown:
			r.Text = ctx.Locale.TrString("repo.pipelines_builder_node_used_unknown", n.Kind, n.UsedBy)
		case n.UsedBy == 0:
			r.Text = ctx.Locale.TrString("repo.pipelines_builder_node_used_none", n.Kind)
		default:
			r.Text = string(ctx.Locale.TrN(n.UsedBy, "repo.pipelines_builder_node_used_1", "repo.pipelines_builder_node_used_n", n.Kind, n.UsedBy))
		}
		rows = append(rows, r)
	}
	ctx.Data["NodeFileRows"] = rows
	var parts []string
	if pipelineEditingFor(ctx, ref, "").ReadOnly != "" {
		parts = append(parts, ctx.Locale.TrString("repo.pipelines_builder_node_files", files.NodeFiles))
	} else {
		for _, c := range files.NodeKindCounts() {
			parts = append(parts, string(ctx.Locale.TrN(c.Count, "repo.pipelines_builder_node_count_"+string(c.Kind)+"_1", "repo.pipelines_builder_node_count_"+string(c.Kind)+"_n", c.Count)))
		}
		if len(parts) > 0 {
			parts = []string{ctx.Locale.TrString("repo.pipelines_builder_node_counts", strings.Join(parts, " · "))}
		}
		if n := files.BrokenNodeFiles(); n > 0 {
			parts = append(parts, ctx.Locale.TrString("repo.pipelines_builder_node_broken", n))
		}
	}
	if len(files.Nodes) < files.NodeFiles {
		parts = append(parts, ctx.Locale.TrString("repo.pipelines_builder_node_first", len(files.Nodes), files.NodeFiles))
	}
	ctx.Data["NodeFilesSummary"] = strings.Join(parts, " · ")
}

// PipelineNode is one node of a pipeline file: its form, which code writers edit on a branch, and its last run.
func PipelineNode(ctx *context.Context, file, id string) {
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	if file, ok = pipelineFileParam(ctx, file); !ok {
		return
	}
	listFile := file
	if site := pipelineSiteOf(ctx); site.Workflows {
		entry, ok := activeWorkflowEntry(ctx, site, ref, file)
		if !ok {
			return
		}
		listFile = ""
		ctx.Data["ListWorkflow"] = entry
	} else {
		ctx.Data["ListFile"] = file
	}
	view, ok := readPipelineFileView(ctx, pipelineSiteOf(ctx), ref, file, nil, 0, nil)
	if !ok {
		return
	}
	draftOnly := view.Missing && pipelineEditingFor(ctx, ref, file).ReadOnly == "" // a file only the writer's changeset has
	if view.Graph == nil && !draftOnly {
		ctx.NotFound(nil)
		return
	}
	var node *pipeline.Node
	if view.Graph != nil {
		for i := range view.Graph.Nodes {
			if view.Graph.Nodes[i].ID == id {
				node = &view.Graph.Nodes[i]
			}
		}
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	setPipelineRef(ctx, ref)
	ctx.Data["PipelineFile"] = view
	if !setPageList(ctx, listFile) {
		return
	}
	if node == nil { // a node added in a writer's draft: the form takes it from the draft
		if !pipeline.IsNodeID(id) || pipelineEditingFor(ctx, ref, file).ReadOnly != "" {
			ctx.NotFound(nil)
			return
		}
		ctx.Data["PipelineNode"] = &pipeline.Node{ID: id}
		if setNodeEditor(ctx, ref, view, id, nil) {
			ctx.HTML(http.StatusOK, tplPipelineNode)
		}
		return
	}
	ctx.Data["PipelineNode"] = node
	ctx.Data["PipelineNodeYAML"] = node.Source(view.Content)
	if ctx.FormString("part") == "last-run" { // the Last run panel alone, which the page reloads while the node runs
		if setNodeLastRun(ctx, ref, view, node) {
			ctx.HTML(http.StatusOK, tplPipelineNodeSide)
		}
		return
	}
	if !setNodeEditor(ctx, ref, view, id, node) || !setNodeRunAs(ctx, ref, file, node) || !setNodeLastRun(ctx, ref, view, node) || !setNodeTest(ctx, ref, file, node) {
		return
	}
	ctx.HTML(http.StatusOK, tplPipelineNode)
}

// nodeRunAsHolder is a person whose Run as OK the node has, and whether it's for the version on the page.
type nodeRunAsHolder struct {
	User        *user_model.User
	ThisVersion bool
}

// setNodeRunAs fills the node page's Runs as card, for a node that runs as a person: who its when-no-starter names,
// whose Run as OK it has on the page's branch (or tags), and whether the viewer, writing the CI repo's code, may give
// or remove one.
func setNodeRunAs(ctx *context.Context, ref anorak_service.PipelineRef, file string, node *pipeline.Node) bool {
	if !pipeline.TakesRunAs(node.RunKind()) {
		return true
	}
	ciRepo := pipelineSiteOf(ctx).Repo
	def, err := anorak_service.ReadNodeDefinition(ctx, ciRepo, ref.Commit, file, node.ID)
	if err != nil {
		def = &pipeline.NodeDefinition{} // a node whose files don't read can't be OKed: the page says why elsewhere
	}
	onType, on := anorak_service.RunAsRef(ciRepo, ref)
	oks, err := anorak_model.ListNodeRunAsOKs(ctx, ciRepo.ID, onType, on, file, node.ID)
	if err != nil {
		ctx.ServerError("ListNodeRunAsOKs", err)
		return false
	}
	var holders []nodeRunAsHolder
	doerCurrent := false
	for _, ok := range oks {
		u, err := user_model.GetUserByID(ctx, ok.UserID)
		if user_model.IsErrUserNotExist(err) {
			continue
		} else if err != nil {
			ctx.ServerError("GetUserByID", err)
			return false
		}
		this := def.Hash != "" && ok.Hash == def.Hash
		holders = append(holders, nodeRunAsHolder{User: u, ThisVersion: this})
		doerCurrent = doerCurrent || this && ctx.Doer != nil && u.ID == ctx.Doer.ID
	}
	ctx.Data["NodeRunsAs"] = true
	ctx.Data["NodeWhenNoStarter"] = def.WhenNoStarter
	ctx.Data["NodeRunAsHolders"] = holders
	ctx.Data["NodeRunAsCanOK"] = ctx.Doer != nil && pipelineSiteOf(ctx).Perm.CanWrite(unit.TypeCode) && def.Hash != "" && !doerCurrent
	ctx.Data["NodeRunAsCanRemove"] = ctx.Doer != nil && pipelineSiteOf(ctx).Perm.CanWrite(unit.TypeCode)
	ctx.Data["NodeRunAsCommit"] = ref.Commit
	site := pipelineSiteOf(ctx)
	link := fmt.Sprintf("%s?ref_type=%s&ref=%s&file=%s&node=%s", site.Post("node/run-as"),
		url.QueryEscape(ref.Type), url.QueryEscape(ref.Name), url.QueryEscape(file), url.QueryEscape(node.ID))
	if site.Code != nil {
		link += "&from=" + strconv.FormatInt(site.Code.ID, 10) // back to the code repo's page after the post
	}
	ctx.Data["NodeRunAsLink"] = link
	personal, err := anorak_service.NodePersonalMCPServers(ctx, ctx.Doer, ciRepo, ref.Commit, file, node.ID)
	if err != nil {
		ctx.ServerError("NodePersonalMCPServers", err)
		return false
	}
	lines := make([]nodePersonalMCPLine, 0, len(personal))
	var names []string
	for _, p := range personal {
		l := nodePersonalMCPLine{NodePersonalMCP: p}
		connect := map[string]string{"url": p.URL, "name": p.Server}
		switch {
		case p.FileApp && site.Code != nil:
			connect["ci_repo_id"], connect["server"], connect["code_repo_id"] = strconv.FormatInt(ciRepo.ID, 10), p.Server, strconv.FormatInt(site.Code.ID, 10)
		case p.FileApp: // the app's secret is a code repo's: connect from one of its tabs, or with an app of their own in Settings
			connect = nil
		}
		if connect != nil {
			b, err := json.Marshal(connect)
			if err != nil {
				ctx.ServerError("json.Marshal", err)
				return false
			}
			l.Connect = string(b)
		}
		lines = append(lines, l)
		names = append(names, p.Server)
	}
	ctx.Data["NodePersonalMCP"] = lines
	ctx.Data["NodePersonalMCPNames"] = strings.Join(names, ", ")
	return true
}

// nodePersonalMCPLine is a sign-in: person server on the Runs as card, with Connect's form as JSON, "" when the viewer
// connects it from Settings.
type nodePersonalMCPLine struct {
	anorak_service.NodePersonalMCP
	Connect string
}

// PipelineNodeRunAsPost gives the doer's Run as OK for the node as it is at the page's ref, or with remove, removes
// that person's OK there. Only those who write the CI repo's code get here.
func PipelineNodeRunAsPost(ctx *context.Context) {
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		ctx.NotFound(nil)
		return
	}
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	file, ok := pipelineFileParam(ctx, ctx.FormString("file"))
	if !ok {
		return
	}
	nodeID := ctx.FormString("node")
	ciRepo := pipelineSiteOf(ctx).Repo
	page, ok := runAsReturnPage(ctx, ciRepo, ref, file, nodeID)
	if !ok {
		return
	}
	if remove := ctx.FormInt64("remove"); remove != 0 {
		onType, on := anorak_service.RunAsRef(ciRepo, ref)
		if remove != ctx.Doer.ID && !canRemoveRunAsOKs(ctx, ciRepo, onType, on) {
			return
		}
		holder, err := anorak_model.GetNodeRunAsOK(ctx, ciRepo.ID, onType, on, file, nodeID, remove)
		if err != nil {
			ctx.ServerError("GetNodeRunAsOK", err)
			return
		}
		if holder != nil {
			if err := anorak_model.DeleteNodeRunAsOK(ctx, holder.ID); err != nil {
				ctx.ServerError("DeleteNodeRunAsOK", err)
				return
			}
		}
		ctx.Flash.Success(ctx.Tr("repo.pipelines_node_run_as_removed"))
		ctx.Redirect(page)
		return
	}
	g, _, _, err := anorak_service.ReadPipelineGraph(ctx, ciRepo, ref.Commit, file)
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("ReadPipelineGraph", err)
		return
	}
	if g == nil || !slices.ContainsFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == nodeID && pipeline.TakesRunAs(n.RunKind()) }) {
		ctx.NotFound(nil)
		return
	}
	err = anorak_service.OKNodeRunAs(ctx, ctx.Doer, ciRepo, ref.Type, ref.Name, ctx.FormString("commit"), file, nodeID) // the version the page showed
	if errors.Is(err, anorak_service.ErrRunAsRefMoved) {
		ctx.Flash.Error(ctx.Tr("repo.pipelines_node_run_as_moved"))
		ctx.Redirect(page)
		return
	} else if errors.Is(err, util.ErrNotExist) || errors.Is(err, pipeline.ErrBadDefinition) {
		ctx.Flash.Error(ctx.Tr("repo.pipelines_node_run_as_unreadable", err.Error()))
		ctx.Redirect(page)
		return
	} else if errors.Is(err, util.ErrPermissionDenied) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("OKNodeRunAs", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.pipelines_node_run_as_saved"))
	ctx.Redirect(page)
}

// runAsReturnPage is the node page a Run as post returns to: the CI repo's, or with from=, the page of a code repo that
// links the CI repo and the doer can read, so the redirect names no repo they can't see. Only an ID comes in, so the
// post never redirects to an address it was handed.
func runAsReturnPage(ctx *context.Context, ciRepo *repo_model.Repository, ref anorak_service.PipelineRef, file, node string) (string, bool) {
	site, ok := returnSite(ctx, ciRepo)
	if !ok {
		return "", false
	}
	return site.NodeLink(ref.Type, ref.Name, file, node, 0), true
}

// returnSite is the site a post to the CI repo goes back to: the code repo page in ?from= when it links the CI repo and
// the doer reads its code, else the CI repo's own.
func returnSite(ctx *context.Context, ciRepo *repo_model.Repository) (*pipelineSite, bool) {
	site := pipelineSiteOf(ctx)
	if from := ctx.FormInt64("from"); from != 0 {
		linked, err := anorak_model.IsCIReachable(ctx, from, ciRepo.ID)
		if err != nil {
			ctx.ServerError("IsCIReachable", err)
			return nil, false
		}
		if linked {
			code, err := repo_model.GetRepositoryByID(ctx, from)
			if err != nil {
				ctx.ServerError("GetRepositoryByID", err)
				return nil, false
			}
			perm, err := access_model.GetDoerRepoPermission(ctx, code, ctx.Doer)
			if err != nil {
				ctx.ServerError("GetDoerRepoPermission", err)
				return nil, false
			}
			if perm.CanRead(unit.TypeCode) {
				site = &pipelineSite{Repo: ciRepo, Link: code.Link() + "/pipelines", CI: ciRepo.FullName(), Code: code}
			}
		}
	}
	return site, true
}

// setNodeLastRun fills the node page's Last run panel: from ?run= (the trace's link, checked again on every request:
// the CI repo's own non-debug run of this file at this commit, in a code repo the viewer can read, the page's own on a
// code repo), else the file's last run the viewer may see. Inputs, outputs and the log need Actions read on that code repo.
func setNodeLastRun(ctx *context.Context, ref anorak_service.PipelineRef, view *pipelineFileView, node *pipeline.Node) bool {
	file := view.Path
	site := pipelineSiteOf(ctx)
	if site.Workflows {
		return setWorkflowNodeLastRun(ctx, site, ref, file, node)
	}
	var fr *anorak_service.PipelineFileRuns
	draftBranch := site.draftRunsBranch(ctx, ref)
	id := ctx.FormInt64("run")
	var err error
	switch {
	case draftBranch != "" && id != 0:
		fr, err = anorak_service.PickedDraftRun(ctx, ctx.Doer, site.Repo, site.Code, file, draftBranch, id)
	case draftBranch != "": // the doer's newest try from the draft, as Details lists it
		var shown []*anorak_service.PipelineFileRuns
		if shown, err = anorak_service.ListDraftRuns(ctx, ctx.Doer, site.Repo, site.Code, file, draftBranch); err == nil && len(shown) > 0 {
			fr = shown[0]
		}
	case id != 0:
		fr, err = anorak_service.PickedPipelineRun(ctx, ctx.Doer, site.Repo, site.Code, file, id) // Show on graph's rule, draft runs included
		if err == nil && fr.LastRun.CICommitSHA != ref.Commit {
			err = util.ErrNotExist
		}
	default:
		var runs map[string]*anorak_service.PipelineFileRuns
		if runs, err = anorak_service.ListPipelineFileRuns(ctx, ctx.Doer, site.Repo, site.Code, []string{file}); err == nil {
			fr = runs[file]
		}
	}
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return false
	} else if err != nil {
		ctx.ServerError("node last run", err)
		return false
	}
	if fr == nil || fr.LastRun == nil {
		return true
	}
	run, repo, readActions := fr.LastRun, fr.LastRunRepo, fr.ReadActions
	ctx.Data["NodeRunLink"], ctx.Data["NodeRunNumber"] = fmt.Sprintf("%s/triggers/runs/%d", repo.Link(), run.ID), run.ID
	same := run.CICommitSHA == ref.Commit
	if !same && draftBranch != "" { // a try of the draft's earlier save: its jobs are this node's when the node is as it ran
		since, ok, err := anorak_service.RunNodeChanges(ctx, site.Repo, run.CICommitSHA, file, view.Content)
		if err != nil {
			ctx.ServerError("RunNodeChanges", err)
			return false
		}
		same = ok && since[node.ID] == ""
	}
	if !same { // its jobs follow another version of the file: link to that one rather than mix them
		ctx.Data["NodeRunElsewhere"] = site.NodeLink("commit", run.CICommitSHA, file, node.ID, run.ID)
		ctx.Data["NodeRunRun"] = run
		return true
	}
	actionRun, err := anorak_service.RunActionRun(ctx, run)
	if err != nil {
		ctx.ServerError("RunActionRun", err)
		return false
	} else if actionRun == nil {
		if !run.Status.IsDone() { // Actions is still to make its run
			ctx.Data["NodeRunStarting"], ctx.Data["NodeRunRefresh"] = true, lastRunPart(ctx, "run", run.ID)
		}
		return true
	}
	nodeRun, err := anorak_service.GetNodeRun(ctx, actionRun, node.ID, readActions)
	if err != nil {
		ctx.ServerError("GetNodeRun", err)
		return false
	}
	ctx.Data["NodeRun"], ctx.Data["NodeRunRun"], ctx.Data["NodeRunRepo"] = nodeRun, run, repo
	if !run.Status.IsDone() && nodeRunLive(nodeRun) {
		ctx.Data["NodeRunStarting"], ctx.Data["NodeRunRefresh"] = nodeRun == nil, lastRunPart(ctx, "run", run.ID)
	}
	if readActions && node.Kind == pipeline.KindApproval {
		return setNodeApproval(ctx, actionRun, repo, node.ID)
	}
	return true
}

// setNodeApproval gives an approval node's Last run panel its approval card, whose form posts to the code repo's
// Actions job, which checks everything again.
func setNodeApproval(ctx *context.Context, actionRun *actions_model.ActionRun, repo *repo_model.Repository, nodeID string) bool {
	a, job, err := anorak_service.NodeApprovalOf(ctx, actionRun, nodeID)
	if err != nil {
		ctx.ServerError("NodeApprovalOf", err)
		return false
	} else if a == nil {
		return true
	}
	v, err := anorak_service.ViewApproval(ctx, a, repo, ctx.Doer)
	if err != nil {
		ctx.ServerError("ViewApproval", err)
		return false
	}
	ctx.Data["NodeApproval"] = v
	ctx.Data["NodeApprovalLink"] = fmt.Sprintf("%s/actions/runs/%d/jobs/%d/approval", repo.Link(), actionRun.ID, job.ID)
	ctx.Data["NodeApprovalBack"] = nodePageURI(ctx)
	return true
}

// setLastRunTrace gives Show last run the file as it was at its last run's CI commit, with each node's status. A viewer
// who can't read Actions in the run's code repo gets the statuses alone, no job IDs. When the file at that commit can't
// be read or the run has no Actions run yet, the button stays hidden and the sub line says why.
func setLastRunTrace(ctx *context.Context, file string, fr *anorak_service.PipelineFileRuns) bool {
	run := fr.LastRun
	if run == nil {
		return true
	}
	site := pipelineSiteOf(ctx)
	live := run.Status == anorak_model.RunRunning && (site.Code == nil || run.RepoID == site.Code.ID) // the trace endpoint takes only the code repo's own runs there
	content, err := anorak_service.ReadPipelineSource(ctx, pipelineSiteOf(ctx).Repo, run.CICommitSHA, file)
	if errors.Is(err, util.ErrNotExist) || errors.Is(err, anorak_service.ErrPipelineFileTooLarge) || err == nil && len(content) == 0 {
		ctx.Data["TraceUnavailable"] = run.ID
		return true
	} else if err != nil {
		ctx.ServerError("ReadPipelineSource", err)
		return false
	}
	g, err := pipeline.ParseGraph(file, content)
	if err != nil {
		ctx.Data["TraceUnavailable"] = run.ID
		return true
	}
	statuses, err := traceStatuses(ctx, fr)
	if err != nil {
		ctx.ServerError("traceStatuses", err)
		return false
	} else if statuses == nil && !live {
		ctx.Data["TraceUnavailable"] = run.ID
		return true
	} else if statuses == nil {
		statuses = map[string]anorak_service.NodeRunStatus{} // its Actions run is still to come; the poll picks it up
	}
	start := map[string]any{"graph": g, "errors": comingNodes(g), "startedBy": len(fr.Triggers)}
	if run.Draft { // no trigger started it: the person trying their draft did
		_, by, err := user_model.GetPossibleUserByID(ctx, run.TriggerUserID)
		if err != nil {
			ctx.ServerError("GetPossibleUserByID", err)
			return false
		}
		start["startedBy"], start["startedByName"] = 0, ctx.Locale.TrString("repo.pipelines_builder_draft_run_by", by.Name)
	}
	graph, err := json.Marshal(start)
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
	ctx.Data["TraceNodeLink"] = site.NodeLink("commit", run.CICommitSHA, file, "{node}", run.ID)
	if live {
		ctx.Data["TraceLive"] = site.Page("/trace", url.Values{"file": {file}, "run": {strconv.FormatInt(run.ID, 10)}})
		ctx.Data["TraceLiveIntervalMs"] = shared_actions.RefreshIntervalMs(true)
	}
	return true
}

// traceStatuses is each node's status in fr's last run, without job IDs when the viewer can't read Actions in the run's
// code repo; nil when the run has no Actions run yet.
func traceStatuses(ctx *context.Context, fr *anorak_service.PipelineFileRuns) (map[string]anorak_service.NodeRunStatus, error) {
	actionRun, err := anorak_service.RunActionRun(ctx, fr.LastRun)
	if err != nil || actionRun == nil {
		return nil, err
	}
	statuses, err := anorak_service.RunNodeStatuses(ctx, actionRun)
	if err != nil {
		return nil, err
	}
	if !fr.ReadActions {
		for id, s := range statuses {
			statuses[id] = anorak_service.NodeRunStatus{Status: s.Status, Secs: s.Secs}
		}
	}
	return statuses, nil
}

// PipelineTraceJSON answers the live trace's poll on Files: the run's node statuses and whether it has ended. The run
// passes the same checks as Files' run=; anything else is a 404, the same for a missing and a hidden run.
func PipelineTraceJSON(ctx *context.Context) {
	if file := ctx.FormString("file"); anorak_service.IsWorkflowFilePath(file) {
		workflowTraceJSON(ctx, file)
		return
	}
	site := pipelineSiteOf(ctx)
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		code, _, ok := codePipelineSite(ctx)
		if !ok {
			return
		} else if code == nil {
			ctx.JSONErrorNotFound()
			return
		}
		site = code
	}
	file := ctx.FormString("file")
	if path.Clean(file) != file || !pipeline.IsPipelinePath(file) {
		ctx.JSONErrorNotFound()
		return
	}
	fr, err := anorak_service.PickedPipelineRun(ctx, ctx.Doer, site.Repo, site.Code, file, ctx.FormInt64("run"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("PickedPipelineRun", err)
		return
	}
	statuses, err := traceStatuses(ctx, fr)
	if err != nil {
		ctx.ServerError("traceStatuses", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"done": fr.LastRun.Status.IsDone(), "statuses": util.Iif(statuses == nil, map[string]anorak_service.NodeRunStatus{}, statuses)})
}

// toolComing reports whether a tool node calls a tool of the set that isn't built yet.
func toolComing(n pipeline.Node) bool {
	i := slices.IndexFunc(n.With, func(e pipeline.Entry) bool { return e.Key == "tool" })
	if i < 0 {
		return false
	}
	t, ok := pipeline.LookupTool(n.With[i].Value.Scalar)
	return ok && !t.Implemented
}

// canRemoveRunAsOKs reports whether the doer may remove other people's Run as OKs on a branch, or among the tags: in a
// store where they only save drafts, on their own branches only (the route checked code write).
func canRemoveRunAsOKs(ctx *context.Context, ciRepo *repo_model.Repository, onType, on string) bool {
	ref := git.RefNameFromTag(on)
	if onType == anorak_model.RunAsOnBranch {
		ref = git.RefNameFromBranch(on)
	}
	ok, err := ctx.Repo.Permission.CanWriteRef(ctx, ciRepo.ID, ctx.Doer, ref)
	if err != nil {
		ctx.ServerError("CanWriteRef", err)
		return false
	}
	if !ok {
		ctx.HTTPError(http.StatusForbidden, ctx.Locale.TrString("repo.pipelines_node_run_as_remove_others"))
	}
	return ok
}

// setFileVersion gives a pipeline's page on production or one of the doer's drafts its chip: the newest version that changed
// the file, which opens History on it.
func setFileVersion(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string) {
	if ref.Type != "branch" || site.Workflows {
		return
	}
	if ref.Name != site.Repo.DefaultBranch && (ctx.Doer == nil || site.draftShown(ctx, ref) == nil) {
		return
	}
	v, err := anorak_service.FileVersion(ctx, site.Repo, file)
	if err != nil {
		log.Error("FileVersion(%s, %s): %v", site.Repo.FullName(), file, err)
		return
	} else if v == nil {
		return
	}
	ctx.Data["FileVersion"] = map[string]any{"Number": v.Number, "Link": site.Link + "/history?file=" + url.QueryEscape(file)}
}

// setPipelineTraceSince is setTraceSince for a pipeline file's run: an unchanged node's page here shows the run's jobs
// on the doer's draft, or when the run is of this very commit.
func setPipelineTraceSince(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, view *pipelineFileView, run *anorak_model.Run) bool {
	if run == nil {
		return true
	}
	link := ""
	if onDraft, _ := ctx.Data["DraftRunsPage"].(bool); onDraft || run.CICommitSHA == ref.Commit {
		link = site.NodeLink(ref.Type, ref.Name, view.Path, "{node}", run.ID)
	}
	return setTraceSince(ctx, site, view, run.CICommitSHA, link)
}

// setTraceSince lets an editable canvas draw its run's results on the version it edits: the nodes edited or added since
// the run at runCommit, which the canvas's edits compare with too, and runNodeLink, an unchanged node's page here with
// the run. Without the nodes, as when the file was elsewhere then, the canvas draws the version that ran instead.
func setTraceSince(ctx *context.Context, site *pipelineSite, view *pipelineFileView, runCommit, runNodeLink string) bool {
	if editable, _ := ctx.Data["CanvasEditable"].(bool); !editable || ctx.Data["TraceGraphJSON"] == nil {
		return true
	}
	ctx.Data["TraceCommit"] = runCommit
	since, ok, err := anorak_service.RunNodeChanges(ctx, site.Repo, runCommit, view.Path, view.Content)
	if err != nil {
		ctx.ServerError("RunNodeChanges", err)
		return false
	} else if !ok {
		return true
	}
	b, err := json.Marshal(since)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["TraceSince"], ctx.Data["TraceRunNodeLink"] = string(b), runNodeLink
	return true
}

// lastRunPart is the node page's Last run panel alone, its run pinned by param, which the page reloads while it runs.
func lastRunPart(ctx *context.Context, param string, id int64) string {
	q := ctx.Req.URL.Query()
	q.Set(param, strconv.FormatInt(id, 10))
	q.Set("part", "last-run")
	return ctx.Req.URL.EscapedPath() + "?" + q.Encode()
}

// nodePageURI is the node page's own address, also when only its Last run panel was asked for.
func nodePageURI(ctx *context.Context) string {
	q := ctx.Req.URL.Query()
	if !q.Has("part") {
		return ctx.Req.URL.RequestURI()
	}
	q.Del("part")
	return ctx.Req.URL.EscapedPath() + "?" + q.Encode()
}

// nodeRunLive reports whether a node's jobs may still change: one is running, waits or hasn't started, or none is made yet.
func nodeRunLive(nr *anorak_service.NodeRun) bool {
	return nr == nil || slices.ContainsFunc(nr.Jobs, func(j anorak_service.NodeRunJob) bool {
		return j.Status == "run" || j.Status == "wait" || j.Status == "pend"
	})
}
