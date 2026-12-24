// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"cmp"
	"html/template"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	"gitea.dev/routers/common"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplAgentsHome           templates.TplName = "user/agents_home"
	tplAgentsHomeContent    templates.TplName = "user/agents_home_content"
	tplAgentsPill           templates.TplName = "user/agents_pill"
	tplAgentsNeedsYou       templates.TplName = "user/agents_needs_you"
	tplAgentsSidebarRows    templates.TplName = "repo/agents/sidebar_rows"
	tplAgentsSidebarMatches templates.TplName = "repo/agents/sidebar_matches"
)

// homeNoStart is why Home has no prompt box though it lists repos: all are empty, so none has a branch to start a task
// from. Link is one of them, whose page offers a first commit.
type homeNoStart struct {
	Name, Link string
	One        bool // the doer's only repo
}

// homeAlert is a red line atop Home: why some of the doer's queued tasks can't start, and how many.
type homeAlert struct {
	Title    string
	Line     template.HTML
	Link     string // where the doer fixes it themselves, "" when they can't
	LinkText string
}

// pausedText says a Paused* reason under prefix, naming the engine (%[1]s), the host (%[2]s, alerts only) and the
// added repo (%[3]s) where the text does.
func pausedText(ctx *context.Context, prefix, reason, engine, host, repo string) string {
	var args []any
	switch reason {
	case anorak_service.PausedNotSignedIn, anorak_service.PausedHostCantRun, anorak_service.PausedNoServer, anorak_service.PausedServerKey, anorak_service.PausedHostTooOld:
		args = []any{engine, host}
	case anorak_service.PausedAddedReposHost:
		args = []any{engine, host, setting.AppVer}
	case anorak_service.PausedAddedRepoPending, anorak_service.PausedAddedRepoCollision, anorak_service.PausedAddedRepoMissing,
		anorak_service.PausedAddedRepoGone, anorak_service.PausedAddedRepoRefused:
		args = []any{engine, host, repo}
	case anorak_service.PausedHostOffline, anorak_service.PausedNotMapped:
		if host != "" {
			args = []any{host}
		}
	}
	return ctx.Locale.TrString(prefix+reason, args...)
}

// engineName is how pages name an engine (templates/repo/agents/engine_name.tmpl).
func engineName(name string) string {
	return agent.EngineDisplay(name)
}

// ShowsAgentsHome reports whether signing in lands the doer on the agents home: agents are on and the instance's
// policy lets them use agents. Everyone else lands on the dashboard.
func ShowsAgentsHome(ctx *context.Context) bool {
	ok, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanConnectAgents", err)
	}
	return ok
}

// homeFocus is the repo ?repo= asks Home to pick, as the navbar's AI button does from a repo's pages; nil when there is
// none or Home doesn't offer it, which says nothing of why.
func homeFocus(ctx *context.Context) (*anorak_service.HomeRepo, bool) {
	name := ctx.FormString("repo")
	if name == "" {
		return nil, true
	}
	focus, err := anorak_service.HomeRepoNamed(ctx, ctx.Doer, name)
	if err != nil {
		ctx.ServerError("HomeRepoNamed", err)
		return nil, false
	}
	return focus, true
}

// homeAsk is what the full page's address asks of the prompt box: the repo to pick, which ?repo= names (fromRepo, so
// its ?branch=, ?path=, ?pipeline=1 and ?ci_repo= apply too) or else the first issue ?issue= attaches whose repo Home
// offers, and those issues.
type homeAsk struct {
	focus    *anorak_service.HomeRepo
	fromRepo bool
	issues   string
}

func homeAskOf(ctx *context.Context) (homeAsk, bool) {
	focus, ok := homeFocus(ctx)
	if !ok {
		return homeAsk{}, false
	}
	list, issues, ok := shared_anorak.PrefillIssues(ctx, nil)
	if !ok {
		return homeAsk{}, false
	}
	ask := homeAsk{focus: focus, fromRepo: focus != nil, issues: issues}
	for _, issue := range list {
		if ask.focus != nil {
			break
		}
		var err error
		if ask.focus, err = anorak_service.HomeRepoNamed(ctx, ctx.Doer, issue.Repo); err != nil {
			ctx.ServerError("HomeRepoNamed", err)
			return homeAsk{}, false
		}
	}
	return ask, true
}

