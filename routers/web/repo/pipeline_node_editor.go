// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"slices"

	git_model "gitea.dev/models/git"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/base"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// pipelineEditing is where a pipeline file's page sends its draft, or why the viewer can't edit it.
type pipelineEditing struct {
	Content  string `json:"content"`
	Blob     string `json:"blob"` // the file's blob at the ref, which a proposal checks is unchanged
	Repo     string `json:"repo"`
	Branch   string `json:"branch,omitempty"`
	File     string `json:"file"`
	EditLink string `json:"edit_link,omitempty"`
	// ProposeLink turns the draft into a pull request; ProposeOff says why it can't when the page is editable
	ProposeLink string `json:"propose_link,omitempty"`
	ProposeOff  string `json:"propose_off,omitempty"`
	NodeLink    string `json:"node_link,omitempty"`  // another node of the file on this branch, {node} replaced by its ID
	FilesLink   string `json:"files_link,omitempty"` // another file's page on this branch, its path appended
	FilesPost   string `json:"files_post,omitempty"` // POST: a file operation's changes to the changeset
	ReadOnly    string `json:"read_only,omitempty"`  // why the viewer can't edit: sign_in, no_fork, archived, not_branch, draft_run, ...
	ReadOnlyWhy string `json:"read_only_why,omitempty"`
	Fork        string `json:"fork,omitempty"` // the viewer can't write the repo: Propose goes through this fork of theirs
	ForkNew     bool   `json:"fork_new,omitempty"`
	// Draft is the bar of a draft saver's agent task draft, or of another person's draft asking to be promoted
	Draft *draftBar `json:"draft,omitempty"`
	// Live says the person's Save puts changes live here: the page's PipelineLive holds their bar and unsaved changes
	Live bool `json:"live,omitempty"`
}

// pipelineEditingFor fills the links for a code writer, or a reader who proposes through a fork, on a branch of a CI
// repo that isn't archived; the content and blob are the caller's.
func pipelineEditingFor(ctx *context.Context, ref anorak_service.PipelineRef, file string) pipelineEditing {
	return siteEditingFor(ctx, pipelineSiteOf(ctx), ref, file)
}

// siteEditingFor is pipelineEditingFor for a file of the given site. Workflow files have no file operations: Gitea's
// code view renames and deletes them.
func siteEditingFor(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file string) pipelineEditing {
	e := pipelineEditing{Repo: site.Repo.FullName(), File: file}
	fork, why := site.fork(ctx)
	switch {
	case ctx.Doer == nil:
		e.ReadOnly = "sign_in"
	case site.Repo.IsArchived, site.Code != nil && site.Code.IsArchived: // an archived repo's pipelines are read-only too
		e.ReadOnly = "archived"
	case ref.Type == "tag":
		e.ReadOnly, e.ReadOnlyWhy = "not_branch", ctx.Locale.TrString("repo.pipelines_editor_ref_tag", ref.Name)
	case ref.Type != "branch":
		e.ReadOnly, e.ReadOnlyWhy = "not_branch", ctx.Locale.TrString("repo.pipelines_editor_ref_commit", base.ShortSha(ref.Name))
	case why != "":
		e.ReadOnly, e.ReadOnlyWhy = "no_fork", why
	default:
		if fork != nil {
			e.Fork, e.ForkNew = fork.Repo, !fork.Exists
		}
		e.Branch = ref.Name
		e.EditLink = site.Post("edit")
		e.NodeLink = site.NodeLink(ref.Type, ref.Name, file, "{node}", 0)
		e.FilesLink = site.FilesLink(ref.Type, ref.Name)
		if !site.Workflows {
			e.FilesPost = site.Post("files")
		}
		isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool)
		if site.Repo.UnitEnabled(ctx, unit.TypePullRequests) || site.Workflows && !isCI && fork == nil { // a code writer's workflows Save to the branch
			e.ProposeLink = site.Post("propose")
		} else {
			e.ProposeOff = ctx.Locale.TrString("repo.pipelines_editor_propose_no_pulls")
		}
	}
	setDraftEditing(ctx, site, ref, file, &e)
	return e
}

// PipelineProposer lets through those who may draft and propose changes to the repo: its code writers, and the readers
// who can propose through their fork. The route checks code reading and the sign-in before.
func PipelineProposer(ctx *context.Context) {
	if _, why := pipelineSiteOf(ctx).fork(ctx); why != "" {
		ctx.NotFound(nil)
	}
}

// pipelineBlob is the page's file's blob at the ref, "" for a file only the changeset has.
func pipelineBlob(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, view *pipelineFileView) (string, bool) {
	if view.Missing {
		return "", true
	}
	blob, err := anorak_service.PipelineFileBlobID(ctx, site.Repo, ref.Commit, view.Path)
	if err != nil {
		ctx.ServerError("PipelineFileBlobID", err)
		return "", false
	}
	return blob, true
}

