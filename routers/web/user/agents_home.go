// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"cmp"
	"html/template"
	"net/http"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/templates"
	"gitea.dev/routers/common"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplAgentsHome           templates.TplName = "user/agents_home"
	tplAgentsHomeContent    templates.TplName = "user/agents_home_content"
	tplAgentsPill           templates.TplName = "user/agents_pill"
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
}

// homeAlert is a red line atop Home: why some of the doer's queued tasks can't start, and how many.
type homeAlert struct {
	Title string
	Line  template.HTML
}

// pausedText says a Paused* reason under prefix, naming the engine (%[1]s) and the host (%[2]s, alerts only) where
// the text does.
func pausedText(ctx *context.Context, prefix, reason, engine, host string) string {
	var args []any
	switch reason {
	case anorak_service.PausedNotSignedIn, anorak_service.PausedHostCantRun:
		args = []any{engine, host}
	case anorak_service.PausedHostOffline, anorak_service.PausedNotMapped:
		if host != "" {
			args = []any{host}
		}
	}
	return ctx.Locale.TrString(prefix+reason, args...)
}

// engineName is how pages name an engine (templates/repo/agents/engine_name.tmpl).
func engineName(name string) string {
	return cmp.Or(map[string]string{"claude": "Claude", "codex": "Codex"}[name], name)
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

// AgentsHome is the signed-in home of docs/anorak/agents.md ("Home"), like T3 Code's: the AI workspace with no task
// open, its sidebar listing every repo, the prompt box and the inbox in the middle, the agent hosts' status beside.
func AgentsHome(ctx *context.Context) {
	if err := shared_anorak.SetSidebarNarrowed(ctx, false); err != nil { // Home lists every repo, so a task opened from it keeps the list
		ctx.ServerError("SetSidebarNarrowed", err)
		return
	}
	sidebar, err := shared_anorak.LoadSidebar(ctx, 0, false, "")
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return
	}
	if prepareAgentsHome(ctx, true) {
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
	sidebar, err := shared_anorak.LoadSidebar(ctx, 0, false, "")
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
	if !shared_anorak.SidebarSearch(ctx, false) {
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
	if prepareAgentsHome(ctx, false) {
		ctx.HTML(http.StatusOK, tplAgentsHomeContent)
	}
}

// homeStartRepo is a repo Home's prompt box can start a task in, as its script reads it.
type homeStartRepo struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Link   string `json:"link"`
	Branch string `json:"branch"`
	Note   string `json:"note,omitempty"` // how many of its tasks need the doer, or run
}

// prepareAgentsHome reads the home; the full page also reads its prompt box's first repo, which the refreshes keep.
func prepareAgentsHome(ctx *context.Context, full bool) bool {
	home, err := anorak_service.AgentsHome(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("AgentsHome", err)
		return false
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
	var groups [4]homeGroup
	for i, key := range []string{"needs_you", "review", "running", "quiet"} {
		groups[i].Key = key
		for _, row := range home.Inbox.Groups[i] {
			r := homeRow{InboxRow: row, TaskRow: taskRows[0], Key: key, RepoName: row.Repo.FullName(), Pinned: pinned[row.Task.ID]}
			if row.Repo.OwnerID == ctx.Doer.ID {
				r.RepoName = row.Repo.Name
			}
			if engine := cmp.Or(perRepo[row.Repo.ID], fallback); engine != "" && row.Task.Engine != engine {
				r.OtherEngine = true
			}
			if reason := home.Paused[row.Task.ID]; reason != "" {
				r.Paused = pausedText(ctx, "agents.home.paused_", reason, engineName(row.Task.Engine), "")
			}
			groups[i].Rows = append(groups[i].Rows, r)
			taskRows = taskRows[1:]
		}
	}
	updates, err := anorak_service.HomeUpdates(ctx, ctx.Doer, 0)
	if err != nil {
		ctx.ServerError("HomeUpdates", err)
		return false
	}
	for _, u := range updates {
		row := homeUpdate{HomeUpdate: u, RepoName: u.Repo.FullName()}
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
			connected = connected || e.Connection != nil && e.Connection.Connected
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
		alerts = append(alerts, homeAlert{
			Title: pausedText(ctx, "agents.home.alert_", a.Reason, engineName(a.Engine), host),
			Line:  ctx.Locale.TrN(a.Count, "agents.home.paused_1", "agents.home.paused_n", a.Count),
		})
	}
	ctx.Data["HomeAlerts"] = alerts
	repos, byID := homeStartRepos(ctx, home) // a refresh hands the kept prompt box these too
	ctx.Data["HomeStartRepos"] = repos
	return !full || prepareHomeStart(ctx, repos, byID)
}

// homeStartRepos are the repos the prompt box can start a task in: Home's, leaving out those a task can't start from.
func homeStartRepos(ctx *context.Context, home *anorak_service.AgentHome) ([]homeStartRepo, map[int64]*anorak_service.HomeRepo) {
	repos := make([]homeStartRepo, 0, len(home.Repos))
	byID := map[int64]*anorak_service.HomeRepo{}
	for _, r := range home.Repos {
		if r.Repo.IsEmpty || r.Repo.DefaultBranch == "" {
			continue
		}
		start := homeStartRepo{ID: r.Repo.ID, Name: r.Repo.FullName(), Link: r.Repo.Link(), Branch: r.Repo.DefaultBranch}
		if r.NeedsYou > 0 {
			start.Note = string(ctx.Locale.TrN(r.NeedsYou, "agents.home.needs_you_1", "agents.home.needs_you_n", r.NeedsYou))
		} else if r.Running > 0 {
			start.Note = string(ctx.Locale.TrN(r.Running, "agents.home.running_1", "agents.home.running_n", r.Running))
		}
		repos, byID[r.Repo.ID] = append(repos, start), r
	}
	return repos, byID
}

// prepareHomeStart gives the full page's prompt box its texts and the repo it starts on: the repo of the doer's latest
// task, else the first.
func prepareHomeStart(ctx *context.Context, repos []homeStartRepo, byID map[int64]*anorak_service.HomeRepo) bool {
	texts := shared_anorak.TaskFormTexts(ctx)
	for _, name := range []string{"no_host", "no_host_link", "no_host_ask", "no_own_host", "no_own_host_link", "not_connected", "connect", "check_failed", "retry"} {
		texts["home_"+name] = ctx.Locale.TrString("agents.home.start_" + name)
	}
	texts["not_mapped"] = ctx.Locale.TrString("agents.new.error_not_mapped")
	texts["no_engines"] = ctx.Locale.TrString("agents.new.no_engines")
	texts["invalid_attachment"] = ctx.Locale.TrString("agents.chat.err_attachment")
	texts["host_too_old"] = ctx.Locale.TrString("agents.workspace.error_host_too_old")
	for _, name := range []string{"attach_remove", "attach_failed", "attach_too_many", "attach_not_here"} {
		texts[name] = ctx.Locale.TrString("agents.chat." + name)
	}
	ctx.Data["HomeStartTexts"] = texts
	issues, ok := shared_anorak.PrefillIssues(ctx, nil)
	if !ok {
		return false
	}
	ctx.Data["HomeStartIssues"] = issues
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
	if latest, err := anorak_service.LatestDrivenTaskRepo(ctx, ctx.Doer.ID, ids); err != nil {
		ctx.ServerError("LatestDrivenTaskRepo", err)
		return false
	} else if i := slices.IndexFunc(repos, func(r homeStartRepo) bool { return r.ID == latest }); i >= 0 {
		picked = repos[i]
	}
	start, err := shared_anorak.StartAnswerOf(ctx, byID[picked.ID].Repo, ctx.Doer, byID[picked.ID].Admin)
	if err != nil {
		ctx.ServerError("StartAnswerOf", err)
		return false
	}
	ctx.Data["HomeStartRepo"] = picked
	ctx.Data["HomeStart"] = start
	return true
}

// AgentsPill is the navbar's agents pill alone, which every page asks for again when a sign-in changes and every
// minute; empty when the doer gets none, so a page keeps asking and shows it once they do.
func AgentsPill(ctx *context.Context) {
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["AgentsPill"] = common.AgentsPill(ctx)
	ctx.HTML(http.StatusOK, tplAgentsPill)
}
