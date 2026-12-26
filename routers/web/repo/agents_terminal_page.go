// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentTerminal templates.TplName = "repo/agents/terminal"

// AgentTerminalPage is the doer's terminal into their own workspace on the repo's agent host: their project folder,
// or with task, that task's folder as the task's workspace mode has it. What the terminal can do, the socket says.
func AgentTerminalPage(ctx *context.Context) {
	task, ok := agentTerminalTask(ctx)
	if !ok {
		return
	}
	if task != nil {
		facts, err := agentTerminalFacts(ctx, task)
		if err != nil {
			ctx.ServerError("agentTerminalFacts", err)
			return
		}
		terminal := agentTaskTerminal(ctx, task)
		terminal["sign_in_url"] = setting.AppSubURL + "/user/login?redirect_to=" + url.QueryEscape(setting.AppSubURL+ctx.Req.URL.RequestURI())
		worktree := task.WorkspaceMode.OrDefault() == agent.WorkspaceWorktree
		ctx.Data["AgentTerminalTask"] = task
		ctx.Data["AgentTerminalWorktree"] = worktree
		ctx.Data["AgentTerminalTaskData"] = map[string]any{
			"terminal": terminal, "facts": facts, "project": !worktree, "saved_url": ctx.Repo.RepoLink + "/agents/saved",
			"facts_url": fmt.Sprintf("%s/agents/shell/task?task=%d", ctx.Repo.RepoLink, task.Index),
		}
	}
	ctx.Data["Title"] = ctx.Tr("agents.terminal.title")
	ctx.Data["PageIsAgentTerminal"] = true
	ctx.Data["AgentTerminalTexts"] = shared_anorak.TerminalTexts(ctx, "")
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentTerminal)
	}
}

// AgentTerminalTaskFacts is what the Terminal page opened from a task reads again as the agent host answers: the least it
// needs of the task to say why its folder can't open and whether the agent works in it, without the task's live feed.
func AgentTerminalTaskFacts(ctx *context.Context) {
	task, ok := agentTerminalTask(ctx)
	if !ok {
		return
	} else if task == nil {
		ctx.NotFound(nil)
		return
	}
	facts, err := agentTerminalFacts(ctx, task)
	if err != nil {
		ctx.ServerError("agentTerminalFacts", err)
		return
	}
	ctx.JSON(http.StatusOK, facts)
}

// agentTerminalTask is the task of a terminal page's ?task=, nil without one, for a doer who may run the repo's agents;
// false once it has answered.
func agentTerminalTask(ctx *context.Context) (*anorak_model.AgentTask, bool) {
	repo := ctx.Repo.Repository
	if ok, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, repo); err != nil {
		ctx.ServerError("CanRunAgents", err)
		return nil, false
	} else if !ok {
		ctx.NotFound(nil)
		return nil, false
	}
	s := ctx.FormString("task")
	if s == "" {
		return nil, true
	}
	index, err := strconv.ParseInt(s, 10, 64)
	if err != nil || index < 1 {
		ctx.NotFound(nil)
		return nil, false
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		ctx.ServerError("GetAgentTask", err)
		return nil, false
	} else if !has || anorak_service.ServerDriven(task) { // a node task's copy is its pipeline run's alone, and a pull request's task has none
		ctx.NotFound(nil)
		return nil, false
	}
	return task, true
}

type agentTerminalFact struct {
	Status  agent.Status `json:"status"`
	Working bool         `json:"working"` // a build turn is in the folder: it runs or waits on an approval
	Builds  int64        `json:"builds"`  // the driver's build turns, which made their folder
	Drives  bool         `json:"drives"`  // the folder is the doer's: someone else's is theirs alone
	Driver  string       `json:"driver"`
}

func agentTerminalFacts(ctx *context.Context, task *anorak_model.AgentTask) (*agentTerminalFact, error) {
	facts := &agentTerminalFact{Status: task.Status, Drives: task.DriverID == ctx.Doer.ID}
	if task.Status == agent.StatusRunning || task.Status == agent.StatusNeedsYou {
		turn, has, err := anorak_model.GetAgentTurn(ctx, task.TurnID)
		if err != nil {
			return nil, err
		}
		facts.Working = has && turn.Mode == agent.PhaseBuild
	}
	builds, err := anorak_service.DriverBuildTurns(ctx, ctx.Repo.Repository, task)
	if err != nil {
		return nil, err
	}
	facts.Builds = builds
	users, err := agentUsers(ctx, []int64{task.DriverID})
	if err != nil {
		return nil, err
	}
	facts.Driver = cmp.Or(users[task.DriverID].FullName, users[task.DriverID].Name)
	return facts, nil
}

// agentTaskTerminal is what the task page's terminal drawer needs, for a doer who may run the repo's agents; the button
// opens it only while the task's state says they drive it, and the socket checks every connection anyway.
func agentTaskTerminal(ctx *context.Context, task *anorak_model.AgentTask) map[string]any {
	texts := shared_anorak.TerminalTexts(ctx, "")
	for _, name := range []string{"title", "load_failed", "task_button_title", "task_folder", "task_project_folder", "own_page", "hide", "task_resize", "task_working", "task_working_more", "task_theirs", "task_theirs_done", "task_no_folder", "repo_terminal", "task_cleaned", "saved_work", "task_project_line"} {
		texts[name] = ctx.Locale.TrString("agents.terminal." + name)
	}
	return map[string]any{
		"socket_url":    ctx.Repo.RepoLink + "/agents/terminal",
		"page_url":      fmt.Sprintf("%s/agents/shell?task=%d", ctx.Repo.RepoLink, task.Index),
		"repo_page_url": ctx.Repo.RepoLink + "/agents/shell",
		"sign_in_url":   setting.AppSubURL + "/user/login?redirect_to=" + url.QueryEscape(fmt.Sprintf("%s/agents/%d", ctx.Repo.RepoLink, task.Index)),
		"texts":         texts,
	}
}