// nodeEditorData is what the node page's form starts from.
type nodeEditorData struct {
	pipelineEditing
	View     *anorak_service.NodeView `json:"view"`
	Node     string                   `json:"node"`
	FileLink string                   `json:"file_link"`
	// FilesLink opens another file's graph at the same ref, with its path appended
	FilesLink string            `json:"files_link"`
	Texts     map[string]string `json:"texts"`
	// EditAt is where a read-only page's node can be edited, EditAtLabel its button
	EditAt      string `json:"edit_at,omitempty"`
	EditAtLabel string `json:"edit_at_label,omitempty"`
	ReadOnlyRun int64  `json:"read_only_run,omitempty"` // draft_run: the doer's draft run whose version the page shows
	Login       string `json:"login,omitempty"`
	// Org is the CI repo's owner when it's an organization, whose teams the approvers picker offers
	Org          string                                  `json:"org,omitempty"`
	Tools        []pipeline.ToolSpec                     `json:"tools,omitempty"`
	OutputTypes  []string                                `json:"output_types,omitempty"`
	Models       map[string]anorak_service.EngineChoices `json:"models,omitempty"`         // per engine, from the hosts the viewer may sign in on
	NodeFileLink string                                  `json:"node_file_link,omitempty"` // a custom node's node file page, back to this node
	MCP          *pipelineMCP                            `json:"mcp,omitempty"`
	Fleet        *anorak_service.PipelineFleet           `json:"fleet,omitempty"` // a job's runner template
}

// actionInputs looks up the inputs of a job's actions for the viewer, within the request.
func actionInputs(ctx *context.Context, read pipeline.Reader) func([]string) map[string]anorak_service.ActionInputs {
	return func(uses []string) map[string]anorak_service.ActionInputs {
		return anorak_service.ReadActionInputs(ctx, ctx.Doer, read, uses)
	}
}

