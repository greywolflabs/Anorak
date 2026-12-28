// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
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
	webpush_service "gitea.dev/services/webpush"
	websocket_service "gitea.dev/services/websocket"
)

const (
	tplAgentTasks templates.TplName = "repo/agents/list"
	tplAgentTask  templates.TplName = "repo/agents/task"

	tplAgentSidebarRows    templates.TplName = "repo/agents/sidebar_rows"
	tplAgentSidebarMatches templates.TplName = "repo/agents/sidebar_matches"
	tplAgentSidebarSetup   templates.TplName = "repo/agents/sidebar_setup"
	tplAgentTasksList      templates.TplName = "repo/agents/list_tasks"
)

const agentTasksPage = 30

// agentsNav fills the AI pages' sub-menu, which every AI page of a repo renders: Memory for whoever signed in reads
// the code (the repo's shared note, and their own note when they have memory), and the menu only with two entries or
// more.
func agentsNav(ctx *context.Context) bool {
	if ctx.IsSigned && anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		owner, err := anorak_service.HasMemory(ctx, ctx.Doer)
		if err != nil {
			ctx.ServerError("HasMemory", err)
			return false
		}
		ctx.Data["ShowAgentMemoryTab"] = true
		ctx.Data["HasAgentMemory"] = owner
	}
	entries := 0
	for _, key := range []string{"ShowAgentTasks", "CanRunAgents", "HasVisibleAgentSaves", "ShowAgentMemoryTab"} {
		if on, _ := ctx.Data[key].(bool); on {
			entries++
		}
	}
	ctx.Data["ShowAgentsNav"] = entries >= 2
	if !showAgentWorkspace(ctx) {
		return true
	}
	if ctx.Req.Method == http.MethodGet { // opening a page for a repo outside the focus ends it; its refreshes never do
		if err := shared_anorak.FocusOnOpen(ctx, ctx.Repo.Repository.ID); err != nil {
			ctx.ServerError("FocusOnOpen", err)
			return false
		}
	}
	sel, _ := ctx.Data["AgentSidebarSel"].(int64)
	sidebar, err := shared_anorak.LoadSidebar(ctx, sel, agentSidebarAt(ctx), nil)
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return false
	}
	ctx.Data["ShowAgentWorkspace"] = true
	ctx.Data["AgentSidebar"] = sidebar
	ctx.Data["AgentWhere"] = agentWhere(ctx)
	return true
}

// AgentWhereBox is the box naming the repo where the header was, which opens its Code; Tooltip names a CI repo or a project's address.
type AgentWhereBox struct {
	ID       int64                      `json:"id"`
	Name     string                     `json:"name"`
	Link     string                     `json:"link"`
	Tooltip  string                     `json:"tooltip,omitempty"`
	Color    string                     `json:"color"` // the doer's colour and icon for the repo
	Icon     string                     `json:"icon"`
	Fallback string                     `json:"fallback"` // the icon when the mark has none
	Mark     anorak_model.AgentRepoMark `json:"-"`
}

func agentWhere(ctx *context.Context) AgentWhereBox {
	box := AgentWhereBox{ID: ctx.Repo.Repository.ID, Name: ctx.Repo.Repository.FullName(), Link: ctx.Repo.RepoLink, Fallback: "octicon-repo"}
	box.Mark, _ = ctx.Data["RepoMark"].(anorak_model.AgentRepoMark)
	if project := ctx.Repo.Project; project != nil { // its name, as Home and its own page show it
		box.Name, box.Tooltip, box.Fallback = project.Name, ctx.Repo.Repository.FullName(), "octicon-comment"
	} else if ci, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); ci {
		box.Fallback = "octicon-workflow"
		box.Tooltip = ctx.Locale.TrString("repo.desc.ci_repo")
		if usedBy, _ := ctx.Data["AnorakCIUsedBy"].(string); usedBy != "" {
			box.Tooltip += " · " + ctx.Locale.TrString("repo.desc.ci_repo_used_by", usedBy)
		}
	}
	box.Color, box.Icon = box.Mark.ColorName(), box.Mark.Octicon(box.Fallback)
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

// AgentSidebar is the workspace sidebar's task rows alone, which its pages ask for again when a task changes.
func AgentSidebar(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	sidebar, err := shared_anorak.LoadSidebar(ctx, ctx.FormInt64("sel"), agentSidebarAt(ctx), nil)
	if err != nil {
		ctx.ServerError("LoadSidebar", err)
		return
	}
	ctx.Data["AgentSidebar"] = sidebar
	ctx.Data["AgentSidebarSel"] = ctx.FormInt64("sel")
	ctx.HTML(http.StatusOK, tplAgentSidebarRows)
}

