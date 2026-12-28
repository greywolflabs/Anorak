// Copyright 2025 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"cmp"
	goctx "context"
	"errors"
	"strings"
	"sync"

	activities_model "gitea.dev/models/activities"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	cron_service "gitea.dev/services/cron"
	upgrade_service "gitea.dev/services/upgrade"
)

// StopwatchTmplInfo is a view on a stopwatch specifically for template rendering
type StopwatchTmplInfo struct {
	IssueLink  string
	RepoSlug   string
	IssueIndex int64
	Seconds    int64
}

func getActiveStopwatch(ctx *context.Context) *StopwatchTmplInfo {
	if ctx.Doer == nil {
		return nil
	}

	_, sw, issue, err := issues_model.HasUserStopwatch(ctx, ctx.Doer.ID)
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to HasUserStopwatch for user:%-v: %v", ctx.Doer, err)
		}
		return nil
	}

	if sw == nil || sw.ID == 0 {
		return nil
	}

	return &StopwatchTmplInfo{
		issue.Link(),
		issue.Repo.FullName(),
		issue.Index,
		sw.Seconds() + 1, // ensure time is never zero in ui
	}
}

func notificationUnreadCount(ctx *context.Context) int64 {
	if ctx.Doer == nil {
		return 0
	}
	count, err := db.Count[activities_model.Notification](ctx, activities_model.FindNotificationOptions{
		UserID: ctx.Doer.ID,
		Status: []activities_model.NotificationStatus{activities_model.NotificationStatusUnread},
	})
	if err != nil {
		if !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to find notification for user:%-v: %v", ctx.Doer, err)
		}
		return 0
	}
	return count
}

type pageGlobalDataType struct {
	IsSigned    bool
	IsSiteAdmin bool

	GetNotificationUnreadCount func() int64
	GetActiveStopwatch         func() *StopwatchTmplInfo
	GetAgentsPill              func() *AgentsPillTmpl
	GetAINav                   func() *AINavTmpl
	GetTaskList                func() *TaskListTmpl
	CanMakeProjects            func() bool
	GetUpdateDot               func() bool
	GetUpgrading               func() string
	GetUpgradeResults          func() []*upgrade_service.View
}

// TaskListTmpl is the task list beside a page that is no AI page (templates/repo/agents/list_page_start.tmpl).
type TaskListTmpl struct {
	Sidebar  any    // the list, drawn into the page; nil for the shell the page's script fills once the list shows
	Shown    bool   // this browser showed the list last, as the session has it
	WholeURL string // where the script asks for the list, naming the page's repo and its link
}

// TaskListBeside loads it. routers/web sets it, the list being drawn above this package.
var TaskListBeside func(ctx *context.Context) *TaskListTmpl

// taskList is the page's, nil for one without: nobody with a Home, an AI page, which has the list itself, and the
// pages a person sets things up on rather than works on.
func taskList(ctx *context.Context, nav *AINavTmpl) *TaskListTmpl {
	if nav == nil || nav.Active || TaskListBeside == nil {
		return nil
	}
	for _, key := range []string{"MustChangePassword", "PageIsInstall", "PageIsAdmin", "PageIsUserSettings", "PageIsOrgSettings"} {
		if on, _ := ctx.Data[key].(bool); on {
			return nil
		}
	}
	return TaskListBeside(ctx)
}

// AINavTmpl is the navbar's AI button (templates/base/head_navbar_ai.tmpl) as the page shows it.
type AINavTmpl struct {
	Link    string // Home, picking the page's repo where the doer may run its agents
	Count   int    // what waits for the doer, as the AI sidebar's Needs you counts it
	Active  bool   // on Home and the workspace's pages
	Current bool   // on Home
}

// AINav is the signed-in doer's AI button, nil when they get no Home. It reads the page's data, so it runs as the page
// renders.
func AINav(ctx *context.Context) *AINavTmpl {
	if ctx.Doer == nil {
		return nil
	}
	if ok, err := anorak_service.CanConnectAgents(ctx, ctx.Doer); err != nil || !ok {
		if err != nil && !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to CanConnectAgents for user:%-v: %v", ctx.Doer, err)
		}
		return nil
	}
	nav := &AINavTmpl{Link: setting.AppSubURL + "/", Count: anorak_service.NeedsYouCountOf(ctx, ctx.Doer)}
	if can, _ := ctx.Data["CanRunAgents"].(bool); can && ctx.Repo.Repository != nil {
		nav.Link = anorak_service.HomeRepoLink(ctx.Repo.Repository)
	}
	nav.Active, _ = ctx.Data["ShowAgentWorkspace"].(bool)
	nav.Current, _ = ctx.Data["PageIsAgentsHome"].(bool)
	return nav
}