// nodeEditorTexts are the form's strings, each repo.pipelines_editor_<key>.
var nodeEditorTexts = []string{
	"production_moved",
	"engines_unchecked",
	"update_draft",
	"update_save_first",
	"update_title",
	"update_pick",
	"keep_mine",
	"use_production",
	"save_draft",
	"saving_draft",
	"draft_label",
	"task_draft_label",
	"discard_task_draft",
	"draft_saved",
	"draft_changes_one",
	"draft_changes_many",
	"discard_draft",
	"discard_draft_title",
	"discard_draft_lost",
	"discard_draft_pull",
	"and_more",
	"draft_proposed",
	"in_production",
	"promoted",
	"promoted_by",
	"draft_exists",
	"open_draft",
	"propose_from_draft",
	"promote",
	"promote_go",
	"apply",
	"try_draft",
	"save_and_try",
	"try_unsaved",
	"try_my_draft",
	"try_unsaved_desc",
	"try_title",
	"try_pipeline",
	"try_repo",
	"try_on",
	"try_branches",
	"try_tags",
	"try_pulls",
	"try_note",
	"try_go",
	"trying",
	"promoting",
	"promote_live",
	"promote_starts_on",
	"promote_starts_on_adds",
	"promote_starts_on_removes",
	"promote_starts_on_changes",
	"promote_next_push",
	"promote_runs_here_on",
	"promote_runs_here_off",
	"promote_starts_in",
	"promote_starts_in_off",
	"promote_stops_in",
	"promote_note",
	"promote_same_branch",
	"promote_oks",
	"promote_change_one",
	"promote_changes",
	"promoted_by_you",
	"version_n",
	"restore_title",
	"restore_go",
	"restoring",
	"ask_to_restore",
	"restore_all",
	"restore_cant_alone",
	"history",
	"ask_to_promote",
	"promote_ask_only",
	"others_ask",
	"promote_review_one",
	"promote_review_many",
	"promote_ask",
	"promote_ask_add",
	"promote_ask_none",
	"promote_until",
	"promote_ask_go",
	"promote_asking",
	"review_waiting_one",
	"review_waiting_two",
	"review_waiting_many",
	"review_waiting_none",
	"review_changes",
	"review_blocked",
	"review_approved",
	"open_review",
	"take_back",
	"live_label",
	"live_saved_word",
	"live_save",
	"live_saving",
	"live_save_ask",
	"live_checking",
	"live_pulls_off",
	"live_saved",
	"live_saved_n",
	"live_undo",
	"live_undo_back",
	"live_undo_waiting",
	"live_undone",
	"live_open_pull",
	"live_try_first",
	"live_saving_copy",
	"live_unkept",
	"live_unkept_wait",
	"live_retry",
	"live_pick_first",
	"live_changed_gone",
	"live_changed_newer",
	"live_take_theirs",
	"live_overlap",
	"live_overlap_keep",
	"live_old_draft",
	"live_next_push_in",
	"live_browser_copy",
	"live_keep_both",
	"live_taken_back",
	"live_changes_in_one",
	"live_changes_in",
	"live_take_in",
	"live_discard_it",
	"live_too_large",
	"live_linked",
	"live_linked_hint",
	"live_needs_review",
	"live_discard_title",
	"live_discard_partly",
	"live_moved_title",
	"live_moved_pick",
	"live_moved_gone", "live_moved_folder",
	"live_take_live",
	"read_only_others_draft",
	"read_only_old_draft",
	"unsaved_one",
	"unsaved_many",
	"unsaved_files",
	"propose_title_files",
	"propose_new_file",
	"propose_new_no_triggers",
	"propose_renamed_from",
	"propose_deleted",
	"propose_by_name",
	"propose_no_change_inside",
	"file_deleted",
	"file_renamed",
	"stale_file",
	"discard",
	"propose",
	"coming_soon",
	"propose_title",
	"propose_branch",
	"propose_draft_branch",
	"propose_draft_exists",
	"propose_pr_title",
	"propose_changes",
	"propose_open",
	"propose_opening",
	"propose_fix_first",
	"propose_too_many",
	"propose_no_newline",
	"propose_same_branch",
	"propose_other_branch",
	"propose_tag",
	"propose_newest_tag",
	"propose_version",
	"propose_version_ask",
	"propose_via",
	"propose_no_triggers",
	"propose_more_triggers",
	"propose_oks",
	"propose_opened",
	"propose_wait",
	"propose_where",
	"propose_add_to",
	"propose_new_into",
	"propose_commit_message",
	"propose_add",
	"propose_adding",
	"propose_added",
	"propose_save_to",
	"propose_save_note",
	"propose_save",
	"propose_saving",
	"propose_saved",
	"propose_add_same_branch",
	"propose_add_newest_tag",
	"propose_add_oks",
	"propose_fork",
	"propose_fork_new",
	"propose_fork_from",
	"propose_fork_from_new",
	"propose_fork_oks",
	"stale_reload",
	"test_node",
	"read_only",
	"read_only_sign_in",
	"read_only_no_fork",
	"read_only_archived",
	"read_only_not_branch",
	"read_only_draft_run",
	"stale",
	"runs_after",
	"runs_first",
	"add",
	"remove",
	"only_if",
	"always",
	"add_condition",
	"remove_condition",
	"cond_raw",
	"equals",
	"is_not",
	"contains",
	"failed",
	"succeeded",
	"finished",
	"then_this_runs",
	"edit_in_yaml",
	"job",
	"node",
	"runs_on",
	"timeout",
	"timeout_default",
	"timeout_invalid",
	"also_in_yaml",
	"steps",
	"click_step",
	"move_step",
	"step",
	"step_menu",
	"in_yaml",
	"enable",
	"disable",
	"duplicate",
	"run_up_to_here",
	"delete",
	"add_step",
	"run_command",
	"use_action",
	"step_name",
	"step_run",
	"step_uses",
	"cancel",
	"new_step_name",
	"no_steps",
	"step_of",
	"step_off",
	"step_name_hint",
	"step_kind",
	"step_kind_hint",
	"step_kind_to_run",
	"step_kind_to_uses",
	"step_command",
	"step_command_hint",
	"step_action",
	"step_action_hint",
	"step_if_always",
	"step_if_hint",
	"step_if_off",
	"workflow",
	"file",
	"its_input",
	"open_file",
	"inputs",
	"insert_value",
	"adds_to_runs_after",
	"yaml_note",
	"kind_job",
	"kind_workflow",
	"kind_agent",
	"kind_prompt",
	"kind_approval",
	"kind_tool",
	"kind_custom_agent",
	"kind_custom_prompt",
	"kind_custom_tool",
	"kind_custom_node",
	"from_action",
	"add_input",
	"inputs_none",
	"inputs_unreadable",
	"engine",
	"model",
	"model_server_group",
	"model_server_group_down",
	"model_server_own",
	"model_server_admin",
	"effort",
	"default",
	"prompt",
	"values_used",
	"tools_may_use",
	"add_tool",
	"tool_coming",
	"budget",
	"budget_option",
	"secrets",
	"secrets_none",
	"secrets_pick",
	"outsider_warning",
	"runs_as",
	"runs_as_starter",
	"when_no_starter",
	"when_no_starter_hint",
	"run_as_me",
	"run_as_named",
	"fail_the_node",
	"run_as_note",
	"returns",
	"returns_hint",
	"output_name",
	"add_value",
	"returns_default",
	"returns_on_branch",
	"fail_if",
	"fail_if_add",
	"fail_if_note",
	"who_can_approve",
	"add_approver",
	"approver_search",
	"give_up_after",
	"then",
	"then_fail",
	"then_skip",
	"message",
	"starter_may_approve",
	"show_as_chat",
	"show_as_chat_note",
	"explain",
	"explain_note",
	"tool",
	"tool_pick",
	"tool_option",
	"tool_fields_note",
	"mcp_group",
	"mcp_option",
	"mcp_loading",
	"mcp_error",
	"mcp_connect",
	"mcp_replace_header",
	"mcp_off_no_code_repo",
	"mcp_off_no_actions_write",
	"mcp_returns",
	"mcp_returns_unknown",
	"mcp_no_tools",
	"node_gone",
	"retry",
	"back_to_file",
	"open_node_file",
	"node_file_returns",
	"input_required",
	"node_file_shared",
	"node_file_shared_tool",
	"propose_used_by",
	"propose_unused",
	"propose_used_by_file",
	"propose_mcp_unused",
}