func sidebarFocus(focus *anorak_service.HomeRepo, opened bool) *shared_anorak.SidebarFocus {
	if focus == nil {
		return nil
	}
	return &shared_anorak.SidebarFocus{Repo: focus, Opened: opened}
}

// AgentsHome is the signed-in home of docs/anorak/agents.md ("Home"), like T3 Code's: the AI workspace with no task
// open, its sidebar listing every repo, a question and the prompt box in the middle, and Overview behind a tab on the
// right edge.
func AgentsHome(ctx *context.Context) {
	if ctx.Req.Method == http.MethodGet { // before the sidebar, which then lists it
		about := ctx.Locale.TrString("agents.project.starter_about", templates.NewAnorakUtils(ctx).DocsURL("ai-workspace/projects/"))
		made, err := anorak_service.EnsureStarterProject(ctx, ctx.Doer, ctx.Locale.TrString("agents.project.starter_name"), about)
		if err != nil {
			log.Error("EnsureStarterProject %d: %v", ctx.Doer.ID, err) // Home works without it, and the next visit tries again
		} else if made != 0 {
			if err := shared_anorak.SetSidebarOpen(ctx, made, true); err != nil { // opened, as a project made in the popup
				log.Error("SetSidebarOpen %d: %v", made, err) // made all the same, only folded
			}
		}
	}
	ask, ok := homeAskOf(ctx)
	if !ok {
		return
	}
	sidebar, err := shared_anorak.LoadSidebar(ctx, 0, "", sidebarFocus(ask.focus, true))
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return
	}
	if prepareAgentsHome(ctx, true, ask) {
		ctx.Data["Title"] = ctx.Tr("agents.home.title")
		ctx.Data["PageIsAgentsHome"] = true
		ctx.Data["PageIsAgentHome"] = true // New task in the sidebar is this page's prompt box
		ctx.Data["ShowAgentWorkspace"] = true
		ctx.Data["AgentSidebar"] = sidebar
		ctx.Data["AgentSidebarSel"] = int64(0)
		ctx.HTML(http.StatusOK, tplAgentsHome)
	}
}

// AgentsSidebar is Home's sidebar rows alone, which the page asks for again when a task changes.
func AgentsSidebar(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	focus, ok := homeFocus(ctx)
	if !ok {
		return
	}
	sidebar, err := shared_anorak.LoadSidebar(ctx, 0, "", sidebarFocus(focus, ctx.FormBool("opened")))
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return
	}
	ctx.Data["AgentSidebar"] = sidebar
	ctx.HTML(http.StatusOK, tplAgentsSidebarRows)
}

