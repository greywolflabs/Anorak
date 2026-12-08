// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const (
	tplAgentTasks templates.TplName = "repo/agents/list"
	tplAgentHome  templates.TplName = "repo/agents/home"
	tplAgentTask  templates.TplName = "repo/agents/task"

	tplAgentSidebarRows    templates.TplName = "repo/agents/sidebar_rows"
	tplAgentSidebarMatches templates.TplName = "repo/agents/sidebar_matches"
	tplAgentTasksList      templates.TplName = "repo/agents/list_tasks"
)

const agentTasksPage = 30

// agentsNav fills the AI pages' sub-menu, which every page under the AI tab renders: Memory for whoever has memory,
// and the menu only with two entries or more.
func agentsNav(ctx *context.Context) bool {
	if anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		owner, err := anorak_service.HasMemory(ctx, ctx.Doer)
		if err != nil {
			ctx.ServerError("HasMemory", err)
			return false
		}
		ctx.Data["ShowAgentMemoryTab"] = owner
	}
	entries := 0
	for _, key := range []string{"ShowAgentsTab", "CanRunAgents", "HasVisibleAgentSaves", "ShowAgentMemoryTab"} {
		if on, _ := ctx.Data[key].(bool); on {
			entries++
		}
	}
	ctx.Data["ShowAgentsNav"] = entries >= 2
	if !showAgentWorkspace(ctx) {
		return true
	}
	sel, _ := ctx.Data["AgentSidebarSel"].(int64)
	sidebar, err := shared_anorak.LoadSidebar(ctx, sel, shared_anorak.SidebarNarrowed(ctx, false), agentSidebarAt(ctx))
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return false
	}
	ctx.Data["ShowAgentWorkspace"] = true
	ctx.Data["AgentSidebar"] = sidebar
	ctx.Data["AgentWhere"] = agentWhere(ctx)
	return true
}

// AgentWhereBox is the box naming the repo where the header was, which opens its Code; Pipeline names a CI repo.
type AgentWhereBox struct {
	Name     string `json:"name"`
	Link     string `json:"link"`
	Pipeline string `json:"pipeline,omitempty"`
}

func agentWhere(ctx *context.Context) AgentWhereBox {
	box := AgentWhereBox{Name: ctx.Repo.Repository.FullName(), Link: ctx.Repo.RepoLink}
	if lands, _ := ctx.Data["RepoLandsOnAI"].(bool); lands { // the repo's root would redirect back to the AI page
		box.Link += "/src/branch/" + util.PathEscapeSegments(ctx.Repo.Repository.DefaultBranch)
	}
	if ci, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); ci {
		box.Pipeline = ctx.Locale.TrString("repo.desc.ci_repo")
		if usedBy, _ := ctx.Data["AnorakCIUsedBy"].(string); usedBy != "" {
			box.Pipeline += " · " + ctx.Locale.TrString("repo.desc.ci_repo_used_by", usedBy)
		}
	}
	return box
}

// agentSidebarAt names the repo page the sidebar sits on, whose link it marks.
func agentSidebarAt(ctx *context.Context) string {
	if at := ctx.FormString("at"); at != "" { // a refresh's
		return at
	}
	for key, at := range map[string]string{"PageIsAgentMemory": "memory", "PageIsAgentSavedWork": "saved", "PageIsAgentTerminal": "shell"} {
		if on, _ := ctx.Data[key].(bool); on {
			return at
		}
	}
	return ""
}

// showAgentWorkspace reports whether the AI pages show as the workspace, with the task sidebar, which is for whom may
// run the repo's agents; who only reads its tasks gets the AI pages' menu.
func showAgentWorkspace(ctx *context.Context) bool {
	on, _ := ctx.Data["AgentWorkspaceOn"].(bool)
	return on
}

// redirectHomeToAgents sends whom the repo opens on AI from its root to the workspace: a browser's plain visit to the
// default branch, never a script's (a query, Basic auth) nor one carrying a message to show.
func redirectHomeToAgents(ctx *context.Context) bool {
	if lands, _ := ctx.Data["RepoLandsOnAI"].(bool); !lands || ctx.Req.Method != http.MethodGet || ctx.Req.URL.RawQuery != "" ||
		ctx.IsBasicAuth || ctx.Data["Flash"] != nil || !strings.EqualFold(ctx.Link, ctx.Repo.RepoLink) ||
		ctx.Repo.BranchName != ctx.Repo.Repository.DefaultBranch {
		return false
	}
	ctx.Redirect(ctx.Repo.RepoLink+"/agents", http.StatusSeeOther)
	return true
}