// setNodeEditor fills the form's data: the node view, the file and, for code writers on a branch, where edits go. A
// node only the writer's draft has (node nil) gets no view: the form builds it from the draft.
func setNodeEditor(ctx *context.Context, ref anorak_service.PipelineRef, view *pipelineFileView, id string, node *pipeline.Node) bool {
	site := pipelineSiteOf(ctx)
	ciRepo := site.Repo
	var nv *anorak_service.NodeView
	if node != nil {
		read, labels, files, done, err := anorak_service.ReadNodeEditorInput(ctx, ciRepo, ref.Commit, view.Path)
		if err != nil {
			ctx.ServerError("ReadNodeEditorInput", err)
			return false
		}
		defer done()
		if nv, err = anorak_service.BuildNodeView(anorak_service.NodeViewInput{File: view.Path, Content: view.Content, Node: node.ID, Read: read, Labels: labels, Files: files, ActionInputs: actionInputs(ctx, read)}); err != nil {
			ctx.ServerError("BuildNodeView", err)
			return false
		}
	}
	blob, ok := pipelineBlob(ctx, site, ref, view)
	if !ok {
		return false
	}
	data := nodeEditorData{
		View:      nv,
		Node:      id,
		FileLink:  site.FileLink(ref.Type, ref.Name, view.Path),
		FilesLink: site.FilesLink(ref.Type, ref.Name),
		Texts:     make(map[string]string, len(nodeEditorTexts)),
	}
	for _, k := range nodeEditorTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	data.pipelineEditing = pipelineEditingFor(ctx, ref, view.Path)
	data.Content, data.Blob = string(view.Content), blob
	if data.ReadOnly == "not_branch" {
		if run := changedSinceDraftRun(ctx, site, ref, view.Path, id); run != 0 {
			data.ReadOnly, data.ReadOnlyWhy, data.ReadOnlyRun = "draft_run", id, run
		}
	}
	if data.ReadOnly == "not_branch" || data.ReadOnly == "draft_run" || data.ReadOnly == "old_draft" {
		data.EditAt, data.EditAtLabel = readOnlyEditAt(ctx, site, view.Path, id)
	}
	kind := pipeline.Kind("") // any kind, for a node the draft has
	data.NodeFileLink = site.Page("/{path}", url.Values{"ref_type": {ref.Type}, "ref": {ref.Name}, "file": {view.Path}, "node": {id}})
	if nv != nil {
		kind = nv.Kind
		engine, _ := agent.EngineByName(nv.Engine)
		ctx.Data["NodeEngine"] = engine.Display
	}
	if ctx.Doer != nil {
		data.Login = ctx.Doer.Name
	}
	if site.Repo.Owner.IsOrganization() {
		data.Org = site.Repo.Owner.Name
	}
	if kind == pipeline.KindTool || kind == pipeline.KindAgent || kind == "" {
		if data.MCP, ok = pipelineMCPFor(ctx, ref); !ok {
			return false
		}
	}
	if kind == pipeline.KindJob || kind == "" {
		data.Fleet = anorak_service.PipelineFleetFor(ctx, ctx.Doer)
		for _, k := range []string{"template", "restricted", "create", "pending", "ask_admin", "idle", "runner_template"} {
			data.Texts["fleet_"+k] = ctx.Locale.TrString("repo.pipelines_fleet_" + k)
		}
	}
	switch kind {
	case pipeline.KindTool:
		data.Tools = pipeline.Tools()
	case pipeline.KindAgent, pipeline.KindPrompt, "":
		data.Tools, data.OutputTypes = pipeline.Tools(), pipeline.OutputTypes // the agent's tools picker marks the tool set's names coming
		if data.Models = engineModels(ctx); data.Models == nil {
			return false
		}
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["NodeEditor"] = string(b)
	ctx.Data["NodeEditable"] = data.ReadOnly == ""
	return true
}

type nodeEditRequest struct {
	Branch  string                      `json:"branch"`
	File    string                      `json:"file"`
	Node    string                      `json:"node"` // "" for the file page, whose edits are file_ops
	Content string                      `json:"content"`
	Ops     []anorak_service.NodeEditOp `json:"ops"`
	FileOps []anorak_service.FileEditOp `json:"file_ops"`
	// NodeFileOps are a node file page's form edits; without them its content is checked as it is
	NodeFileOps []anorak_service.NodeFileEditOp `json:"node_file_ops"`
	// MCPOps are a server file page's form edits; without them its content is checked as it is
	MCPOps []anorak_service.MCPServerEditOp `json:"mcp_ops"`
	// Overlay is the changeset's other files, which validation and the files a workflow node may call read
	Overlay map[string]anorak_service.FileDraft `json:"overlay"`
	// RunCommit is the CI commit of the run the canvas draws, whose nodes it answers as edited or added since
	RunCommit string `json:"run_commit"`
	// StartsOn is a workflow file's Starts on page, whose edits are OnOps; it answers the file's on: as the page shows it
	StartsOn bool                      `json:"starts_on"`
	OnOps    []anorak_service.OnEditOp `json:"on_ops"`
}

// PipelineNodeEditPost applies a node page's edits to the draft it sends and answers with the new draft and the node's
// form, or the file page's canvas edits and answers with the new draft and its graph. Nothing is written: Propose
// changes turns a draft into a pull request. PipelineProposer gates it.
func PipelineNodeEditPost(ctx *context.Context) {
	var req nodeEditRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the edit is too large or isn't JSON")
		return
	}
	if !useFileSite(ctx, req.File, req.Overlay) {
		ctx.JSONErrorNotFound()
		return
	}
	if err := anorak_service.CheckChangeset(req.Overlay); err != nil {
		ctx.JSONError(err.Error())
		return
	}
	if len(req.Content) > anorak_service.MaxPipelineFileSize {
		ctx.JSONError(anorak_service.ErrPipelineFileTooLarge.Error())
		return
	}
	ciRepo := pipelineSiteOf(ctx).Repo
	ref, err := anorak_service.ResolvePipelineRef(ctx, ciRepo, "branch", req.Branch)
	if req.Branch == "" || errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	if !anorak_service.CanonicalChangesetPath(req.File) || req.Node != "" && !pipeline.IsNodeID(req.Node) {
		ctx.JSONErrorNotFound()
		return
	}
	server := pipeline.IsMCPServerPath(req.File)
	if server && (req.Node != "" || len(req.Ops) > 0 || len(req.FileOps) > 0 || len(req.NodeFileOps) > 0) || !server && len(req.MCPOps) > 0 {
		ctx.JSONError("a server file's edits are mcp_ops, and only a server file has them")
		return
	}
	if server && len(req.Content) > pipeline.MaxMCPServerFileSize {
		ctx.JSONError(req.File + " is over 64 KiB")
		return
	}
	nodeFile := pipeline.IsNodeFilePath(req.File)
	if nodeFile && (req.Node != "" || len(req.Ops) > 0 || len(req.FileOps) > 0) || !nodeFile && len(req.NodeFileOps) > 0 {
		ctx.JSONError("a node file's edits are node_file_ops, and only a node file has them")
		return
	}
	if req.Node == "" && len(req.Ops) > 0 || req.Node != "" && len(req.FileOps) > 0 {
		ctx.JSONError("node edits go with a node, canvas edits without one")
		return
	}
	_, err = anorak_service.ReadPipelineSource(ctx, ciRepo, ref.Commit, req.File)
	if errors.Is(err, util.ErrNotExist) { // a file only the changeset has, while nothing else is at its path
		free, freeErr := anorak_service.PipelinePathFree(ctx, ciRepo, ref.Commit, req.File)
		if freeErr != nil {
			ctx.ServerError("PipelinePathFree", freeErr)
			return
		} else if !free {
			ctx.JSONErrorNotFound()
			return
		}
	} else if err != nil && !errors.Is(err, anorak_service.ErrPipelineFileTooLarge) {
		ctx.ServerError("ReadPipelineSource", err)
		return
	} else if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	delete(req.Overlay, req.File)
	if server {
		mcpServerEdit(ctx, ref, req)
		return
	}
	read, labels, files, done, err := anorak_service.ReadNodeEditorInput(ctx, ciRepo, ref.Commit, req.File)
	if err != nil {
		ctx.ServerError("ReadNodeEditorInput", err)
		return
	}
	defer done()
	read, files = anorak_service.OverlayEditorInput(read, files, req.Overlay, req.File)
	if nodeFile {
		content, err := anorak_service.ApplyNodeFileEdits([]byte(req.Content), req.NodeFileOps)
		if err != nil {
			ctx.JSONError(err.Error())
			return
		}
		uses, unknown, err := nodeFileUses(ctx, ref, req.File, content, req.Overlay)
		if err != nil {
			ctx.ServerError("ListNodeFileUsers", err)
			return
		}
		ctx.JSON(http.StatusOK, map[string]any{
			"content": string(content), "view": anorak_service.BuildNodeFileView(req.File, content), "node": anorak_service.NodeFileMetaOf(req.File, content),
			"uses": uses, "uses_unknown": unknown,
		})
		return
	}
	if req.StartsOn || len(req.OnOps) > 0 {
		spec := startsOnSpec(ctx, pipelineSiteOf(ctx).Repo, req.File)
		if spec == nil || req.Node != "" || len(req.Ops) > 0 || len(req.FileOps) > 0 {
			ctx.JSONError("only a workflow file's or a pipeline repository's pipeline's Starts on page edits its on:")
			return
		}
		content, err := anorak_service.ApplyOnEditsTo(spec, []byte(req.Content), req.OnOps)
		if err != nil {
			ctx.JSONError(err.Error())
			return
		}
		answer := map[string]any{"content": string(content), "on": spec.Read(content)}
		if spec.File {
			_, shared := pipelineSiteOf(ctx).startRuleHome()
			answer["rule"] = startRuleViewOf(ctx, req.File, content, shared)
		}
		ctx.JSON(http.StatusOK, answer)
		return
	}
	if req.Node == "" {
		canvasEdit(ctx, ref, req, read, labels)
		return
	}
	content, err := anorak_service.ApplyNodeEdits([]byte(req.Content), req.Node, req.Ops)
	if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	nv, err := anorak_service.BuildNodeView(anorak_service.NodeViewInput{File: req.File, Content: content, Node: req.Node, Read: read, Labels: labels, Files: files, ActionInputs: actionInputs(ctx, read)})
	if errors.Is(err, anorak_service.ErrNodeGone) {
		ctx.JSONErrorNotFound(err.Error())
		return
	} else if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"content": string(content), "view": nv})
}

