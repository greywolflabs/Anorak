// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"cmp"
	"html/template"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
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

// homeRow is an inbox row as the page shows it.
type homeRow struct {
	*anorak_service.InboxRow
	shared_anorak.TaskRow
	Paused      string // why its host can't start it yet, for a queued task the doer drives
	Key         string // its group's, for the state its dot shows
	RepoName    string // without the owner when it's the doer's
	OtherEngine bool   // its engine isn't the one the doer's tasks there start on
	Pinned      bool
	Mark        anorak_model.AgentRepoMark
}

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
	case anorak_service.PausedNotSignedIn, anorak_service.PausedHostCantRun, anorak_service.PausedNoServer, anorak_service.PausedServerKey:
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

// homeGroup is one section of the inbox.
type homeGroup struct {
	Key     string // the locale key's last part and the section's id
	Rows    []homeRow
	Updates []homeUpdate // Needs you's shared pipeline updates, above its tasks
	Count   int
}

// homeUpdate is an Ask me offer's line in Needs you.
type homeUpdate struct {
	*anorak_service.HomeUpdate
	RepoName string
	Mark     anorak_model.AgentRepoMark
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
// open, its sidebar listing every repo, the prompt box and the inbox in the middle, the agent hosts' status beside.
func AgentsHome(ctx *context.Context) {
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
		if !slices.ContainsFunc(home.Repos, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == focus.Repo.ID }) {
			home.Repos = append(home.Repos, focus)
		}
	}
	var tasks []*anorak_model.AgentTask
	for _, rows := range home.Inbox.Groups {
		for _, row := range rows {
			tasks = append(tasks, row.Task)
		}
	}
	taskRows, err := shared_anorak.TaskRows(ctx, tasks)
	if err != nil {
		ctx.ServerError("TaskRows", err)
		return false
	}
	pinned, err := anorak_model.AgentTasksPinned(ctx, ctx.Doer.ID, tasks)
	if err != nil {
		ctx.ServerError("AgentTasksPinned", err)
		return false
	}
	perRepo, fallback, err := anorak_service.DefaultEngines(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("DefaultEngines", err)
		return false
	}
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, 0)
	if err != nil {
		ctx.ServerError("HomeUpdates", err)
		return false
	}
	repoIDs := make([]int64, 0, len(tasks)+len(updates)+len(home.Repos))
	for _, t := range tasks {
		repoIDs = append(repoIDs, t.RepoID)
	}
	for _, u := range updates {
		repoIDs = append(repoIDs, u.Repo.ID)
	}
	for _, r := range home.Repos {
		repoIDs = append(repoIDs, r.Repo.ID)
	}
	setups, err := anorak_model.AgentRepoSetupsOf(ctx, ctx.Doer.ID, repoIDs) // the doer's colours and icons, for every row and the prompt box
	if err != nil {
		ctx.ServerError("AgentRepoSetupsOf", err)
		return false
	}
	var groups [4]homeGroup
	for i, key := range []string{"needs_you", "review", "running", "quiet"} {
		groups[i].Key = key
		for _, row := range home.Inbox.Groups[i] {
			r := homeRow{InboxRow: row, TaskRow: taskRows[0], Key: key, RepoName: row.Repo.FullName(), Pinned: pinned[row.Task.ID], Mark: setups[row.Repo.ID].Mark()}
			if row.Repo.OwnerID == ctx.Doer.ID {
				r.RepoName = row.Repo.Name
			}
			if engine := cmp.Or(perRepo[row.Repo.ID], fallback); engine != "" && row.Task.Engine != engine {
				r.OtherEngine = true
			}
			if reason := home.Paused[row.Task.ID]; reason.Code != "" {
				r.Paused = pausedText(ctx, "agents.home.paused_", reason.Code, engineName(row.Task.Engine), "", reason.Repo)
			}
			groups[i].Rows = append(groups[i].Rows, r)
			taskRows = taskRows[1:]
		}
	}
	for _, u := range updates {
		row := homeUpdate{HomeUpdate: u, RepoName: u.Repo.FullName(), Mark: setups[u.Repo.ID].Mark()}
		if u.Repo.OwnerID == ctx.Doer.ID {
			row.RepoName = u.Repo.Name
		}
		groups[anorak_service.InboxNeedsYou].Updates = append(groups[anorak_service.InboxNeedsYou].Updates, row)
		if r := slices.IndexFunc(home.Repos, func(r *anorak_service.HomeRepo) bool { return r.Repo.ID == u.Repo.ID }); r >= 0 {
			home.Repos[r].NeedsYou++
		}
	}
	for i := range groups {
		groups[i].Count = len(groups[i].Rows) + len(groups[i].Updates)
	}
	connected := false
	for _, h := range home.Hosts {
		for _, e := range h.Engines {
			connected = connected || e.Connection != nil && e.Connection.Connected || len(e.Servers) > 0
		}
	}
	ctx.Data["HomeGroups"] = []homeGroup{groups[anorak_service.InboxRunning], groups[anorak_service.InboxNeedsYou], groups[anorak_service.InboxReview]} // TJ: running first, under the prompt box that starts them
	ctx.Data["HomeQuiet"] = groups[3]
	ctx.Data["HomeQuietMore"] = home.Inbox.QuietMore
	ctx.Data["HomeRepos"] = home.Repos
	ctx.Data["HomeHosts"] = home.Hosts
	ctx.Data["HomeConnected"] = connected
	ctx.Data["HomePulls"] = home.Pulls
	ctx.Data["HomeFailing"] = home.Failing
	ctx.Data["HomeApprovals"] = home.Approvals
	ctx.Data["HomeMCPNeeds"] = home.MCPNeeds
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
	repos, byID := homeStartRepos(ctx, home, setups) // a refresh hands the kept prompt box these too
	ctx.Data["HomeStartRepos"] = repos
	if len(home.Repos) > 0 && !slices.ContainsFunc(home.Repos, func(r *anorak_service.HomeRepo) bool { return !r.Repo.IsEmpty }) {
		empty := home.Repos[0].Repo // the box hides: say why, and where a first commit fixes it
		ctx.Data["HomeNoStart"] = homeNoStart{
			Name: util.Iif(empty.OwnerID == ctx.Doer.ID, empty.Name, empty.FullName()), Link: empty.Link(),
			One: len(home.Repos) == 1 && !home.More,
		}
	}
	return !full || prepareHomeStart(ctx, repos, byID, ask)
}

