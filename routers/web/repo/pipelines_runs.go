// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/base"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/routers/web/repo/actions"
	shared_actions "gitea.dev/routers/web/shared/actions"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

const (
	tplPipelineRuns     templates.TplName = "repo/pipelines/runs"
	tplPipelineRunsList templates.TplName = "repo/pipelines/runs_list"
)

// pipelineRefLabel names a run's ref: its branch or tag, or #<index> for a pull request.
func pipelineRefLabel(ref git.RefName) string {
	if ref.IsPull() {
		return "#" + ref.ShortName()
	}
	return ref.ShortName()
}

// runsRow is one row of Pipelines › Runs, a workflow run or a trigger run.
type runsRow struct {
	Key        string // the row's element ID, kind and ID
	Status     string // one of anorak_service.RunsPageStatuses
	Title      string
	Number     int64 // the Actions run's index, or the trigger run's ID
	Event      string
	RefLabel   string
	StartedBy  *user_model.User
	Workflow   bool
	Tag        string // a pipeline repo's code repo, for a trigger run
	File       string // the workflow file, or trigger → pipeline file
	Why        string // why a trigger run started nothing
	Created    timeutil.TimeStamp
	Duration   time.Duration
	Link       string
	GraphLink  string // Show on graph, for a single-file trigger run whose file the viewer can open
	Debug      bool
	Draft      bool                     // Try draft's run, tagged so instead of Debug
	UpdateTry  bool                     // Try it first's run, tagged so instead of Debug
	ActionRun  *actions_model.ActionRun // the row's Actions run, for its ⋯ menu; a trigger run's deciding one
	CanCancel  bool
	CanDelete  bool
	WaitReason string // why a workflow run waits, as the Actions list says
}

// runsPage is a Runs page's request: its rows' options and filters.
type runsPage struct {
	opts    anorak_service.RunsPageOptions
	repos   map[int64]*repo_model.Repository // a pipeline repo's readable code repos
	perms   map[int64]access_model.Permission
	visible []int64
}

// readRunsPage reads the page's filters, and on a pipeline repo which code repos' runs the viewer sees.
func readRunsPage(ctx *context.Context) (*runsPage, bool) {
	isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
	p := &runsPage{opts: anorak_service.RunsPageOptions{
		RepoID:       ctx.Repo.Repository.ID,
		PipelineRepo: isCI,
		Workflows:    setting.Actions.Enabled && ctx.Repo.Permission.CanRead(unit.TypeActions),
		File:         ctx.FormTrim("file"),
		TriggerID:    ctx.FormInt64("trigger"),
		FromRepoID:   ctx.FormInt64("from"),
		Ref:          ctx.FormTrim("ref"),
		Query:        ctx.FormTrim("q"),
		ActorID:      ctx.FormInt64("actor"),
		Page:         max(ctx.FormInt("page"), 1),
		PageSize:     convert.ToCorrectPageSize(ctx.FormInt("limit")),
	}}
	if status := ctx.FormString("status"); slices.Contains(anorak_service.RunsPageStatuses, status) {
		p.opts.Status = status
	}
	if isCI {
		var err error
		if p.repos, p.perms, p.visible, err = anorak_service.RunsPageCodeRepos(ctx, ctx.Doer, ctx.Repo.Repository); err != nil {
			ctx.ServerError("RunsPageCodeRepos", err)
			return nil, false
		}
		p.opts.TriggerRepoIDs = p.visible
	}
	return p, true
}