// canvasEdit applies the file page's edits and answers the draft's graph, as the page draws it.
func canvasEdit(ctx *context.Context, ref anorak_service.PipelineRef, req nodeEditRequest, read pipeline.Reader, labels pipeline.Labels) {
	defaults := anorak_service.NewNodeDefaults{Label: anorak_service.RunnerLabel(labels), Login: ctx.Doer.Name, Read: read}
	workflowFile := anorak_service.IsWorkflowFilePath(req.File)
	for _, op := range req.FileOps {
		switch {
		case op.Op != "add_node":
		case workflowFile && op.Kind != string(pipeline.KindJob) && op.Kind != string(pipeline.KindWorkflow):
			ctx.JSONError(ctx.Locale.TrString("repo.pipelines_canvas_kind_pipelines_only"))
			return
		case op.Kind == string(pipeline.KindAgent) || op.Kind == string(pipeline.KindPrompt):
			choices, err := anorak_service.UserModelChoices(ctx, ctx.Doer)
			if err != nil {
				ctx.ServerError("UserModelChoices", err)
				return
			}
			if len(choices) > 0 {
				defaults.Engine = choices[0].Name
			}
		case op.Kind == string(pipeline.KindWorkflow):
			callable, err := callableFiles(ctx, ref, req.File)
			if err != nil {
				ctx.ServerError("callableFiles", err)
				return
			}
			defaults.Callable = slices.Concat(anorak_service.WithoutRemoved(callable, req.Overlay), anorak_service.CallableDrafts(req.Overlay, req.File))
		}
	}
	content, added, err := anorak_service.ApplyFileEdits(req.File, []byte(req.Content), req.FileOps, defaults)
	if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	g, errs, warnings := anorak_service.BuildGraphView(req.File, content, read, labels)
	graph := map[string]any{"graph": g, "errors": errs, "warnings": warnings}
	site := pipelineSiteOf(ctx)
	if anorak_service.IsWorkflowFilePath(req.File) {
		graph["startsOn"] = startsOnCard(ctx, site, ref, req.File, content)
	} else if isPipelineFile(req.File) {
		graph["marks"] = draftMarks(ctx, site, site.draftShown(ctx, ref), req.File, content)
	}
	if req.RunCommit != "" {
		since, ok, err := anorak_service.RunNodeChanges(ctx, site.Repo, req.RunCommit, req.File, content)
		if err != nil {
			ctx.ServerError("RunNodeChanges", err)
			return
		}
		graph["since"] = map[string]string(nil)
		if ok {
			graph["since"] = since
		}
	}
	ctx.JSON(http.StatusOK, map[string]any{"content": string(content), "graph": graph, "added": added})
}

