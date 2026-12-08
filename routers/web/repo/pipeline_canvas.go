// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// canvasKind is one entry of + Add node.
type canvasKind struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Off         string `json:"off,omitempty"` // why it can't be added now
	// a node file of nodes/: the kind it runs as, ./nodes/<name>.yaml, and its description as the entry's tooltip
	Base  string `json:"base,omitempty"`
	Uses  string `json:"uses,omitempty"`
	Title string `json:"title,omitempty"`
}

// canvasEditorData is what the file page's canvas edits from.
type canvasEditorData struct {
	pipelineEditing
	Kinds        []canvasKind      `json:"kinds,omitempty"`
	NodesSection string            `json:"nodes_section,omitempty"` // the header above the node files in + Add node
	Callable     []string          `json:"callable,omitempty"`      // the files a new workflow node may call, ./<path>
	Texts        map[string]string `json:"texts"`
	// DraftOnly is a file only the changeset has: the canvas draws it from there, or says it isn't on the branch
	DraftOnly bool     `json:"draft_only,omitempty"`
	Triggers  []string `json:"triggers,omitempty"`   // the triggers running the file that the viewer can see, "owner/repo › name"
	KindsNote string   `json:"kinds_note,omitempty"` // under + Add node's entries: why a workflow file's are greyed
	MoveLink  string   `json:"move_link,omitempty"`  // and, for who may, the offer to move the repo's workflows to pipelines
}

// canvasTexts are the canvas's own strings, each repo.pipelines_canvas_<key>; the save bar's come from the node page's.
var canvasTexts = []string{
	"add_node",
	"move_workflows",
	"snap",
	"snap_title",
	"tidy",
	"tidy_title",
	"open",
	"add_after",
	"rename",
	"rename_title",
	"rename_label",
	"delete_title",
	"delete_then",
	"delete_first",
	"delete_nothing",
	"and",
	"node_menu",
	"file_menu",
	"make_copy",
	"no_nodes",
	"rename_file",
	"rename_file_title",
	"rename_file_label",
	"rename_callers",
	"file_triggers_rename",
	"delete_file",
	"delete_file_title",
	"delete_file_new",
	"delete_file_nothing",
	"file_triggers_delete",
	"file_deleted",
	"file_renamed",
	"checking",
	"your_node",
	"your_agent",
	"your_prompt",
	"your_tool",
}

// setCanvasEditor fills the file page's canvas data: for code writers on a branch, where its edits go and which nodes
// + Add node offers.
// A workflow file (files nil) offers jobs and workflow nodes calling the repo's other workflow files.
func setCanvasEditor(ctx *context.Context, site *pipelineSite, ref anorak_service.PipelineRef, view *pipelineFileView, files *anorak_service.PipelineFiles, runs *anorak_service.PipelineFileRuns) bool {
	data := canvasEditorData{pipelineEditing: siteEditingFor(ctx, site, ref, view.Path), Texts: map[string]string{}}
	switch data.ReadOnly {
	case "in_draft":
		ctx.Data["PipelineDraftNote"] = ctx.Locale.Tr("repo.pipelines_builder_read_only_in_draft", data.Draft.DraftLink)
	case "others_draft":
		ctx.Data["PipelineDraftNote"] = ctx.Locale.Tr("repo.pipelines_builder_read_only_others_draft", data.ReadOnlyWhy)
	}
	if view.Missing && data.ReadOnly != "" {
		return true
	}
	if data.ReadOnly == "" {
		blob, ok := pipelineBlob(ctx, site, ref, view)
		if !ok {
			return false
		}
		data.Content, data.Blob, data.DraftOnly = string(view.Content), blob, view.Missing
		labels, err := anorak_service.RunnerLabelsOf(ctx, site.Repo)
		if err != nil {
			ctx.ServerError("RunnerLabelsOf", err)
			return false
		}
		if files == nil {
			wf, err := anorak_service.ListWorkflowFiles(ctx, site.Repo, ref.Commit)
			if err != nil {
				ctx.ServerError("ListWorkflowFiles", err)
				return false
			}
			data.Callable = wf.Callable(view.Path)
			data.Kinds = workflowCanvasKinds(ctx, anorak_service.RunnerLabel(labels), len(data.Callable) > 0, wf.Dir)
			data.KindsNote = ctx.Locale.TrString("repo.pipelines_canvas_kinds_note_workflow")
			data.MoveLink = workflowMoveLink(ctx, site.Repo)
		} else {
			for _, f := range files.Files {
				if f.Called && f.Path != view.Path {
					data.Callable = append(data.Callable, "./"+f.Path)
				}
			}
			data.Kinds = canvasKinds(ctx, anorak_service.RunnerLabel(labels), len(data.Callable) > 0, files.Nodes)
			data.NodesSection = ctx.Locale.TrString("repo.pipelines_canvas_nodes_from", site.Repo.FullName())
		}
		if runs != nil {
			for _, t := range slices.Concat(runs.Triggers, runs.OtherTriggers) { // a rename or delete strands every repo's triggers
				data.Triggers = append(data.Triggers, t.Repo.FullName()+" › "+t.Trigger.Name)
			}
		}
	}
	for _, k := range nodeEditorTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	for _, k := range canvasTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_canvas_" + k)
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["CanvasEditor"] = string(b)
	ctx.Data["CanvasEditable"] = data.ReadOnly == ""
	if data.ReadOnly == "others_draft" && data.Draft != nil { // the canvas stays read-only; the ask bar mounts alone
		ask, err := json.Marshal(map[string]any{
			"source": map[string]any{"repo": data.Repo, "branch": data.Draft.Branch, "file": data.File, "content": "", "blob": "", "draft": data.Draft},
			"texts":  data.Texts,
		})
		if err != nil {
			ctx.ServerError("Marshal", err)
			return false
		}
		ctx.Data["PipelineAskBar"] = string(ask)
	}
	return true
}