// PipelinesRuns is the Pipelines tab's Runs page: the repo's workflow runs and trigger runs in one list, newest first.
// Code readers see the trigger runs, Actions readers both; a pipeline repo shows the runs of its files from code repos
// the viewer can read.
func PipelinesRuns(ctx *context.Context) {
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) && !ctx.Repo.Permission.CanRead(unit.TypeActions) {
		ctx.NotFound(nil)
		return
	}
	p, ok := readRunsPage(ctx)
	if !ok {
		return
	}
	if ctx.Req.Form.Has("run_ids") || ctx.Req.Form.Has("trigger_run_ids") {
		rows, err := anorak_service.RefreshRunsPage(ctx, p.opts, ctx.FormStringInt64s("run_ids"), ctx.FormStringInt64s("trigger_run_ids"))
		if err != nil {
			ctx.ServerError("RefreshRunsPage", err)
			return
		}
		if setRunsRows(ctx, p, rows) {
			ctx.HTML(http.StatusOK, tplPipelineRunsList)
		}
		return
	}

	ctx.Data["Title"] = ctx.Tr("repo.pipelines_runs")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesRuns) {
		return
	}
	limited := anorak_service.RunsPageTooDeep(p.opts.Page, p.opts.PageSize)
	rows, total, err := anorak_service.ListRunsPage(ctx, p.opts)
	if err != nil {
		ctx.ServerError("ListRunsPage", err)
		return
	}
	if !setRunsRows(ctx, p, rows) || !setRunsFilters(ctx, p) {
		return
	}
	ctx.Data["RunsTooDeep"] = limited
	pager := context.NewPagerBuilder(ctx).TotalCount(min(total, int64(anorak_service.MaxRunsPageRows))).PerPageLimit(p.opts.PageSize).CurPage(p.opts.Page).Build()
	ctx.Data["Page"] = pager
	ctx.HTML(http.StatusOK, tplPipelineRuns)
}

// setRunsRows turns the page's runs into rows, with their links, and the refresh that re-reads those still going.
func setRunsRows(ctx *context.Context, p *runsPage, page []*anorak_service.RunsPageRow) bool {
	var runs []*anorak_model.Run
	var actionRuns actions_model.RunList
	for _, r := range page {
		if r.Run != nil {
			runs = append(runs, r.Run)
		} else {
			r.ActionRun.Repo = ctx.Repo.Repository
			actionRuns = append(actionRuns, r.ActionRun)
		}
	}
	if err := actionRuns.LoadTriggerUser(ctx); err != nil {
		ctx.ServerError("LoadTriggerUser", err)
		return false
	}
	waiting, err := anorak_service.RunsAwaitingApproval(ctx, page)
	if err != nil {
		ctx.ServerError("RunsAwaitingApproval", err)
		return false
	}
	runActions, ok := triggerRunsActions(ctx, p, runs)
	if !ok {
		return false
	}
	runIDs := make([]int64, 0, len(runs))
	for _, r := range runs {
		runIDs = append(runIDs, r.ID)
	}
	started, err := anorak_service.RunsStartedActions(ctx, runIDs)
	if err != nil {
		ctx.ServerError("RunsStartedActions", err)
		return false
	}
	graphSites, ok := runsGraphSites(ctx, runs)
	if !ok {
		return false
	}
	waitReasons, ok := actions.RunWaitReasons(ctx, actionRuns)
	if !ok {
		return false
	}

	users := map[int64]*user_model.User{}
	rows := make([]*runsRow, 0, len(page))
	var workflowIDs, triggerIDs []int64
	active := false
	for _, pr := range page {
		row := &runsRow{Status: anorak_service.RunsPageStatus(pr, waiting)}
		if ar := pr.ActionRun; ar != nil {
			row.Key, row.Workflow, row.ActionRun = "wf-"+strconv.FormatInt(ar.ID, 10), true, ar
			row.Title, row.Number, row.Event, row.StartedBy = ar.Title, ar.Index, runEventName(ctx, ar.TriggerEvent), ar.TriggerUser
			row.RefLabel, row.File, row.Created, row.Duration = ar.PrettyRef(), ar.WorkflowID, ar.Created, ar.Duration()
			row.Link, row.WaitReason = ar.Link(), waitReasons[ar.ID]
			row.GraphLink = workflowGraphLink(ctx, ar)
			canWrite := ctx.Repo.Permission.CanWrite(unit.TypeActions)
			row.CanCancel, row.CanDelete = canWrite && !ar.Status.IsDone(), canWrite && ar.Status.IsDone()
			workflowIDs, active = append(workflowIDs, ar.ID), active || !ar.Status.IsDone()
		} else {
			run := pr.Run
			row.Key, row.Title, row.Number, row.Event, row.Debug = "tr-"+strconv.FormatInt(run.ID, 10), run.Title, run.ID, runEventName(ctx, run.TriggerEvent), run.Debug
			row.Draft, row.UpdateTry = run.Draft, run.UpdateTry
			a := runActions[run.ID]
			row.RefLabel, row.Created, row.Link, row.ActionRun = pipelineRefLabel(git.RefName(run.Ref)), run.CreatedUnix, a.Link, a.ActionRun
			row.CanCancel, row.CanDelete = a.CanCancel, a.CanDelete
			row.File = runFileLabel(run, p.opts.PipelineRepo)
			if p.opts.PipelineRepo {
				row.Tag = p.repos[run.RepoID].FullName()
			}
			switch {
			case !started[run.ID] && run.Message != "":
				row.Why = run.Message
				if !p.opts.PipelineRepo {
					row.File = run.TriggerName
				}
			case started[run.ID]: // a run with no Actions run has nothing to draw
				row.GraphLink = graphSites[run.ID]
			}
			end := util.Iif(run.Status.IsDone(), run.UpdatedUnix.AsTime(), time.Now())
			row.Duration = end.Sub(run.CreatedUnix.AsTime()).Round(time.Second)
			if run.TriggerUserID != 0 {
				if _, ok := users[run.TriggerUserID]; !ok {
					_, users[run.TriggerUserID], _ = user_model.GetPossibleUserByID(ctx, run.TriggerUserID)
				}
				row.StartedBy = users[run.TriggerUserID]
			}
			triggerIDs, active = append(triggerIDs, run.ID), active || !run.Status.IsDone()
		}
		rows = append(rows, row)
	}
	ctx.Data["Runs"] = rows
	interval := shared_actions.RefreshIntervalMs(active)
	if !active {
		interval = 0
	}
	ctx.Data["RefreshIntervalMs"] = interval
	q := ctx.Req.URL.Query()
	q.Del("page")
	q.Del("limit")
	q.Set("run_ids", strings.Join(base.Int64sToStrings(workflowIDs), ",")) // the page's own rows, never new ones, so the list stays where the reader is
	q.Set("trigger_run_ids", strings.Join(base.Int64sToStrings(triggerIDs), ","))
	ctx.Data["RefreshLink"] = setting.AppSubURL + ctx.Req.URL.EscapedPath() + "?" + q.Encode()
	return true
}