// callableFiles are the files at the ref a workflow node of file may call, as ./<path>: pipeline files, or the repo's
// other workflow files for a workflow file.
func callableFiles(ctx *context.Context, ref anorak_service.PipelineRef, file string) ([]string, error) {
	if anorak_service.IsWorkflowFilePath(file) {
		wf, err := anorak_service.ListWorkflowFiles(ctx, pipelineSiteOf(ctx).Repo, ref.Commit)
		if err != nil {
			return nil, err
		}
		return wf.Callable(file), nil
	}
	files, err := anorak_service.ListPipelineFiles(ctx, pipelineSiteOf(ctx).Repo, ref.Commit)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, f := range files.Files {
		if f.Called {
			out = append(out, "./"+f.Path)
		}
	}
	return out, nil
}

// useFileSite sets the request's site from the file an edit is for: a workflow file's is the repo itself, and any other
// file needs a pipeline repo. A repo that isn't a pipeline repo edits only workflow files, overlay included.
func useFileSite(ctx *context.Context, file string, overlay map[string]anorak_service.FileDraft) bool {
	if anorak_service.IsWorkflowFilePath(file) {
		ctx.Data["PipelineSite"] = workflowSiteOf(ctx)
	}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isCI {
		return true
	}
	return anorak_service.IsWorkflowFilePath(file) && anorak_service.OnlyWorkflowFiles(overlay)
}