// AgentSidebar is the workspace sidebar's task rows alone, which its pages ask for again when a task changes.
func AgentSidebar(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	sidebar, err := shared_anorak.LoadSidebar(ctx, ctx.FormInt64("sel"), shared_anorak.SidebarNarrowed(ctx, true), agentSidebarAt(ctx))
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return
	}
	ctx.Data["AgentSidebar"] = sidebar
	ctx.Data["AgentSidebarSel"] = ctx.FormInt64("sel")
	ctx.HTML(http.StatusOK, tplAgentSidebarRows)
}

// AgentSidebarAll shows every repo in the doer's sidebar again, after the AI tab narrowed it to this one.
func AgentSidebarAll(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	if err := shared_anorak.SetSidebarNarrowed(ctx, false); err != nil {
		ctx.ServerError("SetSidebarNarrowed", err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentSidebarOpen remembers this repo opened (open=true) or closed in the doer's sidebar.
func AgentSidebarOpen(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	open := ctx.FormOptionalBool("open")
	if !open.Has() {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	if err := shared_anorak.SetSidebarOpen(ctx, open.Value()); err != nil {
		ctx.ServerError("SetSidebarOpen", err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentSidebarSearch is the doer's tasks whose title holds q and the past tasks whose conversation matched, of every
// repo or, narrowed, of this one.
func AgentSidebarSearch(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	if !shared_anorak.SidebarSearch(ctx, ctx.FormBool("only")) {
		return
	}
	ctx.HTML(http.StatusOK, tplAgentSidebarMatches)
}

// AgentsWebReadable answers the agents pages with the 404 page unless agents are on and the doer can read the code.
func AgentsWebReadable(ctx *context.Context) {
	if !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		ctx.NotFound(nil)
	}
}

// AgentHome is where the AI tab lands: the workspace's composer for whom may run the repo's agents, the task list for
// readers. A link to the list with its old query goes on to the list.
func AgentHome(ctx *context.Context) {
	if query := ctx.Req.URL.Query(); query.Has("state") || query.Has("driver") || query.Has("before") {
		ctx.Redirect(ctx.Repo.RepoLink+"/agents/all?"+ctx.Req.URL.RawQuery, http.StatusSeeOther)
		return
	}
	if !showAgentWorkspace(ctx) {
		AgentTasks(ctx)
		return
	}
	if !ctx.FormBool("all") { // the AI tab narrows the list to its repo; New task from every repo's list keeps them all
		if err := shared_anorak.SetSidebarNarrowed(ctx, true); err != nil {
			ctx.ServerError("SetSidebarNarrowed", err)
			return
		}
		ctx.Data["AgentSidebarNarrowed"] = true
	}
	repo := ctx.Repo.Repository
	engines, err := anorak_service.RepoAgentEngines(ctx, repo, ctx.Doer)
	if err != nil {
		ctx.ServerError("RepoAgentEngines", err)
		return
	}
	branches, err := git_model.FindBranchNames(ctx, git_model.FindBranchOptions{
		ListOptions: db.ListOptions{PageSize: 500}, RepoID: repo.ID, IsDeletedBranch: optional.Some(false),
	})
	if err != nil {
		ctx.ServerError("FindBranchNames", err)
		return
	}
	branch := repo.DefaultBranch
	if named := ctx.FormTrim("branch"); slices.Contains(branches, named) {
		branch = named
	} else if named != "" {
		if exists, err := git_model.IsBranchExist(ctx, repo.ID, named); err != nil {
			ctx.ServerError("IsBranchExist", err)
			return
		} else if exists { // past the list's first 500
			branch, branches = named, append(branches, named)
		}
	}
	if path := ctx.FormTrim("path"); path != "" {
		ctx.Data["AgentPrefill"] = ctx.Locale.TrString("agents.workspace.about_path", path)
	}
	if ctx.FormString("pipeline") == "1" { // the first-pipeline page's Ask an agent, which sends nothing itself
		ctx.Data["AgentPrefill"] = ctx.Locale.TrString("agents.workspace.write_first_pipeline")
	}
	if name := ctx.FormTrim("ci_repo"); name != "" { // from the Triggers page's Ask an agent, which sends nothing itself
		links, err := anorak_model.ListCILinks(ctx, repo.ID)
		if err != nil {
			ctx.ServerError("ListCILinks", err)
			return
		}
		if slices.ContainsFunc(links, func(r *repo_model.Repository) bool { return r.FullName() == name }) {
			ctx.Data["AgentPrefill"] = ctx.Locale.TrString("agents.workspace.write_pipeline", name)
		}
	}
	issues, ok := shared_anorak.PrefillIssues(ctx, repo)
	if !ok {
		return
	}
	ctx.Data["AgentIssues"] = issues
	ctx.Data["Title"] = ctx.Tr("agents.workspace.title")
	ctx.Data["PageIsAgentTasks"] = true
	ctx.Data["PageIsAgentHome"] = true
	ctx.Data["AgentNoHost"] = engines == nil
	if engines == nil {
		personal, err := anorak_service.RepoRunsPersonal(ctx, repo)
		if err != nil {
			ctx.ServerError("RepoRunsPersonal", err)
			return
		}
		ctx.Data["AgentNoOwnHost"] = personal
	}
	texts := agentTaskForm(ctx, engines)
	if texts == nil {
		return
	}
	texts["invalid"] = ctx.Locale.TrString("agents.workspace.error_invalid") // it asks no title
	texts["host_too_old"] = ctx.Locale.TrString("agents.workspace.error_host_too_old")
	texts["invalid_attachment"] = ctx.Locale.TrString("agents.chat.err_attachment")
	for _, name := range []string{"attach_remove", "attach_failed", "attach_too_many"} {
		texts[name] = ctx.Locale.TrString("agents.chat." + name)
	}
	ctx.Data["AgentBranches"] = branches
	ctx.Data["AgentBranch"] = branch
	if len(engines) > 0 { // else the page says why no task can start
		ctx.Data["AgentSuggestions"] = agentSuggestions(ctx)
		attach, err := shared_anorak.StartAttachOf(ctx, repo, ctx.Doer)
		if err != nil {
			ctx.ServerError("StartAttachOf", err)
			return
		}
		ctx.Data["AgentAttach"] = attach
	}
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentHome)
	}
}

// AgentTasks is the task list under the repo's AI tab: its tasks, newest first, all or the doer's own, open,
// completed or archived, those with a word in their title.
func AgentTasks(ctx *context.Context) {
	mine := ctx.IsSigned && ctx.FormString("driver") == "me"
	state := ctx.FormString("state")
	keyword := ctx.FormTrim("q")
	filter := anorak_service.AgentTaskFilter{Before: ctx.FormInt64("before"), Limit: agentTasksPage + 1, Done: optional.Some(false), Keyword: keyword, Perm: &ctx.Repo.Permission} // one more says there are older ones
	switch state {
	case "completed", "archived":
		filter.Done, filter.Archived = optional.Some(true), optional.Some(state == "archived")
	default:
		state = ""
	}
	if mine {
		filter.DriverID = ctx.Doer.ID
	}
	tasks, err := anorak_service.ListAgentTasks(ctx, ctx.Repo.Repository, filter)
	if err != nil {
		ctx.ServerError("ListAgentTasks", err)
		return
	}
	if len(tasks) > agentTasksPage {
		tasks = tasks[:agentTasksPage]
		ctx.Data["OlderBefore"] = tasks[len(tasks)-1].Index
	}
	rows, err := shared_anorak.TaskRows(ctx, tasks)
	if err != nil {
		ctx.ServerError("TaskRows", err)
		return
	}
	if ctx.IsSigned {
		if ctx.Data["AgentTasksDeletable"], err = anorak_service.AgentTasksDeletable(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, tasks); err != nil {
			ctx.ServerError("AgentTasksDeletable", err)
			return
		}
		manages := map[int64]bool{} // completes and reopens, as Close and Reopen allow; reopening needs a repo that runs agents
		for _, t := range tasks {
			manages[t.Index] = (t.DriverID == ctx.Doer.ID || ctx.Repo.Permission.IsAdmin()) && t.NodeRunID == 0 // only its run drives a node task
		}
		ctx.Data["AgentTasksManaged"] = manages
		if ctx.Data["AgentTasksPinned"], err = anorak_model.AgentTasksPinned(ctx, ctx.Doer.ID, tasks); err != nil {
			ctx.ServerError("AgentTasksPinned", err)
			return
		}
		ctx.Data["AgentTasksReopenable"] = anorak_service.AgentsEligible(ctx, ctx.Repo.Repository)
	}
	ctx.Data["AgentTasksPaged"] = filter.Before > 0
	ctx.Data["AgentTasks"] = rows
	ctx.Data["AgentTasksMine"] = mine
	ctx.Data["AgentTasksState"] = state
	ctx.Data["Keyword"] = keyword
	if ctx.FormBool("fragment") { // the list alone, which the page asks for again when a task changes
		ctx.HTML(http.StatusOK, tplAgentTasksList)
		return
	}
	if rc, err := anorak_service.RepoAgentContext(ctx, ctx.Repo.Repository); err != nil {
		log.Error("RepoAgentContext: %v", err) // the page lists the tasks without it
	} else {
		ctx.Data["AgentRepoContext"] = rc
	}
	ctx.Data["Title"] = ctx.Tr("agents.tasks.title")
	ctx.Data["PageIsAgentTasks"] = true
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentTasks)
	}
}

// AgentTaskNew is where the new task page was, which the workspace's composer replaced.
func AgentTaskNew(ctx *context.Context) {
	link := ctx.Repo.RepoLink + "/agents"
	if query := ctx.Req.URL.RawQuery; query != "" { // ?issue= and the composer's other prefills
		link += "?" + query
	}
	ctx.Redirect(link, http.StatusSeeOther)
}

// agentTaskForm gives the workspace's composer, which starts a task, its engines and the doer's Coding agents, which
// its agent chip offers, and its texts, which it returns for the page to adjust; nil after a server error.
func agentTaskForm(ctx *context.Context, engines []anorak_service.RepoEngine) map[string]string {
	agents, defaultAgent, err := shared_anorak.RepoStartAgents(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("RepoStartAgents", err)
		return nil
	}
	ctx.Data["AgentEngines"] = engines
	ctx.Data["AgentStart"] = shared_anorak.StartAnswer{
		Engines: shared_anorak.StartEngines(engines), Agents: agents, Repo: ctx.Repo.Repository.FullName(), DefaultAgent: defaultAgent,
	}
	texts := shared_anorak.TaskFormTexts(ctx)
	ctx.Data["AgentTaskFormTexts"] = texts
	return texts
}

// AgentTaskPage is a task's page: the chat, which follows the task live, over its header and first instruction for a
// browser without scripts.
func AgentTaskPage(ctx *context.Context) {
	index := ctx.PathParamInt64("index")
	if index <= 0 {
		ctx.NotFound(nil)
		return
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok && ae.Status == http.StatusNotFound {
			ctx.NotFound(nil)
			return
		}
		ctx.ServerError("GetAgentTask", err)
		return
	}
	rows, err := shared_anorak.TaskRows(ctx, []*anorak_model.AgentTask{task})
	if err != nil {
		ctx.ServerError("TaskRows", err)
		return
	}
	events, _, err := anorak_service.ListAgentEvents(ctx, ctx.Repo.Repository, task.Index, 0, 1)
	if err != nil {
		log.Error("agent task %d of repo %d: first instruction: %v", task.Index, ctx.Repo.Repository.ID, err) // the header shows anyway
	}
	if len(events) > 0 && events[0].Kind == agent.KindTaskCreated {
		var created agent.TaskCreated
		if json.Unmarshal(events[0].Data, &created) == nil {
			ctx.Data["AgentFirstInstruction"] = created.Text
		}
	}
	state, err := agentTaskState(ctx, task)
	if err != nil {
		ctx.ServerError("agentTaskState", err)
		return
	}
	texts := make(map[string]string, len(agentChatTexts)+len(agent.AllStatuses)+8)
	for _, name := range agentChatTexts {
		texts[name] = ctx.Locale.TrString("agents.chat." + name)
	}
	for _, s := range append(slices.Clone(agent.AllStatuses), "planning", "archived") {
		texts["status_"+string(s)] = ctx.Locale.TrString("agents.status." + string(s))
	}
	for _, name := range []string{"visibility", "rename", "rename_label", "rename_failed"} {
		texts[name] = ctx.Locale.TrString("agents.task." + name)
	}
	texts["saved_work"] = ctx.Locale.TrString("agents.saved.title")
	for _, name := range agentEpicTexts {
		texts["epic_"+name] = ctx.Locale.TrString("agents.epic." + name)
	}
	for _, name := range []string{"delete", "delete_header", "delete_body", "delete_active", "delete_held", "delete_pull_open", "delete_branch_kept", "delete_branch"} {
		texts[name] = ctx.Locale.TrString("agents.tasks." + name)
	}
	for _, name := range []string{"pick_default_named", "pick_unlisted"} {
		texts[name] = ctx.Locale.TrString("agents.models." + name)
	}
	ctx.Data["Title"] = task.Title
	ctx.Data["PageIsAgentTasks"] = true
	ctx.Data["AgentTask"] = rows[0]
	ctx.Data["AgentSidebarSel"] = task.Index
	ctx.Data["AgentTaskState"] = state
	ctx.Data["AgentChatTexts"] = texts
	if task.NodeRunID != 0 { // the page's notice, which says the run is done with the task once the state says so
		texts["node_run"], texts["node_run_ended"] = ctx.Locale.TrString("agents.task.node_run_gone"), ctx.Locale.TrString("agents.task.node_run_gone")
		if run, err := actions_model.GetRunByRepoAndID(ctx, ctx.Repo.Repository.ID, task.NodeRunID); err == nil {
			run.Repo = ctx.Repo.Repository
			texts["node_run"] = string(ctx.Locale.Tr("agents.task.node_run", run.Link(), run.Index)) // the number Actions shows
			texts["node_run_ended"] = string(ctx.Locale.Tr("agents.task.node_run_ended", run.Link(), run.Index))
		} else if !errors.Is(err, util.ErrNotExist) {
			ctx.ServerError("GetRunByRepoAndID", err)
			return
		}
	}
	ctx.Data["AgentAttach"] = map[string]any{ // attachments as the issues', when the instance has them
		"enabled": setting.Attachment.Enabled, "accept": setting.Attachment.AllowedTypes, "max_files": setting.Attachment.MaxFiles,
	}
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentTask)
	}
}