// runsFileOption is one choice of the Runs page's file filter.
type runsFileOption struct {
	Value, Label string
	Trigger      bool
}

// setRunsFilters fills the filter row: file or trigger (a code repo) or file and started-from repo (a pipeline repo),
// status, branch or tag, search, and a chip for an old link's actor.
func setRunsFilters(ctx *context.Context, p *runsPage) bool {
	workflows, pipelines, err := anorak_service.RunsPageFiles(ctx, p.opts)
	if err != nil {
		ctx.ServerError("RunsPageFiles", err)
		return false
	}
	files := make([]runsFileOption, 0, len(workflows)+len(pipelines))
	for _, f := range pipelines {
		files = append(files, runsFileOption{Value: f, Label: f})
	}
	for _, f := range workflows {
		files = append(files, runsFileOption{Value: f, Label: f})
	}
	if f := p.opts.File; f != "" && !slices.ContainsFunc(files, func(o runsFileOption) bool { return o.Value == f }) {
		files = append(files, runsFileOption{Value: f, Label: f}) // a file with no runs yet, from its Files page
	}
	ctx.Data["RunsFiles"] = files
	if p.opts.PipelineRepo {
		from := make([]*repo_model.Repository, 0, len(p.visible))
		for _, id := range p.visible {
			from = append(from, p.repos[id])
		}
		slices.SortFunc(from, func(a, b *repo_model.Repository) int {
			return strings.Compare(strings.ToLower(a.FullName()), strings.ToLower(b.FullName()))
		})
		ctx.Data["RunsFromRepos"] = from
		if r := p.repos[p.opts.FromRepoID]; r != nil {
			ctx.Data["RunsFromLabel"] = r.FullName()
		}
	} else {
		triggers, err := anorak_service.ListTriggers(ctx, ctx.Repo.Repository)
		if err != nil {
			ctx.ServerError("ListTriggers", err)
			return false
		}
		ctx.Data["RunsTriggers"] = triggers
		if i := slices.IndexFunc(triggers, func(t *anorak_model.Trigger) bool { return t.ID == p.opts.TriggerID }); i >= 0 {
			ctx.Data["RunsTriggerLabel"] = triggers[i].Name
		}
	}
	refs, err := anorak_service.RunsPageRefs(ctx, p.opts, 100)
	if err != nil {
		ctx.ServerError("RunsPageRefs", err)
		return false
	}
	ctx.Data["RunsRefs"] = refs
	if p.opts.ActorID > 0 {
		if _, u, err := user_model.GetPossibleUserByID(ctx, p.opts.ActorID); err == nil {
			ctx.Data["RunsActor"] = u
		}
	}
	ctx.Data["RunsStatuses"] = anorak_service.RunsPageStatuses
	ctx.Data["RunsOpts"] = p.opts
	ctx.Data["RunsFilterLink"] = runsFilterLink(ctx)
	ctx.Data["IsFiltered"] = p.opts.File != "" || p.opts.TriggerID > 0 || p.opts.FromRepoID > 0 || p.opts.Status != "" || p.opts.Ref != "" || p.opts.Query != "" || p.opts.ActorID > 0
	return true
}