type proposeRequest struct {
	Branch    string                      `json:"branch"`
	Files     []shared_anorak.ProposeFile `json:"files"`
	Check     bool                        `json:"check"`
	NewBranch string                      `json:"new_branch"`
	Title     string                      `json:"title"`
	AddToPull int64                       `json:"add_to_pull"` // the branch's open pull request, taking the changes as a commit
	Draft     bool                        `json:"draft"`       // the doer's saved draft goes out as it is; Branch is their draft branch
	Save      bool                        `json:"save"`        // one commit straight onto Branch, for a code repository's workflow files
}

// PipelineProposePost turns a branch's changeset into a pull request: with check, it checks the files and answers the
// dialog's suggestions; else it writes one commit by the person on a new branch and opens the pull request, or with
// add_to_pull adds that commit to the branch's open pull request. Code writers of the CI repo; readers propose through
// their fork (PipelineProposer).
func PipelineProposePost(ctx *context.Context) {
	var req proposeRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the proposal is too large or isn't JSON")
		return
	}
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		drafts := make(map[string]anorak_service.FileDraft, len(req.Files))
		for _, f := range req.Files {
			drafts[f.Path] = anorak_service.FileDraft{From: f.From}
		}
		if len(drafts) == 0 || !anorak_service.OnlyWorkflowFiles(drafts) { // a repo that isn't a pipeline repo proposes its workflow files only
			ctx.JSONErrorNotFound()
			return
		}
	}
	site := pipelineSiteOf(ctx)
	in := &anorak_service.ProposalInput{
		Doer: ctx.Doer, CIRepo: site.Repo, Branch: req.Branch, NewBranch: req.NewBranch, Title: req.Title,
		AddToPull: req.AddToPull, Files: shared_anorak.ProposalFiles(req.Files), Fork: !site.Perm.CanWrite(unit.TypeCode),
		OwnDrafts: site.Perm.OnlyOwnDrafts(), Save: req.Save,
	}
	if req.Draft { // a saved draft goes out with Promote
		ctx.JSONErrorNotFound()
		return
	}
	var out any
	var err error
	if req.Check {
		var c *anorak_service.ProposalCheck
		if c, err = anorak_service.CheckProposal(ctx, in); err == nil && c.DraftBranch != "" && c.DraftBranch != req.Branch {
			var exists bool
			if exists, err = git_model.IsBranchExist(ctx, site.Repo.ID, c.DraftBranch); exists {
				c.DraftLink = site.Page("", site.RefValues("branch", c.DraftBranch))
			}
		}
		out = c
	} else {
		out, err = anorak_service.Propose(ctx, in)
	}
	shared_anorak.AnswerProposal(ctx, out, err)
}

type filesRequest struct {
	Branch  string                              `json:"branch"`
	Op      string                              `json:"op"` // create, copy, keep, rename or delete
	Path    string                              `json:"path"`
	To      string                              `json:"to"`      // a rename's new path
	Source  string                              `json:"source"`  // the file a copy starts from
	Content string                              `json:"content"` // what a kept copy holds
	Kind    string                              `json:"kind"`    // agent, prompt or tool for a blank node file
	MCP     *anorak_service.MCPServerFields     `json:"mcp"`     // + Add server's form, for a server file
	Drafts  map[string]anorak_service.FileDraft `json:"drafts"`
	// StartsOn answers "What starts it?" for a blank pipeline file made on the tab of Code, a code repo linking this one
	StartsOn string `json:"starts_on"`
	Code     string `json:"code"`
}