// AgentsPillTmpl is the navbar's agents pill (templates/base/head_navbar_agents.tmpl) as the page shows it.
type AgentsPillTmpl struct {
	State string // anorak_service.Pill*
	Text  string
	Title string // one part per host
}

// AgentsPill is the signed-in doer's pill, nil when they get none.
func AgentsPill(ctx *context.Context) *AgentsPillTmpl {
	if ctx.Doer == nil {
		return nil
	}
	pill := anorak_service.AgentsPillOf(ctx, ctx.Doer)
	if pill == nil {
		return nil
	}
	parts := make([]string, 0, len(pill.Hosts))
	for _, h := range pill.Hosts {
		name := cmp.Or(h.Name, ctx.Locale.TrString("agents.connections.unnamed"))
		if h.Builtin {
			name = ctx.Locale.TrString("agents.home.builtin_host")
		}
		engines := make([]string, 0, len(h.Engines))
		for _, e := range h.Engines {
			engines = append(engines, agent.EngineDisplay(e))
		}
		switch {
		case !h.Online:
			parts = append(parts, ctx.Locale.TrString("agents.pill.host_offline", name))
		case len(engines) == 0:
			parts = append(parts, ctx.Locale.TrString("agents.pill.host_none", name))
		default:
			parts = append(parts, ctx.Locale.TrString("agents.pill.host_online", name, strings.Join(engines, ", ")))
		}
	}
	return &AgentsPillTmpl{State: pill.State, Text: ctx.Locale.TrString("agents.pill." + pill.State), Title: strings.Join(parts, "; ")}
}

func PageGlobalData(ctx *context.Context) {
	var data pageGlobalDataType
	data.IsSigned = ctx.Doer != nil
	data.IsSiteAdmin = ctx.Doer != nil && ctx.Doer.IsAdmin
	data.GetNotificationUnreadCount = sync.OnceValue(func() int64 { return notificationUnreadCount(ctx) })
	data.GetActiveStopwatch = sync.OnceValue(func() *StopwatchTmplInfo { return getActiveStopwatch(ctx) })
	data.GetAgentsPill = sync.OnceValue(func() *AgentsPillTmpl { return AgentsPill(ctx) })
	data.GetAINav = sync.OnceValue(func() *AINavTmpl { return AINav(ctx) })
	data.GetTaskList = sync.OnceValue(func() *TaskListTmpl { return taskList(ctx, data.GetAINav()) })
	data.CanMakeProjects = sync.OnceValue(func() bool {
		can, err := anorak_service.CanMakeProjects(ctx, ctx.Doer)
		if err != nil && !errors.Is(err, goctx.Canceled) {
			log.Error("Unable to CanMakeProjects for user:%-v: %v", ctx.Doer, err)
		}
		return can && err == nil
	})
	data.GetUpdateDot = sync.OnceValue(func() bool { return cron_service.OfferDot(ctx, ctx.Doer) })
	data.GetUpgrading = upgrade_service.Upgrading
	data.GetUpgradeResults = sync.OnceValue(func() []*upgrade_service.View { return upgradeResults(ctx) })
	ctx.Data["PageGlobalData"] = data
}

// upgradeResults are the upgrades that ended which this site admin hasn't seen, shown once on this page (rule 9); the
// progress page shows its own.
func upgradeResults(ctx *context.Context) []*upgrade_service.View {
	if on, _ := ctx.Data["PageIsAdminUpgrade"].(bool); on {
		return nil
	}
	unseen, err := upgrade_service.Unseen(ctx, ctx.Doer)
	if err != nil {
		log.Error("upgrade: %v", err)
	}
	if len(unseen) == 0 {
		return nil
	}
	views := make([]*upgrade_service.View, 0, len(unseen))
	for _, r := range unseen {
		views = append(views, upgrade_service.ViewOf(ctx, r))
	}
	upgrade_service.MarkSeen(ctx, ctx.Doer, unseen[len(unseen)-1].ID)
	return views
}