// AgentsSidebarFold remembers a section of the doer's sidebar folded (folded=true) or opened, on every page that has it.
func AgentsSidebarFold(ctx *context.Context) {
	folded := ctx.FormOptionalBool("folded")
	if !folded.Has() {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	known, err := shared_anorak.SetSidebarFolded(ctx, ctx.FormString("section"), folded.Value())
	if err != nil {
		ctx.ServerError("SetSidebarFolded", err)
		return
	}
	if !known {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentsSidebarSearch is the doer's tasks of every repo whose title holds q and the past tasks whose conversation
// matched, for Home's sidebar search.
func AgentsSidebarSearch(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	if !shared_anorak.SidebarSearch(ctx) {
		return
	}
	ctx.HTML(http.StatusOK, tplAgentsSidebarMatches)
}

// AgentsHomeContent is the home's content alone, which its page asks for again when a task changes.
func AgentsHomeContent(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	focus, ok := homeFocus(ctx)
	if ok && prepareAgentsHome(ctx, false, homeAsk{focus: focus}) {
		ctx.HTML(http.StatusOK, tplAgentsHomeContent)
	}
}

// homeStartRepo is a repo Home's prompt box can start a task in, as its script reads it.
type homeStartRepo struct {
	ID     int64                      `json:"id"`
	Name   string                     `json:"name"`
	Short  string                     `json:"short"` // the chip's: without the owner when it's the doer's
	Link   string                     `json:"link"`
	Branch string                     `json:"branch"`
	Note   string                     `json:"note,omitempty"` // how many of its tasks need the doer, or run
	Color  string                     `json:"color"`          // the doer's colour and icon for it
	Icon   string                     `json:"icon"`
	Mark   anorak_model.AgentRepoMark `json:"-"`

	Project bool   `json:"project,omitempty"` // Short is its name
	Seen    string `json:"seen,omitempty"`    // a project's: anorak_model.SeenByOnlyYou or SeenByOthers
}

// Label is how the picker lists it.
func (r homeStartRepo) Label() string {
	if r.Project {
		return r.Short
	}
	return r.Name
}

// prepareAgentsHome reads the home; the full page also reads its prompt box's first repo, which the refreshes keep.
// The repo the page was asked to pick is among the box's repos whatever its place among the doer's.
func prepareAgentsHome(ctx *context.Context, full bool, ask homeAsk) bool {
	home, err := anorak_service.AgentsHome(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentsHome", err)
		return false
	}
	if focus := ask.focus; focus != nil {
		ctx.Data["HomeFocus"] = focus.Repo.FullName()
		list := &home.Repos
		if focus.Project {
			list = &home.Projects
		}
		if !slices.ContainsFunc(*list, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == focus.Repo.ID }) {
			*list = append(*list, focus)
		}
	}
	offered := slices.Concat(home.Projects, home.Repos) // as the prompt box lists them
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, 0)
	if err != nil {
		ctx.ServerError("HomeUpdates", err)
		return false
	}
	for _, u := range updates { // a shared pipeline update needs the doer too, as the task list counts it
		if r := slices.IndexFunc(home.Repos, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == u.Repo.ID }); r >= 0 {
			home.Repos[r].NeedsYou++
		}
	}
	repoIDs := make([]int64, len(offered))
	for i, r := range offered {
		repoIDs[i] = r.Repo.ID
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, repoIDs) // the doer's colours and icons, for the prompt box
	if err != nil {
		ctx.ServerError("AgentRepoSetupsOf", err)
		return false
	}
	connected := false
	for _, h := range home.Hosts {
		for _, e := range h.Engines {
			connected = connected || e.Connection != nil && e.Connection.Connected || len(e.Servers) > 0
		}
	}
	ctx.Data["HomeRepos"] = offered
	canMakeProjects, err := anorak_service.CanMakeProjects(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanMakeProjects", err)
		return false
	}
	ctx.Data["HomeNewProject"] = canMakeProjects
	ctx.Data["HomeHosts"] = home.Hosts
	ctx.Data["HomeConnected"] = connected
	ctx.Data["HomePulls"] = home.Pulls
	ctx.Data["HomeFailing"] = home.Failing
	ctx.Data["HomeApprovals"] = home.Approvals
	ctx.Data["HomeMCPNeeds"] = home.MCPNeeds
	ctx.Data["HomeWaits"] = len(home.Approvals) + len(home.MCPNeeds) // one per sign-in's server, as Overview groups them
	alerts := make([]homeAlert, 0, len(home.Alerts))
	for _, a := range home.Alerts {
		host := ""
		if a.Host != nil {
			host = cmp.Or(a.Host.Name, ctx.Locale.TrString("agents.connections.unnamed"))
			if a.Host.Builtin {
				host = ctx.Locale.TrString("agents.home.builtin_host")
			}
		}
		alert := homeAlert{
			Title: pausedText(ctx, "agents.home.alert_", a.Reason, engineName(a.Engine), host, a.Repo),
			Line:  ctx.Locale.TrN(a.Count, "agents.home.paused_1", "agents.home.paused_n", a.Count),
		}
		if a.Reason == anorak_service.PausedNoOwnHost {
			alert.Link, alert.LinkText = setting.AppSubURL+"/user/settings/agents", ctx.Locale.TrString("agents.home.alert_no_own_host_link")
		}
		alerts = append(alerts, alert)
	}
	ctx.Data["HomeAlerts"] = alerts
	repos, byID, err := homeStartRepos(ctx, offered, setups) // a refresh hands the kept prompt box these too
	if err != nil {
		ctx.ServerError("homeStartRepos", err)
		return false
	}
	ctx.Data["HomeStartRepos"] = repos
	if len(offered) > 0 && !slices.ContainsFunc(offered, func(r *anorak_service.HomeRepo) bool { return !r.Repo.IsEmpty }) {
		empty := offered[0].Repo // the box hides: say why, and where a first commit fixes it
		ctx.Data["HomeNoStart"] = homeNoStart{
			Name: util.Iif(empty.OwnerID == ctx.Doer.ID, empty.Name, empty.FullName()), Link: empty.Link(),
			One: len(offered) == 1 && !home.More,
		}
	}
	return !full || prepareHomeStart(ctx, repos, byID, ask)
}