// PipelineFilesPost answers a file operation's changes to the branch's changeset: a new file (blank, a blank node file, a
// server file from + Add server, or a copy of another as the changeset has it) at a path nothing takes, a rename rewriting its callers, or a delete, refused while another
// file calls it. Nothing is written: the changes go out with Propose changes. PipelineProposer gates it.
func PipelineFilesPost(ctx *context.Context) {
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		ctx.JSONErrorNotFound()
		return
	}
	var req filesRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, anorak_service.MaxChangesetBody)).Decode(&req); err != nil {
		ctx.JSONError("the request is too large or isn't JSON")
		return
	}
	ref, err := anorak_service.ResolvePipelineRef(ctx, pipelineSiteOf(ctx).Repo, "branch", req.Branch)
	if req.Branch == "" || errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	switch req.Op {
	case "rename", "delete":
		op := anorak_service.FileOpInput{CIRepo: pipelineSiteOf(ctx).Repo, Commit: ref.Commit, Path: req.Path, To: req.To, Drafts: req.Drafts}
		var res *anorak_service.FileOpResult
		if req.Op == "rename" {
			res, err = anorak_service.RenamePipelineFile(ctx, op)
		} else {
			res, err = anorak_service.DeletePipelineFile(ctx, op)
		}
		if refused, ok := errors.AsType[*anorak_service.ChangesetError](err); ok {
			ctx.JSONError(refused.Message)
		} else if err != nil {
			ctx.ServerError("PipelineFileOp", err)
		} else {
			ctx.JSON(http.StatusOK, res)
		}
		return
	}
	in := anorak_service.NewFileInput{CIRepo: pipelineSiteOf(ctx).Repo, Commit: ref.Commit, Path: req.Path, Drafts: req.Drafts}
	if req.Op == "keep" {
		d, err := anorak_service.KeepCopyFile(ctx, in, req.Content)
		if refused, ok := errors.AsType[*anorak_service.ChangesetError](err); ok {
			ctx.JSONError(refused.Message)
		} else if err != nil {
			ctx.ServerError("KeepCopyFile", err)
		} else {
			ctx.JSON(http.StatusOK, map[string]any{"entries": map[string]anorak_service.FileDraft{req.Path: d}})
		}
		return
	}
	switch req.Op {
	case "create":
		in.Kind, in.MCP = pipeline.Kind(req.Kind), req.MCP
		if req.Kind == "" && req.MCP == nil && req.StartsOn != "" {
			code, err := linkingCodeRepo(ctx, req.Code)
			if err != nil {
				ctx.ServerError("linkingCodeRepo", err)
				return
			}
			if code != nil {
				in.StartsOn, in.CodeBranch = req.StartsOn, code.DefaultBranch
			}
		}
	case "copy":
		if !anorak_service.CanonicalPipelinePath(req.Source) {
			ctx.JSONError("pick the file to copy")
			return
		}
		in.Source = req.Source
	default:
		ctx.JSONError("unknown file operation")
		return
	}
	d, err := anorak_service.NewPipelineFile(ctx, in)
	if refused, ok := errors.AsType[*anorak_service.ChangesetError](err); ok {
		ctx.JSONError(refused.Message)
		return
	} else if err != nil {
		ctx.ServerError("NewPipelineFile", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"entries": map[string]anorak_service.FileDraft{req.Path: d}})
}

// readOnlyEditAt is where a read-only node page's node can be edited, and its button: the default branch, with the
// person's unsaved changes on top. A node gone there opens its file.
func readOnlyEditAt(ctx *context.Context, site *pipelineSite, file, node string) (string, string) {
	branch, label := site.Repo.DefaultBranch, "repo.pipelines_editor_edit_current"
	ref, err := anorak_service.ResolvePipelineRef(ctx, site.Repo, "branch", branch)
	if err != nil {
		return "", ""
	}
	commit := ref.Commit
	content, err := anorak_service.ReadPipelineSource(ctx, site.Repo, commit, file)
	if err != nil {
		return "", ""
	}
	if g, err := pipeline.ParseGraph(file, content); err != nil || !slices.ContainsFunc(g.Nodes, func(n pipeline.Node) bool { return n.ID == node }) {
		return site.FileLink("branch", branch, file), ctx.Locale.TrString(label)
	}
	return site.NodeLink("branch", branch, file, node, 0), ctx.Locale.TrString(label)
}

// changedSinceDraftRun is the doer's draft run (run=) whose version a commit page shows, when they have changed the
// node in their draft since; 0 otherwise.
func changedSinceDraftRun(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, file, node string) int64 {
	id := ctx.FormInt64("run")
	if id == 0 || ref.Type != "commit" {
		return 0
	}
	d, err := site.draft(ctx)
	if err != nil || d == nil || !d.Exists() {
		return 0
	}
	fr, err := anorak_service.PickedDraftRun(ctx, ctx.Doer, site.Repo, site.Code, file, d.Branch, id)
	if err != nil || fr.LastRun.CICommitSHA != ref.Commit {
		return 0
	}
	cur, err := anorak_service.ReadPipelineSource(ctx, site.Repo, d.Head, file)
	if err != nil {
		return 0
	}
	since, ok, err := anorak_service.RunNodeChanges(ctx, site.Repo, ref.Commit, file, cur)
	if err != nil {
		log.Error("RunNodeChanges(%s, %s): %v", site.Repo.FullName(), file, err)
	}
	if !ok || since[node] != "changed" {
		return 0
	}
	return id
}