// canvasKinds lists + Add node's entries in the mockup's order: jobs and workflow nodes, the built-in kinds the registry
// marks implemented, then the node files that validate, in kind order.
func canvasKinds(ctx *context.Context, label string, callable bool, nodes []anorak_service.NodeFileSummary) []canvasKind {
	tr := func(key string, args ...any) string {
		return ctx.Locale.TrString("repo.pipelines_canvas_kind_"+key, args...)
	}
	job := canvasKind{Kind: string(pipeline.KindJob), Name: tr("job"), Description: tr("job_desc", label)}
	if label == "" {
		job.Description, job.Off = tr("job_desc_none"), tr("job_off")
	}
	workflow := canvasKind{Kind: string(pipeline.KindWorkflow), Name: tr("workflow"), Description: tr("workflow_desc")}
	if !callable {
		workflow.Off = tr("workflow_off")
	}
	out := []canvasKind{job, workflow}
	specs := pipeline.Kinds()
	for _, k := range []pipeline.Kind{pipeline.KindAgent, pipeline.KindPrompt, pipeline.KindApproval, pipeline.KindTool} {
		if specs[k].Implemented {
			out = append(out, canvasKind{Kind: string(k), Name: tr(string(k)), Description: tr(string(k) + "_desc")})
		}
	}
	for _, n := range nodes {
		if !n.Broken && specs[n.Kind].Implemented {
			out = append(out, canvasKind{
				Kind: string(pipeline.KindCustom), Name: n.Name, Base: string(n.Kind), Uses: "./" + n.Path, Title: n.Description,
				Description: ctx.Locale.TrString("repo.pipelines_canvas_your_node", n.Path, ctx.Locale.TrString("repo.pipelines_canvas_your_"+string(n.Kind))),
			})
		}
	}
	return out
}

// workflowCanvasKinds is + Add node in a workflow file: jobs and workflow nodes, and Anorak's own nodes greyed, since a
// workflow file runs on its repo's events with no one to act for.
func workflowCanvasKinds(ctx *context.Context, label string, callable bool, dir string) []canvasKind {
	out := canvasKinds(ctx, label, callable, nil)
	out[1].Description = ctx.Locale.TrString("repo.pipelines_canvas_kind_workflow_desc_workflow", dir)
	if !callable {
		out[1].Off = ctx.Locale.TrString("repo.pipelines_canvas_kind_workflow_off_workflow", dir)
	}
	for i := 2; i < len(out); i++ {
		out[i].Off = ctx.Locale.TrString("repo.pipelines_canvas_kind_pipelines_only")
	}
	return out
}