// homeStartRepos are the projects and repos the prompt box can start a task in: Home's, leaving out those a task can't
// start from.
func homeStartRepos(ctx *context.Context, offered []*anorak_service.HomeRepo, setups map[int64]*anorak_model.AgentRepoSetup) ([]homeStartRepo, map[int64]*anorak_service.HomeRepo, error) {
	var projects []*repo_model.Repository
	for _, r := range offered {
		if r.Project {
			projects = append(projects, r.Repo)
		}
	}
	seen, err := anorak_model.ReposSeenBy(ctx, ctx.Doer, projects...)
	if err != nil {
		return nil, nil, err
	}
	repos := make([]homeStartRepo, 0, len(offered))
	byID := map[int64]*anorak_service.HomeRepo{}
	for _, r := range offered {
		if r.Repo.IsEmpty || r.Repo.DefaultBranch == "" {
			continue
		}
		setup := setups[r.Repo.ID]
		mark := setup.Mark()
		start := homeStartRepo{
			ID: r.Repo.ID, Name: r.Repo.FullName(), Short: r.Repo.FullName(), Link: r.Repo.Link(), Branch: r.Repo.DefaultBranch,
			Color: mark.ColorName(), Icon: mark.Octicon("octicon-repo"), Mark: mark, Project: r.Project, Seen: seen[r.Repo.ID],
		}
		if r.Repo.OwnerID == ctx.Doer.ID {
			start.Short = r.Repo.Name
		}
		if r.Project {
			start.Short = cmp.Or(setup.ProjectName(), start.Short)
		}
		if r.NeedsYou > 0 {
			start.Note = string(ctx.Locale.TrN(r.NeedsYou, "agents.home.needs_you_1", "agents.home.needs_you_n", r.NeedsYou))
		} else if r.Running > 0 {
			start.Note = string(ctx.Locale.TrN(r.Running, "agents.home.running_1", "agents.home.running_n", r.Running))
		}
		repos, byID[r.Repo.ID] = append(repos, start), r
	}
	return repos, byID, nil
}