// runsFilterLink makes the filter row's links: each changes one filter of the page's query and goes back to page one.
func runsFilterLink(ctx *context.Context) func(key, value string) string {
	base := ctx.Req.URL.Query()
	base.Del("page")
	return func(key, value string) string {
		q := maps.Clone(base)
		if key == "file" || key == "trigger" { // one file-or-trigger choice at a time
			q.Del("file")
			q.Del("trigger")
		}
		if value == "" {
			q.Del(key)
		} else {
			q.Set(key, value)
		}
		if len(q) == 0 {
			return ctx.Repo.RepoLink + "/pipelines/runs"
		}
		return ctx.Repo.RepoLink + "/pipelines/runs?" + q.Encode()
	}
}

// runEventName names a run's event as the trigger form does.
func runEventName(ctx *context.Context, event string) string {
	if event == "" {
		return ""
	}
	return workflowEvents(ctx, []string{event})
}

// runFileLabel names what a trigger run ran: trigger → file on a code repo, the file alone on its pipeline repo; an older
// run that ran a line of stages names them all.
func runFileLabel(run *anorak_model.Run, onPipelineRepo bool) string {
	file := run.PipelinePath
	if file == "" {
		var files []string
		for _, stage := range run.Stages {
			files = append(files, stage...)
		}
		file = strings.Join(files, ", ")
	}
	if onPipelineRepo {
		return util.IfZero(file, run.TriggerName)
	}
	if file == "" {
		return run.TriggerName
	}
	return run.TriggerName + " → " + file
}

// triggerRunActions are a trigger run row's link and ⋯ menu: its deciding Actions run, for a viewer who reads Actions in
// the run's code repo, and what that viewer may do to it there.
type triggerRunActions struct {
	Link      string
	ActionRun *actions_model.ActionRun
	CanCancel bool // cancels the whole trigger run, as the run page's Cancel does
	CanDelete bool // deletes its one Actions run; an older stage-line run has several, so none
}