// filesEditorData is what the file list's + New file and its dialog work from, for code writers on a branch.
type filesEditorData struct {
	Repo        string                           `json:"repo"`
	Branch      string                           `json:"branch"`
	FilesLink   string                           `json:"files_link"` // POST: a new file's draft
	FileLink    string                           `json:"file_link"`  // a file's page on this branch, its path appended
	NodeLink    string                           `json:"node_link"`  // a node file's page on this branch, {path} replaced by its path
	Files       []string                         `json:"files"`      // the branch's pipeline files, which a copy may start from
	Nodes       []anorak_service.NodeFileSummary `json:"nodes"`      // the node files read at the commit, which the changeset goes on top of
	NodeFiles   int                              `json:"node_files"` // and how many there are
	Texts       map[string]string                `json:"texts"`
	StartsOn    *startsOnAsk                     `json:"starts_on,omitempty"` // a repository's own store: New pipeline asks what starts it
	SecretHint  string                           `json:"secret_hint"`         // where + Add server's secret comes from, as this tab says it
	SecretNames []mcpSecretSuggestion            `json:"secret_names,omitempty"`
	NewStore    bool                             `json:"new_store,omitempty"` // FilesLink makes the code repo's pipeline store first
}

// startsOnAsk is the New pipeline dialog's "What starts it?": its choices, and the code repo's default branch the first
// one's push names.
type startsOnAsk struct {
	Choices []string `json:"choices"`
	Branch  string   `json:"branch"`
}

func newStartsOnAsk(branch string) *startsOnAsk {
	a := &startsOnAsk{Branch: branch}
	for _, c := range anorak_service.StartsOnChoices {
		a.Choices = append(a.Choices, c.Key)
	}
	return a
}

// isOwnStoreOf reports whether repo is code's own pipeline store.
func isOwnStoreOf(ctx *context.Context, repo, code *repo_model.Repository) bool {
	of, err := anorak_model.StoreCodeRepo(ctx, repo.ID)
	return err == nil && of != nil && of.ID == code.ID
}

var filesTexts = []string{
	"new_title", "new_node_title", "copy_title", "name", "name_hint", "node_name_hint", "start_from", "blank", "blank_agent",
	"blank_prompt", "blank_tool", "copy_of", "create", "cancel", "new_tag", "renamed_tag", "deleted_tag", "renamed_from", "no_storage",
	"node_used_none", "starts_on", "starts_on_push_pr", "starts_on_schedule", "starts_on_issue", "starts_on_manual",
	"starts_on_none", "starts_on_hint", "add_server", "server_title", "server_name",
	"server_name_hint", "server_url", "server_url_hint", "server_secret", "server_secret_note", "server_description", "optional",
	"add", "server_problem",
}

// nodeSummaryTexts are the Your nodes line's strings, each repo.pipelines_builder_node_<key>.
var nodeSummaryTexts = []string{"counts", "broken", "first", "count_agent_1", "count_agent_n", "count_prompt_1", "count_prompt_n", "count_tool_1", "count_tool_n"}

// setFilesEditor fills the file list's editor data for code writers on a branch.
func setFilesEditor(ctx *context.Context, ref anorak_service.PipelineRef, files *anorak_service.PipelineFiles) bool {
	e := pipelineEditingFor(ctx, ref, "")
	if e.ReadOnly != "" {
		return true
	}
	site := pipelineSiteOf(ctx)
	data := filesEditorData{
		Repo: e.Repo, Branch: e.Branch, FilesLink: site.Post("files"),
		// on production a draft saver's new files open in their draft, where they went
		FileLink: site.Page("", url.Values{"ref_type": {ref.Type}, "ref": {e.Branch}}) + "&file=",
		NodeLink: site.Page("/{path}", url.Values{"ref_type": {ref.Type}, "ref": {e.Branch}}),
		Files:    []string{}, Texts: map[string]string{}, Nodes: files.Nodes, NodeFiles: files.NodeFiles,
	}
	for _, f := range files.Files {
		if !f.Broken {
			data.Files = append(data.Files, f.Path)
		}
	}
	if site.Code != nil && isOwnStoreOf(ctx, site.Repo, site.Code) {
		data.StartsOn = newStartsOnAsk(site.Code.DefaultBranch)
	}
	data.SecretHint = mcpSecretHint(ctx)
	names, ok := mcpSecretNamesFor(ctx)
	if !ok {
		return false
	}
	data.SecretNames = names
	for _, k := range filesTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_files_" + k)
	}
	for _, k := range nodeSummaryTexts {
		data.Texts["node_"+k] = ctx.Locale.TrString("repo.pipelines_builder_node_" + k)
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["FilesEditor"] = string(b)
	return true
}