// prepareHomeStart gives the full page's prompt box its texts and the repo it starts on: the one asked for, else the
// repo of the doer's latest task, else the first.
func prepareHomeStart(ctx *context.Context, repos []homeStartRepo, byID map[int64]*anorak_service.HomeRepo, ask homeAsk) bool {
	texts := shared_anorak.TaskFormTexts(ctx)
	for _, name := range []string{"no_host", "no_host_link", "no_host_ask", "no_own_host", "no_own_host_link", "not_connected", "connect", "check_failed", "retry"} {
		texts["home_"+name] = ctx.Locale.TrString("agents.home.start_" + name)
	}
	for _, name := range []string{"no_host", "no_host_ask", "no_own_host", "not_connected", "check_failed"} {
		texts["project_"+name] = ctx.Locale.TrString("agents.project.start_" + name)
	}
	texts["seen_repo"] = ctx.Locale.TrString("agents.workspace.visibility")
	for _, by := range []string{anorak_model.SeenByOnlyYou, anorak_model.SeenByOthers} {
		texts["seen_"+by] = ctx.Locale.TrString("agents.project.seen_" + by)
	}
	for _, name := range []string{"projects", "repos"} {
		texts["picker_"+name] = ctx.Locale.TrString("agents.project.picker_" + name)
	}
	for _, mode := range []string{anorak_service.PickSameFiles, anorak_service.PickOwnBranch} {
		texts["where_"+mode] = ctx.Locale.TrString("agents.project.where_" + mode)
	}
	texts["not_mapped"] = ctx.Locale.TrString("agents.new.error_not_mapped")
	texts["invalid"] = ctx.Locale.TrString("agents.workspace.error_invalid") // the box asks no title
	texts["no_engines"] = ctx.Locale.TrString("agents.new.no_engines")
	texts["invalid_attachment"] = ctx.Locale.TrString("agents.chat.err_attachment")
	texts["host_too_old"] = ctx.Locale.TrString("agents.workspace.error_host_too_old")
	for _, name := range []string{"attach_remove", "attach_failed", "attach_too_many", "attach_not_here"} {
		texts[name] = ctx.Locale.TrString("agents.chat." + name)
	}
	ctx.Data["HomeStartTexts"] = texts
	ctx.Data["HomeStartIssues"] = ask.issues
	if len(repos) == 0 { // StartAnswerOf gives starter agents otherwise
		if err := anorak_service.EnsureStarterAgents(ctx, ctx.Doer); err != nil {
			ctx.ServerError("EnsureStarterAgents", err)
			return false
		}
		return true
	}
	ids := make([]int64, len(repos))
	for i, r := range repos {
		ids[i] = r.ID
	}
	picked := repos[0]
	if starter, err := anorak_service.StarterProjectID(ctx, ctx.Doer.ID); err != nil {
		ctx.ServerError("StarterProjectID", err)
		return false
	} else if i := slices.IndexFunc(repos, func(r homeStartRepo) bool { return r.ID != starter || !r.Project }); i >= 0 {
		picked = repos[i] // the starter only when there's nothing else, so the box keeps where it started before
	}
	if ask.focus != nil {
		picked = repos[slices.IndexFunc(repos, func(r homeStartRepo) bool { return r.ID == ask.focus.Repo.ID })]
	} else if latest, err := anorak_service.LatestDrivenTaskRepo(ctx, ctx.Doer.ID, ids); err != nil {
		ctx.ServerError("LatestDrivenTaskRepo", err)
		return false
	} else if i := slices.IndexFunc(repos, func(r homeStartRepo) bool { return r.ID == latest }); i >= 0 {
		picked = repos[i]
	}
	repo := byID[picked.ID].Repo
	start, err := shared_anorak.StartAnswerOf(ctx, repo, byID[picked.ID].Perm, util.Iif(ask.fromRepo, ctx.FormTrim("branch"), ""))
	if err != nil {
		ctx.ServerError("StartAnswerOf", err)
		return false
	}
	if ask.fromRepo {
		prefill, ok := shared_anorak.StartPrefill(ctx, repo)
		if !ok {
			return false
		}
		ctx.Data["HomeStartPrefill"] = prefill
	}
	ctx.Data["HomeStartRepo"] = picked
	ctx.Data["HomeStart"] = start
	ctx.Data["HomeStartBranch"] = start.BaseBranch
	ctx.Data["HomeStartBranches"] = start.Branches
	ctx.Data["HomeStartSuggestions"] = start.Suggestions
	return true
}

// AgentsPill is the navbar's agents pill alone, which every page asks for again when a sign-in changes and every
// minute; empty when the doer gets none, so a page keeps asking and shows it once they do.
func AgentsPill(ctx *context.Context) {
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["AgentsPill"] = common.AgentsPill(ctx)
	ctx.HTML(http.StatusOK, tplAgentsPill)
}

// AgentsNeedsYou is the count on the navbar's AI button alone, which every page asks for again when a task changes and
// every minute.
func AgentsNeedsYou(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["NeedsYouCount"] = anorak_service.NeedsYouCountOf(ctx, ctx.Doer)
	ctx.HTML(http.StatusOK, tplAgentsNeedsYou)
}