// triggerRunsActions gives each trigger run its row's link (its Actions run page, else its /triggers/runs page, as they
// always have) and ⋯ menu, by the viewer's permission in the run's code repo.
func triggerRunsActions(ctx *context.Context, p *runsPage, runs []*anorak_model.Run) (map[int64]*triggerRunActions, bool) {
	out := make(map[int64]*triggerRunActions, len(runs))
	byRepo := map[int64][]*anorak_model.Run{}
	for _, r := range runs {
		byRepo[r.RepoID] = append(byRepo[r.RepoID], r)
	}
	for repoID, repoRuns := range byRepo {
		repo, perm := ctx.Repo.Repository, ctx.Repo.Permission
		if p.opts.PipelineRepo {
			repo, perm = p.repos[repoID], p.perms[repoID]
		}
		deciding := map[int64]*actions_model.ActionRun{}
		if perm.CanRead(unit.TypeActions) {
			ids := make([]int64, 0, len(repoRuns))
			for _, r := range repoRuns {
				ids = append(ids, r.ID)
			}
			var err error
			if deciding, err = anorak_service.DecidingActionRuns(ctx, repo, ids); err != nil {
				ctx.ServerError("DecidingActionRuns", err)
				return nil, false
			}
		}
		canWrite := perm.CanWrite(unit.TypeActions)
		for _, r := range repoRuns {
			a := &triggerRunActions{Link: anorak_service.RunLink(repo, r.ID)}
			if ar := deciding[r.ID]; ar != nil {
				ar.Repo, ar.RepoID = repo, repo.ID
				a.Link, a.ActionRun = ar.Link(), ar
				a.CanCancel = canWrite && !r.Status.IsDone() && anorak_service.CanControlRun(perm, repo, r)
				a.CanDelete = canWrite && ar.Status.IsDone() && r.PipelinePath != ""
			}
			out[r.ID] = a
		}
	}
	return out, true
}

// runsGraphSites gives each single-file, non-debug trigger run its Show on graph link, when the viewer can open that file
// in Files: a pipeline repo's own Files, or a code repo's Files on a linked pipeline repo the viewer can read.
func runsGraphSites(ctx *context.Context, runs []*anorak_model.Run) (map[int64]string, bool) {
	links := map[int64]string{}
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		return links, true
	}
	isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
	ciNames := map[int64]string{}
	uses := map[int64]string{} // the code repo's uses and their files: a run of one opens on the use's page
	if !isCI {
		triggers, err := anorak_model.ListTriggers(ctx, ctx.Repo.Repository.ID)
		if err != nil {
			ctx.ServerError("ListTriggers", err)
			return nil, false
		}
		for _, t := range triggers {
			if !t.IsFileOwned() {
				uses[t.ID] = t.PipelineFile()
			}
		}
		linked, err := anorak_model.ListReachableCIRepos(ctx, ctx.Repo.Repository.ID)
		if err != nil {
			ctx.ServerError("ListReachableCIRepos", err)
			return nil, false
		}
		for _, ci := range linked {
			perm, err := access_model.GetDoerRepoPermission(ctx, ci, ctx.Doer)
			if err != nil {
				ctx.ServerError("GetDoerRepoPermission", err)
				return nil, false
			}
			if perm.CanRead(unit.TypeCode) {
				ciNames[ci.ID] = ci.FullName()
			}
		}
	}
	for _, r := range runs {
		if r.PipelinePath == "" || r.Debug && !r.Draft || r.CICommitSHA == "" {
			continue
		}
		q := url.Values{"file": {r.PipelinePath}, "run": {strconv.FormatInt(r.ID, 10)}}
		if !isCI {
			name := ciNames[r.CIRepoID]
			if name == "" {
				continue
			}
			if file, ok := uses[r.TriggerID]; ok && file == r.PipelinePath {
				links[r.ID] = sharedUseLink(ctx.Repo.Repository, r.TriggerID) + "?run=" + strconv.FormatInt(r.ID, 10)
				continue
			}
			q.Set("ci", name)
		} else if r.CIRepoID != ctx.Repo.Repository.ID {
			continue
		}
		links[r.ID] = ctx.Repo.RepoLink + "/pipelines?" + q.Encode()
	}
	return links, true
}

// PipelineRunsRedirect sends the old trigger runs list to the Runs page, filters kept.
func PipelineRunsRedirect(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/pipelines/runs"
	if q := ctx.Req.URL.RawQuery; q != "" {
		link += "?" + q
	}
	ctx.Redirect(link, http.StatusFound)
}