// agentEpicTexts are the texts of the task page's epic card, each under agents.epic.<name>.
var agentEpicTexts = []string{
	"title", "step_done", "step_doing", "step_todo", "board_repo", "board_none", "board_deleted", "single", "single_hint",
	"pilot", "pilot_on", "pilot_off_label", "pilot_turn_on", "pilot_turn_off", "pilot_take_over", "pilot_hint",
	"pilot_reason_checks_failed", "pilot_reason_merge_blocked", "pilot_reason_step_failed", "pilot_reason_needs_you",
	"pilot_reason_plan_ready", "pilot_reason_question", "pilot_reason_access_lost", "pilot_reason_task_deleted",
	"pilot_reason_transferred", "pilot_reason_done", "pilot_reason_off",
	"card_step", "card_steps", "card_done", "card_missing", "card_stopped", "card_stopped_nostep", "card_err_not_offered", "card_err_steps_started",
}

// agentChatTexts are the texts the chat shows, each under agents.chat.<name>.
var agentChatTexts = []string{
	"driving", "damaged", "pending_saves", "connection_gone", "connection_signed_out", "connection_reconnecting",
	"comment_label", "mode_plan", "mode_build", "thinking", "tool_running", "tool_ok", "tool_error", "tool_denied",
	"tool_omitted", "plan", "plan_revision", "plan_approved", "approval_title", "approval_waiting", "approval_allow_once",
	"approval_allow_task", "approval_allow_all", "tools_allowed", "approval_deny",
	"permission_title", "permission_why", "permission_why_title", "permission_details", "permission_settings", "permission_body_cut",
	"permission_undo_yes", "permission_undo_no", "permission_undo_unknown",
	"ai_badge_title", "ai_default_model", "ai_default_effort", "ai_effort_named", "ai_login_subscription",
	"ai_login_api_key", "ai_meter", "ai_meter_tokens", "ai_meter_title", "ai_model", "ai_model_filter",
	"ai_model_none", "ai_queued_keeps", "ai_my_models", "agent_deleted", "settings_changed", "effort_changed",
	"mcp_title", "mcp_off", "mcp_allowed", "mcp_changed", "mcp_allow", "mcp_revoke", "mcp_next_turn", "mcp_invalid", "mcp_allowed_line", "mcp_off_line",
	"context_title", "context_turn", "context_pick_turn", "context_during", "context_group_instructions", "context_group_skills", "context_group_mcp", "context_group_plugins", "context_group_tasks", "context_group_issues", "context_group_history", "context_loaded", "context_available", "context_loaded_count", "context_more_available", "context_more", "context_scope_repo", "context_scope_user", "context_scope_local", "context_scope_plugin", "context_scope_managed", "context_scope_system", "context_reason_nested", "context_reason_glob", "context_reason_include", "context_reason_compact", "context_reason_skill_call", "context_tasks_snapshot", "context_tasks_snapshot_count", "context_tasks_snapshot_more", "context_tasks_list", "context_task_read", "context_history_summary", "context_history_summary_one", "context_history_summary_any", "context_history_left_out", "context_history_left_out_one", "context_history_left_out_any", "context_private_hint",
	"pipeline_runs", "pipeline_runs_all", "artifacts", "artifacts_all", "artifact_open", "artifact_download", "artifact_revision", "artifact_deleted", "artifact_deleted_by",
	"artifact_type_markdown", "artifact_type_html", "artifact_type_text", "artifact_type_pdf", "artifact_type_png", "artifact_type_jpeg", "artifact_type_gif", "artifact_type_webp", "artifact_type_svg",
	"issues_title", "issues_none", "issues_no_issue_cant_sign_in", "issues_no_issue_cant_read", "issues_no_issue_blocked", "issues_link", "issues_search", "issues_no_results", "issues_closes", "issues_closes_read", "issues_unlink",
	"issues_agent_hidden", "issues_not_in_pr_private", "issues_cant_close", "issues_cant_reference", "issues_lines_stale", "issues_full", "issues_state_open", "issues_state_closed", "issue_linked_line", "issue_closes_on_line",
	"issue_closes_off_line", "issue_unlinked_line", "issue_unlinked_transferred_line", "issue_created_line", "issue_created_refs_line", "issue_made_line", "epic_made_line", "epic_made_incomplete_line", "epic_unmade_line", "autopilot_stopped_line", "autopilot_reason_checks_failed", "autopilot_reason_merge_blocked", "autopilot_reason_step_failed", "autopilot_reason_needs_you", "autopilot_reason_plan_ready", "autopilot_reason_question", "autopilot_reason_access_lost", "autopilot_reason_task_deleted", "autopilot_reason_transferred", "autopilot_reason_done", "autopilot_reason_off", "err_issue_too_many", "err_issue_invalid",
	"git_title", "git_loading", "git_failed", "git_stale", "git_branch", "git_no_branch", "git_branch_merged",
	"git_branch_closed", "git_branch_deleted", "git_branch_missing", "git_ahead_behind", "git_ahead_behind_upstream", "git_changes", "git_changes_vs",
	"git_expand", "git_restore", "git_full_screen", "git_close_full_screen", "side_resize", "git_full_diff", "git_wrap", "git_view", "git_files", "git_files_one", "git_open_all", "git_fold_all", "git_unified", "git_split", "git_split_narrow", "git_hide_whitespace", "git_folders", "git_copy_path", "git_status_added", "git_status_modified", "git_status_deleted", "git_status_renamed", "git_hidden_lines", "git_hidden_line", "git_show_above", "git_show_below", "git_show_hidden", "git_deleted_file", "git_show_deleted", "git_only_whitespace", "git_file_failed", "git_changes_more", "git_changes_more_one", "git_changes_failed", "git_no_changes", "git_binary", "git_patch_truncated", "git_open_pull", "git_compare", "git_commits",
	"git_no_commits", "git_commit_count", "git_commit_count_one", "git_build", "git_note_between_turns", "git_note_running", "git_note_unsaved",
	"git_checkpoint", "git_show_all", "git_fewer", "git_more", "git_pull", "git_pull_open", "git_pull_merged",
	"git_pull_closed", "git_pull_checks", "git_approvals", "git_changes_requested", "git_merge_clean",
	"git_merge_conflict", "git_merge_unknown", "git_checks", "git_no_checks", "git_more_checks", "git_state_success",
	"git_state_pending", "git_state_failure", "git_state_error", "git_state_warning", "git_state_skipped",
	"git_blocker_upstream", "git_blocker_no_branch", "git_blocker_done", "git_blocker_no_checkpoint", "git_blocker_pull_exists",
	"git_blocker_unknown", "git_blocker_nothing_ahead", "git_blocker_driver_only", "git_blocker_no_permission", "approval_voided", "checkpoint", "checkpoint_adopted", "checkpoint_checks", "turn_failed", "lease_lost",
	"workspace_saved", "memory_reviewed_add", "memory_reviewed_replace", "memory_reviewed_remove", "memory_reviewed_hidden_add", "memory_reviewed_hidden_replace", "memory_reviewed_hidden_remove", "memory_note_repo", "memory_see_change", "review_requested", "review_skipped", "review_skipped_not_connected", "review_skipped_host_unsupported",
	"review_skipped_no_verdict", "review_title", "review_sign_off", "review_changes_needed", "review_severity_high", "review_severity_medium",
	"review_severity_low", "reviewer_label", "reviewers", "reviewers_count", "reviewers_off", "reviewers_none", "reviews_switch", "reviewers_hint",
	"review_fixes", "review_disputed", "review_stalled", "review_stalled_line", "history_summarized", "history_summarized_one", "history_summarized_any", "history_summarized_folds", "review_stalled_rounds", "review_stalled_disputed", "review_stalled_no_change",
	"review_stalled_host_unsupported", "review_stalled_not_connected", "review_send_again", "review_dismiss", "review_findings_message", "composer_interrupts",
	"git_upstream", "git_upstream_to", "git_upstream_checks", "git_upstream_commits", "git_upstream_send", "git_upstream_send_again", "git_upstream_blocker_closed",
	"git_upstream_blocker_no_sign_in", "git_upstream_blocker_no_branch", "git_upstream_blocker_no_upstream_base", "git_upstream_blocker_nothing_to_send",
	"upstream_confirm_header", "upstream_confirm_body", "upstream_sent", "upstream_open", "err_upstream", "err_upstream_push", "task_stopped", "task_resumed", "task_takeover", "task_closed", "task_reopened", "task_renamed", "task_merged", "task_closed_agent", "task_archived", "pr_opened", "ci_pull_merged", "git_ci_repo", "git_ci_pull_none", "git_ci_open_draft", "draft_card_tag_newdraft", "draft_card_tag_draft", "draft_card_tag_live", "draft_card_open_live", "draft_card_node", "draft_card_nodes", "draft_card_file", "draft_card_files", "draft_card_more", "draft_card_starts_on", "draft_card_runs_as", "draft_card_starter", "draft_card_starter_or", "draft_card_open", "draft_card_try", "draft_card_promote", "draft_card_promoting", "draft_card_failed", "draft_card_waiting", "draft_card_waiting_for", "draft_card_promoted", "draft_card_promoted_version", "draft_card_none", "draft_card_older",
	"extension", "queued", "working", "connection_error",
	"stopped_driver", "stopped_admin", "stopped_archived", "stopped_transferred", "stopped_recovered",
	"stopped_driver_deleted", "stopped_access_revoked", "stopped_host_retired", "stopped_pipeline", "conversation", "earlier_turns", "find_label", "find_count", "find_none", "find_prev", "find_next", "find_close",
	"voided_lease_lost", "voided_failed", "voided_stopped", "voided_takeover", "voided_closed",
	"take_over", "stop", "resume", "close", "archive", "reopen", "close_header", "close_body", "close_merged", "close_merged_dismiss", "suggested_replies", "takeover_header", "takeover_body",
	"approve", "edit", "save", "cancel", "answer_allow_once", "answer_allow_task", "answer_allow_all", "answer_allow_all_title", "answer_deny",
	"message_placeholder", "comment_placeholder", "comment_hint", "comment", "send", "mode",
	"composer_done", "composer_archived", "composer_answer_or_send", "composer_stops_turn", "err_stale", "err_signed_out", "err_forbidden",
	"err_not_connected", "err_too_large", "err_takeover_running", "err_failed", "err_no_base", "err_attachment", "err_not_eligible", "err_no_host", "err_no_own_host",
	"err_not_mapped", "err_effort_unsupported", "plan_outdated", "plan_epic", "plan_epic_hint", "plan_step_title", "plan_step_text", "plan_step_add", "plan_step_remove", "plan_single", "plan_single_title", "plan_split", "plan_split_title", "dismiss", "send_hint", "attach",
	"attach_remove", "attach_failed", "attach_too_many", "attach_uploading", "attachments",
	"work", "work_for", "thought_for", "work_read", "work_read_n", "work_edit", "work_edit_n", "work_command", "work_command_n",
	"work_other", "work_other_n", "work_checkpoint", "work_checkpoint_n", "work_failed", "step_thought", "step_read", "step_search",
	"step_fetch", "step_edit", "step_write", "tag_allow_once", "tag_allow_task", "tag_allow_all", "tag_deny", "tag_voided", "working_on", "memory_note",
}