// AgentSidebarOpen remembers this repo opened (open=true) or closed in the doer's sidebar, which also lists the repos
// where they have saved work or memory but may not run agents.
func AgentSidebarOpen(ctx *context.Context) {
	open := ctx.FormOptionalBool("open")
	if !open.Has() {
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	if err := shared_anorak.SetSidebarOpen(ctx, ctx.Repo.Repository.ID, open.Value()); err != nil {
		ctx.ServerError("SetSidebarOpen", err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentSidebarSetup is the repo's "+" popup in the doer's sidebar: its parts, each with a tick.
func AgentSidebarSetup(ctx *context.Context) {
	setup, err := shared_anorak.SidebarSetupOf(ctx)
	if err != nil {
		ctx.ServerError("SidebarSetupOf", err)
		return
	}
	ctx.Data["Setup"] = setup
	ctx.HTML(http.StatusOK, tplAgentSidebarSetup)
}

// AgentSidebarSetupPost ticks (link, on) or unticks one of the repo's links in the doer's sidebar, gives it a colour
// (color) or icon (icon), puts the links a page showed in a new order (order, their keys), copies its links to all their
// repos (do=copy) or resets it (do=reset), and answers the popup again. The doer's other pages follow with their next
// refresh, which this asks for.
func AgentSidebarSetupPost(ctx *context.Context) {
	var err error
	switch link, do, color, icon, order := ctx.FormString("link"), ctx.FormString("do"), ctx.FormString("color"), ctx.FormString("icon"), ctx.FormString("order"); {
	case do == "copy":
		err = shared_anorak.CopySidebarLinksToAll(ctx)
	case do == "reset":
		err = shared_anorak.ResetSidebarSetup(ctx)
	case do == "" && (color != "" || icon != ""):
		var known bool
		if known, err = shared_anorak.MarkSidebarRepo(ctx, color, icon); err == nil && !known {
			ctx.HTTPError(http.StatusBadRequest)
			return
		}
	case do == "" && shared_anorak.KnownSidebarLink(link) && ctx.FormOptionalBool("on").Has():
		err = shared_anorak.ToggleSidebarLink(ctx, link, ctx.FormBool("on"))
	case do == "" && link == "" && order != "":
		err = shared_anorak.MoveSidebarLinks(ctx, strings.Split(order, ","))
	default:
		ctx.HTTPError(http.StatusBadRequest)
		return
	}
	if err != nil {
		ctx.ServerError("AgentSidebarSetupPost", err)
		return
	}
	websocket_service.PublishAgentTasks(ctx.Doer.ID)
	AgentSidebarSetup(ctx)
}

// AgentSidebarSearch is the doer's tasks of every repo whose title holds q and the past tasks whose conversation
// matched.
func AgentSidebarSearch(ctx *context.Context) {
	if !showAgentWorkspace(ctx) {
		ctx.NotFound(nil)
		return
	}
	if !shared_anorak.SidebarSearch(ctx) {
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

// AgentHome is the old address of the repo's AI page: a link
// to the list with its old query goes on to the list, whom the workspace is for goes to Home with the repo picked, and
// readers see the task list.
func AgentHome(ctx *context.Context) {
	if !redirectAgentHome(ctx) {
		AgentTasks(ctx)
	}
}

// redirectAgentHome sends the old AI page's visitor on, unless it's a reader to show the task list; true when it did.
func redirectAgentHome(ctx *context.Context) bool {
	if query := ctx.Req.URL.Query(); query.Has("state") || query.Has("driver") || query.Has("before") {
		ctx.Redirect(ctx.Repo.RepoLink+"/agents/all?"+ctx.Req.URL.RawQuery, http.StatusSeeOther)
		return true
	}
	if !showAgentWorkspace(ctx) {
		return false
	}
	ctx.Redirect(agentHomeLink(ctx.Repo.Repository, ctx.Req.URL.Query()), http.StatusSeeOther)
	return true
}

// agentHomeLink is Home with the repo picked and what the old AI page took from its query; an issue named by its
// number alone is the repo's, which Home needs said.
func agentHomeLink(repo *repo_model.Repository, query url.Values) string {
	link := anorak_service.HomeRepoLink(repo)
	kept := url.Values{}
	for _, key := range []string{"branch", "path", "pipeline", "ci_repo"} {
		if query.Has(key) {
			kept.Set(key, query.Get(key))
		}
	}
	for _, issue := range query["issue"] {
		if issue = strings.TrimSpace(issue); strings.HasPrefix(issue, "#") {
			issue = repo.FullName() + issue
		}
		kept.Add("issue", issue)
	}
	if len(kept) > 0 {
		link += "&" + kept.Encode()
	}
	return link
}

// AgentTasks is the repo's task list: its tasks, newest first, all or the doer's own, open,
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
		if ctx.Data["AgentTasksProject"], err = anorak_model.IsProject(ctx, ctx.Repo.Repository.ID); err != nil {
			ctx.ServerError("IsProject", err)
			return
		}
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

// AgentTaskNew is where the new task page was: Home for whom the workspace is for, as the old AI page, the task list
// for readers.
func AgentTaskNew(ctx *context.Context) {
	if redirectAgentHome(ctx) {
		return
	}
	link := ctx.Repo.RepoLink + "/agents"
	if query := ctx.Req.URL.RawQuery; query != "" {
		link += "?" + query
	}
	ctx.Redirect(link, http.StatusSeeOther)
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
	if ctx.IsSigned {
		if err := anorak_service.SeeAgentTask(ctx, ctx.Doer.ID, task, task.HeadSeq); err != nil {
			log.Error("agent task %d of repo %d: mark seen: %v", task.Index, ctx.Repo.Repository.ID, err) // the page shows anyway
		}
		layout, err := anorak_service.AgentLayoutOf(ctx, ctx.Doer.ID)
		if err != nil {
			ctx.ServerError("AgentLayoutOf", err)
			return
		}
		ctx.Data["AgentLayout"] = layout.Task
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
	for _, name := range []string{"pin", "unpin"} {
		texts[name] = ctx.Locale.TrString("agents.task." + name)
	}
	for _, name := range []string{"to_plan", "to_work", "on_plan", "on_work", "delete"} { // the jump box's rows, less the words above
		texts["jump_"+name] = ctx.Locale.TrString("agents.jump." + name)
	}
	for _, name := range []string{"button", "plain_text", "hint_new_line", "hint_leaves", "remove", "language", "languages", "search", "in_repo", "common", "rest", "none", "pasted", "offer_box", "offer_dismiss"} {
		texts["code_box_"+name] = ctx.Locale.TrString("agents.code_box." + name)
	}
	texts["saved_work"] = ctx.Locale.TrString("agents.saved.title")
	texts["about_path"] = ctx.Locale.TrString("agents.workspace.about_path")
	shared_anorak.AddRepoTexts(ctx, texts)
	for _, name := range agentEpicTexts {
		texts["epic_"+name] = ctx.Locale.TrString("agents.epic." + name)
	}
	for _, name := range []string{"delete", "delete_header", "delete_body", "delete_active", "delete_held", "delete_pull_open", "delete_branch_kept", "delete_branch"} {
		texts[name] = ctx.Locale.TrString("agents.tasks." + name)
	}
	for _, name := range agentProjectTexts {
		texts["project_"+name] = ctx.Locale.TrString("agents.project." + name)
	}
	for _, name := range []string{"pick_default_named", "pick_unlisted"} {
		texts[name] = ctx.Locale.TrString("agents.models." + name)
	}
	if ctx.Repo.Project != nil {
		texts["git_files_code_view"] = ctx.Locale.TrString("agents.project.open_in_files")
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
	if ctx.IsSigned {
		ctx.Data["AgentVoice"] = agentVoice(ctx)
	}
	if ctx.IsSigned && task.NodeRunID == 0 {
		canRun, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
		if err != nil {
			ctx.ServerError("CanRunAgents", err)
			return
		}
		if canRun {
			ctx.Data["AgentTaskTerminal"] = agentTaskTerminal(ctx, task)
		}
	}
	if ctx.Doer != nil {
		ctx.Data["PushTag"] = webpush_service.PageTag(ctx, ctx.Doer.ID, webpush_service.TaskTag(ctx.Repo.Repository.ID, task.Index))
	}
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentTask)
	}
}

// agentVoice is what the reply box's mic needs when an admin turned voice typing on, else nil.
func agentVoice(ctx *context.Context) map[string]any {
	setup, err := anorak_service.GetVoiceTypingSetup(ctx)
	if err != nil {
		log.Error("GetVoiceTypingSetup: %v", err) // the task works without the mic
		return nil
	}
	if !setup.On() {
		return nil
	}
	texts := map[string]string{
		"blocked": ctx.Locale.TrString("agents.voice_typing.mic_blocked"), "stop": ctx.Locale.TrString("agents.voice_typing.mic_stop"),
		"check": ctx.Locale.TrString("agents.voice_typing.check_setting"),
	}
	for _, name := range []string{"mic", "listening_foot", "esc_stops", "listening_short", "stopped", "no_mic", "lost", "admins_only"} {
		texts[name] = ctx.Locale.TrString("agents.voice_typing." + name)
	}
	voice := map[string]any{"texts": texts}
	if ctx.Doer.IsAdmin {
		voice["admin_url"] = setting.AppSubURL + "/-/admin/agents#voice-typing"
	}
	return voice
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

// agentProjectTexts are the Own branch card's and what else the page says of a chat's work in a project.
var agentProjectTexts = []string{
	"own_branch", "side_when", "state_no_branch", "state_not_added", "state_added", "state_nothing", "state_unknown", "adding",
	"files_one", "files_many", "last_change", "add", "keep_trying", "kept_chat", "kept_project", "blocker_driver_only",
	"blocker_no_permission", "blocker_done", "blocker_turn_running", "err_stale", "err_turn_running", "err_busy", "err_interrupted", "err_protected",
	"clash_title", "clash_more", "clash_maybe_more", "clash_ask", "clash_folder", "clash_merge", "clash_merge_text", "clash_keep_chat", "clash_keep_project", "clash_rest", "clash_not_now",
	"err_nothing_to_add", "err_forbidden", "err_signed_out", "err_add_failed", "added_line", "added_line_one", "added_line_none",
	"not_in_yet", "not_in_unknown", "close_body", "delete_body", "same_files_title", "same_files_files", "mcp_unsaved",
	"where_same_files", "where_own_branch", "saved_title", "saved_to_project", "saved_none", "saved_turn", "saved_history", "saved_last",
	"saved_line", "saved_line_one", "saved_line_none", "saved_line_more", "saved_line_skipped", "saved_line_skipped_one", "saved_line_failed",
	"saved_added", "saved_changed", "saved_deleted", "not_saved", "unsaved_clash", "unsaved_clash_more", "unsaved_protected", "unsaved_too_large",
	"unsaved_busy", "unsaved_off_history", "unsaved_held", "unsaved_interrupted", "unsaved_other", "unsaved_kept", "unsaved_do_clash", "merge_reply",
	"chat_seen_only_you", "chat_seen_others", "file_new",
}

// agentChatTexts are the texts the chat shows, each under agents.chat.<name>.
var agentChatTexts = []string{
	"driving", "damaged", "pending_saves", "connection_gone", "connection_signed_out", "connection_reconnecting",
	"comment_label", "mode_plan", "mode_build", "mode_no_plan", "thinking", "tool_running", "tool_ok", "tool_error", "tool_denied",
	"tool_omitted", "plan", "plan_revision", "copy_message", "copy_plan", "jump_latest", "jump_latest_new", "plan_approved", "approval_title", "approval_asked_by", "approval_waiting", "approval_allow_once",
	"approval_allow_task", "approval_allow_all", "tools_allowed", "approval_deny",
	"permission_title", "permission_why", "permission_why_title", "permission_details", "permission_settings", "permission_body_cut",
	"permission_undo_yes", "permission_undo_no", "permission_undo_unknown",
	"ai_badge_title", "ai_default_model", "ai_default_effort", "ai_effort_named", "ai_login_subscription",
	"ai_login_api_key", "ai_meter", "ai_meter_tokens", "ai_meter_title", "ai_model", "ai_model_filter",
	"ai_model_none", "ai_queued_keeps", "ai_my_models", "agent_deleted", "settings_changed", "effort_changed", "fallback_missing", "fallback_unreachable", "fallback_moved", "server_stopped", "server_stopped_none_left", "err_no_server",
	"mcp_title", "mcp_off", "mcp_allowed", "mcp_changed", "mcp_allow", "mcp_revoke", "mcp_next_turn", "mcp_invalid", "mcp_allowed_line", "mcp_off_line",
	"agents_title", "agents_working", "agents_used", "agents_working_now", "agents_this_task", "agents_previous", "agents_none", "agents_sub_agent", "agents_role_coding", "agents_role_reviewer", "agents_role_node", "agents_turns", "agents_turns_n", "agents_reviews", "agents_reviews_n", "agents_signed_off", "agents_changes_needed", "agents_changes_needed_n", "agents_steps", "agents_steps_n", "agents_failed_after", "agents_failed_after_n", "agents_denied", "agents_unanswered", "agents_in_background", "agents_not_followed", "agents_turn", "agents_turn_review", "agents_more", "agents_show_all", "agents_now", "agents_not_in_chat", "agents_load_failed", "agents_state_running", "agents_state_ok", "agents_state_failed", "agents_state_none", "agents_asked", "agents_did", "agents_answered", "agents_text_more", "agents_text_open", "agents_text_less", "agents_more_steps", "agents_more_steps_n", "agents_left_out",
	"agents_show_in_chat", "agents_close_sub", "agents_what_asked", "agents_what_did", "agents_what_answered", "agents_copy_asked", "agents_asked_unknown", "agents_asked_for", "agents_tokens", "agents_reported", "agents_started_by", "agents_started_by_sub", "agents_started_by_another", "agents_still_working", "agents_never_answered", "agents_empty_answer", "agents_no_steps_yet", "agents_no_steps", "agents_show_more", "agents_view_failed", "agents_try_again", "agents_not_in_task",
	"context_title", "context_turn", "context_pick_turn", "context_during", "context_group_instructions", "context_group_skills", "context_group_mcp", "context_group_plugins", "context_group_tasks", "context_group_issues", "context_group_history", "context_loaded", "context_available", "context_loaded_count", "context_more_available", "context_more", "context_scope_repo", "context_scope_user", "context_scope_local", "context_scope_plugin", "context_scope_managed", "context_scope_system", "context_reason_nested", "context_reason_glob", "context_reason_include", "context_reason_compact", "context_reason_skill_call", "context_tasks_snapshot", "context_tasks_snapshot_count", "context_tasks_snapshot_more", "context_tasks_list", "context_task_read", "context_history_summary", "context_history_summary_one", "context_history_summary_any", "context_history_left_out", "context_history_left_out_one", "context_history_left_out_any", "context_private_hint",
	"context_kept", "context_session_continued", "context_session_new", "context_session_shortened", "context_session_shortened_at", "context_session_continued_title", "context_session_new_title", "context_session_new_why_title", "context_session_shortened_title", "context_session_shortened_at_title", "context_session_why_takeover", "context_session_why_unfinished", "context_session_why_between", "context_session_why_too_much", "context_session_why_engine", "context_session_why_model_server", "context_session_why_other_task", "context_session_why_instructions", "context_session_why_rules", "context_session_why_references", "context_session_why_pause", "context_session_why_compacted", "context_session_why_state", "context_session_why_gone", "context_session_why_continue_failed", "context_session_why_folder", "context_session_why_none",
	"pipeline_runs", "pipeline_runs_all", "artifacts", "artifacts_all", "artifact_open", "artifact_download", "artifact_revision", "artifact_deleted", "artifact_deleted_by",
	"artifact_type_markdown", "artifact_type_html", "artifact_type_text", "artifact_type_pdf", "artifact_type_png", "artifact_type_jpeg", "artifact_type_gif", "artifact_type_webp", "artifact_type_svg",
	"issues_title", "issues_none", "issues_no_issue_cant_sign_in", "issues_no_issue_cant_read", "issues_no_issue_blocked", "issues_link", "issues_search", "issues_no_results", "issues_closes", "issues_closes_read", "issues_unlink",
	"issues_agent_hidden", "issues_not_in_pr_private", "issues_cant_close", "issues_cant_reference", "issues_lines_stale", "issues_full", "issues_state_open", "issues_state_closed", "issue_linked_line", "issue_closes_on_line",
	"issue_closes_off_line", "issue_unlinked_line", "issue_unlinked_transferred_line", "issue_created_line", "issue_created_refs_line", "issue_made_line", "epic_made_line", "epic_made_incomplete_line", "epic_unmade_line", "autopilot_stopped_line", "autopilot_reason_checks_failed", "autopilot_reason_merge_blocked", "autopilot_reason_step_failed", "autopilot_reason_needs_you", "autopilot_reason_plan_ready", "autopilot_reason_question", "autopilot_reason_access_lost", "autopilot_reason_task_deleted", "autopilot_reason_transferred", "autopilot_reason_done", "autopilot_reason_off", "err_issue_too_many", "err_issue_invalid",
	"git_title", "git_loading", "git_failed", "git_stale", "git_branch", "git_no_branch", "git_branch_merged",
	"git_branch_closed", "git_branch_deleted", "git_branch_missing", "git_ahead_behind", "git_ahead_behind_upstream", "git_changes", "git_changes_vs",
	"git_expand", "git_restore", "git_full_screen", "git_close_full_screen", "side_resize", "side_customize", "side_done", "side_reset", "side_reset_header", "side_reset_body", "side_when_any", "side_if_any", "side_when_repos", "side_when_one_repo", "side_move", "side_hide", "side_show", "side_is_hidden", "side_is_shown", "side_hidden", "side_place", "side_first", "side_last", "side_reset_done", "side_not_saved", "side_changes_files", "git_full_diff", "git_wrap", "git_view", "git_files", "git_files_one", "git_tabs", "git_tab_files", "git_no_changes_yet", "git_files_tree", "git_files_filter", "git_files_clear", "git_files_collapse", "git_files_code_view", "git_files_pushed", "git_files_pushed_unknown", "git_files_working", "git_files_working_unknown", "git_files_start", "git_files_marks_cut", "git_files_more", "git_files_no_match", "git_files_failed", "git_files_none", "git_files_deleted", "git_files_changed_here", "git_file_back", "git_file_back_label", "git_file_lines", "git_file_line_one", "git_file_unchanged", "git_file_wrap", "git_file_folder", "git_file_code", "git_file_truncated", "git_file_binary", "git_file_too_large", "git_file_lfs", "git_file_link", "git_file_gone", "git_file_missing", "git_file_retry", "git_file_truncated_part", "git_file_refresh_failed", "git_file_see_changes", "git_file_marks_failed", "git_open_all", "git_fold_all", "git_unified", "git_split", "git_split_narrow", "git_hide_whitespace", "git_folders", "git_copy_path", "git_open_file", "git_ask_file", "git_edit_file", "git_edit_file_label", "git_edit_off", "git_status_added", "git_status_modified", "git_status_deleted", "git_status_renamed", "git_hidden_lines", "git_hidden_line", "git_show_above", "git_show_below", "git_show_hidden", "git_deleted_file", "git_show_deleted", "git_only_whitespace", "git_file_failed", "git_changes_more", "git_changes_more_one", "git_changes_failed", "git_no_changes", "git_binary", "git_patch_truncated", "git_open_pull", "git_compare", "git_commits",
	"line_note", "line_note_private", "line_note_placeholder", "line_note_add", "line_note_write", "line_note_edit", "line_note_remove", "line_note_line", "line_note_lines", "line_note_before", "line_note_intro", "line_note_changed", "line_note_old", "line_note_old_lines", "line_notes", "line_notes_one", "line_notes_for", "line_notes_old", "line_notes_in_reply", "line_notes_some_in_reply", "line_notes_send", "line_notes_hint", "line_notes_show", "line_notes_hide",
	"git_no_commits", "git_commit_count", "git_commit_count_one", "git_build", "git_note_between_turns", "git_note_running", "git_note_unsaved",
	"git_checkpoint", "git_show_all", "git_fewer", "git_more", "git_pull", "git_pull_open", "git_pull_merged",
	"git_pull_closed", "git_pull_checks", "git_approvals", "git_changes_requested", "git_merge_clean",
	"git_merge_conflict", "git_merge_unknown", "git_checks", "git_no_checks", "git_more_checks", "git_state_success",
	"git_state_pending", "git_state_failure", "git_state_error", "git_state_warning", "git_state_skipped",
	"git_blocker_upstream", "git_blocker_no_branch", "git_blocker_done", "git_blocker_no_checkpoint", "git_blocker_pull_exists",
	"git_blocker_unknown", "git_blocker_nothing_ahead", "git_blocker_driver_only", "git_blocker_no_permission", "approval_voided", "checkpoint", "checkpoint_adopted", "checkpoint_checks", "turn_failed", "failed_title", "failed_workspace_failed", "failed_workspace_busy", "failed_workspace_saving", "failed_workspace_held", "failed_workspace_blocked", "failed_added_folder_taken", "failed_added_repos_project", "failed_engine_detail", "failed_free_models_refused", "blocked_unattributed", "blocked_account_collision", "blocked_quarantined", "blocked_recovery_required", "blocked_too_many", "blocked_unknown", "blocked_open_host", "blocked_own_host", "lease_lost",
	"workspace_saved", "memory_reviewed_add", "memory_reviewed_replace", "memory_reviewed_remove", "memory_reviewed_hidden_add", "memory_reviewed_hidden_replace", "memory_reviewed_hidden_remove", "memory_note_repo", "memory_see_change", "memory_tag_repo", "memory_tag_mine", "memory_reach_repo", "memory_reach_mine", "memory_added", "memory_removed", "memory_shared_line", "review_requested", "review_skipped", "review_skipped_not_connected", "review_skipped_host_unsupported", "review_skipped_no_reviews",
	"review_skipped_no_verdict", "review_title", "review_sign_off", "review_changes_needed", "review_severity_high", "review_severity_medium",
	"review_severity_low", "reviewer_label", "reviewers", "reviewers_count", "reviewers_off", "reviewers_none", "reviews_switch", "reviewers_hint",
	"review_fixes", "review_disputed", "review_stalled", "review_stalled_line", "history_summarized", "history_summarized_one", "history_summarized_any", "history_summarized_folds", "review_stalled_rounds", "review_stalled_disputed", "review_stalled_no_change",
	"review_stalled_host_unsupported", "review_stalled_not_connected", "fix_landed", "fix_held_moved", "fix_held_rewritten", "fix_held_closed", "fix_held_no_push", "fix_held_protected", "fix_held_no_change", "fix_held_turn_failed", "publish_ended_landed", "publish_ended_passed", "publish_ended_said_no", "publish_ended_moved", "publish_ended_rewritten", "publish_ended_protected", "publish_ended_no_answer", "publish_ended_failed", "publish_ended_changed", "publish_ended_runs_as", "review_send_again", "review_dismiss", "review_findings_message",
	"git_upstream", "git_upstream_to", "git_upstream_checks", "git_upstream_commits", "git_upstream_send", "git_upstream_send_again", "git_upstream_blocker_closed",
	"git_upstream_blocker_no_sign_in", "git_upstream_blocker_no_branch", "git_upstream_blocker_same_files", "git_upstream_blocker_no_upstream_base", "git_upstream_blocker_nothing_to_send", "git_upstream_git_hosts", "git_upstream_fetch", "git_upstream_sign_in_repository", "git_upstream_sign_in_account", "git_upstream_sent_repository", "git_upstream_sent_account",
	"upstream_confirm_header", "upstream_confirm_body", "upstream_sent", "upstream_open", "err_upstream", "err_upstream_push", "task_stopped", "task_resumed", "task_takeover", "task_closed", "task_reopened", "task_renamed", "task_merged", "task_closed_agent", "task_archived", "pr_opened", "ci_pull_merged", "git_ci_repo", "git_ci_pull_none", "git_ci_open_draft", "draft_card_tag_change", "draft_card_in", "draft_card_tag_draft", "draft_card_tag_live", "draft_card_open_live", "draft_card_node", "draft_card_nodes", "draft_card_file", "draft_card_files", "draft_card_more", "draft_card_starts_on", "draft_card_runs_as", "draft_card_starter", "draft_card_starter_or", "draft_card_open", "draft_card_try", "draft_card_promote", "draft_card_promoting", "draft_card_failed", "draft_card_waiting", "draft_card_waiting_for", "draft_card_promoted", "draft_card_promoted_version", "draft_card_none", "draft_card_older", "fleet_card_title", "fleet_card_change", "fleet_card_changes", "fleet_card_tag_new", "fleet_card_tag_removed", "fleet_card_try", "fleet_card_open_live", "fleet_card_failed", "fleet_card_changed", "fleet_card_behind", "fleet_card_older", "fleet_card_promoted", "fleet_card_promoted_version", "fleet_card_promoters", "fleet_card_promoters_more", "fleet_card_promoters_none", "fleet_pull_merged",
	"extension", "preview_started_line", "preview_ports_line", "preview_port", "preview_ports", "preview_stopped_line", "preview_reason_driver", "preview_reason_agent", "preview_reason_completed", "preview_reason_archived", "preview_reason_idle", "preview_reason_takeover", "preview_reason_folder_moved", "preview_reason_folder_removed", "preview_reason_access_revoked", "preview_reason_host_gone", "preview_reason_switched_off", "preview_reason_host_stopped", "preview_reason_terminal_moved", "preview_reason_exited", "preview_crashed_line", "preview_crashed_lost",
	"preview_tabs", "preview_tab_details", "preview_tab_preview", "preview_running", "preview_line_running", "preview_line_no_port", "preview_line_crashed", "preview_line_stopped", "preview_line_only", "preview_line_none", "preview_line_off", "preview_chat", "preview_chat_title", "preview_off_title", "preview_off_repo", "preview_off_host", "preview_only_title", "preview_only_text", "preview_only_hint", "preview_none_title", "preview_none_text", "preview_no_port_title", "preview_no_port_text", "preview_ask_start", "preview_ask_start_text", "preview_terminal_start", "preview_artifacts_hint", "preview_artifacts_link", "preview_artifacts_where", "preview_port_label", "preview_port_option", "preview_path_label", "preview_reload", "preview_width", "preview_phone", "preview_computer", "preview_new_tab", "preview_more", "preview_stop", "preview_stopping", "preview_stop_terminal", "preview_copy_address", "preview_error", "preview_error_not_allowed", "preview_error_no_app", "preview_error_app_not_answering", "preview_error_host_unreachable", "preview_error_busy", "preview_error_ended", "preview_error_not_set_up", "preview_try_again", "preview_frame_title", "preview_live_from", "preview_live_picture", "preview_opening_title", "preview_opening_text", "preview_cant_show_title", "preview_cant_show_upgrade", "preview_cant_show_machine", "preview_cant_show_libraries", "preview_cant_show_unsupported", "preview_cant_show_failed", "preview_real_page", "preview_view", "preview_picture", "preview_real", "preview_show_real", "preview_show_picture", "preview_leave_hint", "preview_leave", "preview_downloaded", "preview_save", "preview_new_window", "preview_show_window", "preview_chooser", "preview_choose_file", "preview_upload_error", "preview_upload_too_big", "preview_upload_no_chooser", "preview_upload_full", "preview_keyboard", "preview_picture_label", "preview_picture_label_path", "preview_back", "preview_forward", "preview_wrong_address", "preview_signed_out", "preview_error_replaced", "preview_from_terminal", "preview_ask_page", "preview_ask_page_text_phone", "preview_ask_page_text_computer", "preview_ask_page_file_phone", "preview_ask_page_file_computer", "preview_ask_page_no_picture",
	"preview_show_output", "preview_crashed_title", "preview_crashed_when", "preview_crashed_when_code", "preview_crashed_when_signal", "preview_crashed_when_lost", "preview_fix", "preview_fix_text", "preview_fix_text_output", "preview_all_output", "preview_output_title", "preview_output_back", "preview_output_copy", "preview_output_none", "preview_output_failed", "preview_stopped_title", "preview_ended_title", "preview_stopped_driver", "preview_stopped_driver_you", "preview_stopped_agent", "preview_stopped_completed", "preview_stopped_archived", "preview_stopped_idle", "preview_stopped_takeover", "preview_stopped_folder_moved", "preview_stopped_folder_removed", "preview_stopped_access_revoked", "preview_stopped_access_revoked_you", "preview_stopped_host_gone", "preview_stopped_switched_off", "preview_stopped_host_stopped", "preview_stopped_terminal_moved", "preview_stopped_exited", "preview_stopped_exited_terminal", "preview_time_hour", "preview_time_two_hours", "preview_time_hours", "preview_time_minutes", "preview_ask_again", "preview_reopen", "preview_reopen_text", "preview_unreachable_title", "preview_unreachable_text", "preview_reconnect", "preview_error_too_many_apps",
	"app_card_running", "app_card_stopped", "app_card_crashed", "app_card_by_agent", "app_card_by_terminal", "app_card_open", "app_card_only",
	"queued", "working", "connection_error",
	"stopped_driver", "stopped_admin", "stopped_archived", "stopped_transferred", "stopped_recovered",
	"stopped_driver_deleted", "stopped_access_revoked", "stopped_host_retired", "stopped_pipeline", "stopped_publish", "conversation", "earlier_turns", "find_label", "find_count", "find_none", "find_prev", "find_next", "find_close",
	"voided_lease_lost", "voided_failed", "voided_stopped", "voided_takeover", "voided_closed", "voided_given_up",
	"take_over", "stop", "resume", "close", "archive", "reopen", "close_header", "close_body", "close_merged", "close_merged_dismiss", "suggested_replies", "takeover_header", "takeover_body",
	"approve", "edit", "save", "cancel", "answer_allow_once", "answer_allow_task", "answer_allow_all", "answer_allow_all_title", "answer_deny", "approval_edit_name", "approval_edit_name_title", "approval_edit_name_text",
	"message_placeholder", "comment_placeholder", "comment_hint", "comment", "send", "mode",
	"composer_done", "composer_archived", "composer_queues", "composer_queues_touch", "composer_queues_loop", "composer_queues_loop_touch", "queue", "queue_title", "queue_hint", "queue_hint_mac", "stop_send", "stop_send_title", "stop_send_title_mac",
	"queued_title", "queued_after_turn", "queued_after_loop", "queued_not_sent", "queued_edit", "queued_remove", "queued_send", "queued_drop", "queued_placeholder", "queued_plan_hint", "queued_held_approval", "queued_held_plan", "queued_held_question", "queued_held_review", "queued_held_failed", "queued_held_stopped", "queued_held_stopped_other", "queued_held_done", "queued_held_unsent", "err_queue_moved", "err_stale", "err_signed_out", "err_forbidden",
	"err_not_connected", "err_too_large", "err_takeover_running", "err_failed", "err_no_base", "err_attachment", "err_not_eligible", "err_no_host", "err_no_own_host",
	"err_not_mapped", "err_effort_unsupported", "plan_outdated", "plan_epic", "plan_epic_hint", "plan_step_title", "plan_step_text", "plan_step_add", "plan_step_remove", "plan_single", "plan_single_title", "plan_split", "plan_split_title", "dismiss", "send_hint", "attach",
	"attach_remove", "attach_failed", "attach_too_many", "attach_uploading", "attachments",
	"work", "work_for", "thought_for", "work_read", "work_read_n", "work_edit", "work_edit_n", "work_command", "work_command_n",
	"work_other", "work_other_n", "work_checkpoint", "work_checkpoint_n", "work_sub_agent", "work_sub_agent_n", "work_failed", "step_thought", "step_read", "step_search",
	"step_fetch", "step_edit", "step_write", "tag_allow_once", "tag_allow_task", "tag_allow_all", "tag_deny", "tag_voided", "working_on", "working_sub_agents", "working_sub_agents_n", "memory_note",
}