// homeStartRepos are the repos the prompt box can start a task in: Home's, leaving out those a task can't start from.
func homeStartRepos(ctx *context.Context, home *anorak_service.AgentHome, setups map[int64]*anorak_model.AgentRepoSetup) ([]homeStartRepo, map[int64]*anorak_service.HomeRepo) {
	repos := make([]homeStartRepo, 0, len(home.Repos))
	byID := map[int64]*anorak_service.HomeRepo{}
	for _, r := range home.Repos {
		if r.Repo.IsEmpty || r.Repo.DefaultBranch == "" {
			continue
		}
		mark := setups[r.Repo.ID].Mark()
		start := homeStartRepo{
			ID: r.Repo.ID, Name: r.Repo.FullName(), Short: r.Repo.FullName(), Link: r.Repo.Link(), Branch: r.Repo.DefaultBranch,
			Color: mark.ColorName(), Icon: mark.Octicon("octicon-repo"), Mark: mark,
		}
		if r.Repo.OwnerID == ctx.Doer.ID {
			start.Short = r.Repo.Name
		}
		if r.NeedsYou > 0 {
			start.Note = string(ctx.Locale.TrN(r.NeedsYou, "agents.home.needs_you_1", "agents.home.needs_you_n", r.NeedsYou))
		} else if r.Running > 0 {
			start.Note = string(ctx.Locale.TrN(r.Running, "agents.home.running_1", "agents.home.running_n", r.Running))
		}
		repos, byID[r.Repo.ID] = append(repos, start), r
	}
	return repos, byID
}

// prepareHomeStart gives the full page's prompt box its texts and the repo it starts on: the one asked for, else the
// repo of the doer's latest task, else the first.
func prepareHomeStart(ctx *context.Context, repos []homeStartRepo, byID map[int64]*anorak_service.HomeRepo, ask homeAsk) bool {
	texts := shared_anorak.TaskFormTexts(ctx)
	for _, name := range []string{"no_host", "no_host_link", "no_host_ask", "no_own_host", "no_own_host_link", "not_connected", "connect", "check_failed", "retry"} {
		texts["home_"+name] = ctx.Locale.TrString("agents.home.start_" + name)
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
