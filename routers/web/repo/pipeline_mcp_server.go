// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"

	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineMCPServer templates.TplName = "repo/pipelines/mcp_server"

// mcpServerRow is a server file under MCP servers.
type mcpServerRow struct {
	anorak_service.MCPServerSummary
	Link string
	Text string
}

// setMCPServerRows fills MCP servers: one row per server file at the commit, with how many nodes use it.
func setMCPServerRows(ctx *context.Context, ref anorak_service.PipelineRef, selected string) bool {
	site := pipelineSiteOf(ctx)
	servers, err := anorak_service.ListMCPServerSummaries(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("ListMCPServerSummaries", err)
		return false
	}
	q := listWorkflowRef(ctx, site)
	q.Set("ref_type", ref.Type)
	q.Set("ref", ref.Name)
	if selected != "" {
		q.Set("file", selected)
	}
	rows := make([]mcpServerRow, 0, len(servers))
	for _, s := range servers {
		r := mcpServerRow{MCPServerSummary: s, Link: site.Page("/"+util.PathEscapeSegments(s.Path), q)}
		var used string
		switch {
		case s.UsedUnknown && s.UsedBy == 0:
			used = ctx.Locale.TrString("repo.pipelines_builder_mcp_used_unknown_none")
		case s.UsedUnknown:
			used = ctx.Locale.TrString("repo.pipelines_builder_mcp_used_unknown", s.UsedBy)
		case s.UsedBy == 0:
			used = ctx.Locale.TrString("repo.pipelines_builder_mcp_used_none")
		default:
			used = string(ctx.Locale.TrN(s.UsedBy, "repo.pipelines_builder_mcp_used_1", "repo.pipelines_builder_mcp_used_n", s.UsedBy))
		}
		switch {
		case s.Problem != "":
			r.Text = ctx.Locale.TrString("repo.pipelines_builder_mcp_problem")
		case s.Description != "":
			r.Text = s.Description + " · " + used
		default:
			r.Text = used
		}
		rows = append(rows, r)
	}
	ctx.Data["MCPServerRows"] = rows
	return true
}

// mcpServerEditorData is what the server page's form starts from.
type mcpServerEditorData struct {
	pipelineEditing
	View        *anorak_service.MCPServerView `json:"view"` // nil for a file only the changeset has
	DraftOnly   bool                          `json:"draft_only,omitempty"`
	Uses        []anorak_service.MCPServerUse `json:"uses"`
	UsesUnknown string                        `json:"uses_unknown,omitempty"`
	UseLink     string                        `json:"use_link"`      // a Used by row's node page, {file} and {node} replaced
	UseFileLink string                        `json:"use_file_link"` // a Used by row's node file page, {file} replaced
	SecretHint  string                        `json:"secret_hint"`   // where the secret a header names comes from, as this tab says it
	SecretNames []mcpSecretSuggestion         `json:"secret_names,omitempty"`
	TestLink    string                        `json:"test_link,omitempty"` // POST: Test connection with the form as it is now
	TestOff     string                        `json:"test_off,omitempty"`  // why the viewer can't test
	// Allow is the viewer's allowance of a program server as the commit reads it, and AllowLink where it's given or removed
	Allow     *anorak_service.MCPAllowanceView `json:"allow,omitempty"`
	AllowLink string                           `json:"allow_link,omitempty"`
	Commit    string                           `json:"commit"`
	Texts     map[string]string                `json:"texts"`
}

// mcpServerTexts are the server page's own strings, each repo.pipelines_mcp_<key>.
var mcpServerTexts = []string{
	"server", "url", "url_placeholder", "description", "description_placeholder", "headers", "headers_hint", "header_name",
	"header_text", "header_secret", "no_secret", "no_headers", "add_header", "headers_note", "raw_header", "used_by", "nodes_1",
	"nodes_n", "unused", "reach", "yaml_note", "gone", "delete_nothing", "unapplied", "test", "testing", "test_ok", "test_more",
	"write", "read_only", "test_refused", "kind_url", "kind_program", "command", "command_hint", "args", "args_each", "args_hint",
	"env", "env_hint", "no_env", "add_env", "env_note", "allow_title", "allow_none", "allow_ok", "allow_changed", "allow_body",
	"allow_button", "allow_again", "allowed_on", "allowed_note", "allow_remove", "allow_changed_note", "allow_new",
	"allowed_before", "allowed_earlier", "allow_saved", "raw_args", "signs_in", "sign_in_secret", "sign_in_person",
	"sign_in_person_note", "client_id", "client_id_optional", "secret_from", "oauth_note", "callback", "test_ok_as_you",
	"test_as_you_note", "connect", "replace_header",
}

// mcpServerUseRow is a row of the server page's Used by panel, as the template draws it before the form loads.
type mcpServerUseRow struct {
	anorak_service.MCPServerUse
	Link string
	Base string
}

// PipelineMCPServer is an MCP server file's page: its form and YAML, which code writers edit on a branch, and the nodes
// using it.
func PipelineMCPServer(ctx *context.Context, file string) {
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	site := pipelineSiteOf(ctx)
	ciRepo := site.Repo
	data := mcpServerEditorData{pipelineEditing: pipelineEditingFor(ctx, ref, file), Commit: ref.Commit, Texts: map[string]string{}}
	data.UseLink = site.Page("/{file}/{node}", refQuery(ref.Type, ref.Name))
	data.UseFileLink = site.Page("/{file}", refQuery(ref.Type, ref.Name))
	content, err := anorak_service.ReadPipelineSource(ctx, ciRepo, ref.Commit, file)
	switch {
	case errors.Is(err, util.ErrNotExist):
		free := false
		if data.ReadOnly == "" {
			if free, err = anorak_service.PipelinePathFree(ctx, ciRepo, ref.Commit, file); err != nil {
				ctx.ServerError("PipelinePathFree", err)
				return
			}
		}
		if !free {
			ctx.NotFound(nil)
			return
		}
		data.DraftOnly = true // the writer's changeset has it, or the page says it's gone
	case errors.Is(err, anorak_service.ErrPipelineFileTooLarge):
		ctx.Data["MCPServerTooLarge"] = true
	case err != nil:
		ctx.ServerError("ReadPipelineSource", err)
		return
	default:
		data.View = anorak_service.BuildMCPServerView(file, content)
		data.Content = string(content)
		if s, ok := anorak_service.ProgramServerOf(file, content); ok && ctx.Doer != nil {
			if data.Allow, err = anorak_service.MCPAllowanceOf(ctx, ctx.Doer, ciRepo, s); err != nil {
				ctx.ServerError("MCPAllowanceOf", err)
				return
			}
			data.AllowLink = site.Page("/mcp-allow", url.Values{})
		}
		if data.ReadOnly == "" {
			if data.Blob, err = anorak_service.PipelineFileBlobID(ctx, ciRepo, ref.Commit, file); err != nil {
				ctx.ServerError("PipelineFileBlobID", err)
				return
			}
		}
	}
	data.Uses, data.UsesUnknown, err = anorak_service.ListMCPServerUsers(ctx, ciRepo, ref.Commit, fileStem(file), nil)
	if err != nil {
		ctx.ServerError("ListMCPServerUsers", err)
		return
	}
	for _, k := range nodeEditorTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	for _, k := range canvasTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_canvas_" + k)
	}
	for _, k := range mcpServerTexts {
		data.Texts["mcp_"+k] = ctx.Locale.TrString("repo.pipelines_mcp_" + k)
	}
	data.Texts["mcp_unused"] = ctx.Locale.TrString("repo.pipelines_mcp_unused", fileStem(file))
	data.SecretHint = mcpSecretHint(ctx)
	switch code := site.Code; {
	case code == nil:
		data.TestOff = ctx.Locale.TrString("repo.pipelines_mcp_test_off_ci")
	case code.IsArchived:
		data.TestOff = ctx.Locale.TrString("repo.pipelines_mcp_test_off_archived", code.FullName())
	case !mcpUsesSecrets(ctx, code):
		data.TestOff = ctx.Locale.TrString("repo.pipelines_mcp_test_off_perm", code.FullName())
	default:
		data.TestLink = site.Page("/mcp-test", url.Values{})
		data.Texts["mcp_test_note"] = ctx.Locale.TrString("repo.pipelines_mcp_test_note", code.FullName())
		data.Texts["mcp_test_note_program"] = ctx.Locale.TrString("repo.pipelines_mcp_test_note_program", code.FullName())
	}
	if data.ReadOnly == "" {
		if data.SecretNames, ok = mcpSecretNamesFor(ctx); !ok {
			return
		}
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	rows := make([]mcpServerUseRow, 0, len(data.Uses))
	for _, u := range data.Uses {
		r := mcpServerUseRow{MCPServerUse: u, Base: path.Base(u.File), Link: site.Page("/"+util.PathEscapeSegments(u.File), refQuery(ref.Type, ref.Name))}
		if u.Node != "" {
			r.Link = site.NodeLink(ref.Type, ref.Name, u.File, u.Node, 0)
		}
		rows = append(rows, r)
	}
	list := site.Page("", url.Values{"ref_type": {ref.Type}, "ref": {ref.Name}})
	ctx.Data["MCPServerBack"], ctx.Data["MCPServerBackText"] = list, ctx.Locale.TrString("repo.pipelines")
	from := ctx.FormString("file")
	if !anorak_service.CanonicalPipelinePath(from) {
		from = ""
	}
	if from != "" {
		ctx.Data["MCPServerBack"], ctx.Data["MCPServerBackText"] = list+"&file="+url.QueryEscape(from), from
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	setPipelineRef(ctx, ref)
	ctx.Data["ListMCP"] = file
	if !setPageList(ctx, from) {
		return
	}
	ctx.Data["MCPServerPath"] = file
	ctx.Data["MCPServerName"] = fileStem(file)
	ctx.Data["MCPServerVisual"] = data.View != nil && data.View.Problem == ""
	ctx.Data["MCPServerUses"] = rows
	ctx.Data["MCPServerUsesUnknown"] = data.UsesUnknown
	ctx.Data["MCPServerEditor"] = string(b)
	ctx.HTML(http.StatusOK, tplPipelineMCPServer)
}

// mcpSecretHint says where a header's secret comes from: the code repo's or its owner's Actions secrets, or on the CI
// repo's own tab, those of every code repo that runs these pipelines.
func mcpSecretHint(ctx *context.Context) string {
	if site := pipelineSiteOf(ctx); site.Code != nil {
		return ctx.Locale.TrString("repo.pipelines_mcp_secret_hint_code", site.Code.FullName())
	}
	return ctx.Locale.TrString("repo.pipelines_mcp_secret_hint_ci")
}

// mcpServerEdit applies a server page's form edits, or checks its YAML as it is, and answers the new draft with its form
// and Used by. A refused edit answers the field it's about.
func mcpServerEdit(ctx *context.Context, ref anorak_service.PipelineRef, req nodeEditRequest) {
	content, err := anorak_service.ApplyMCPServerEdits(req.File, []byte(req.Content), req.MCPOps)
	if refused, ok := errors.AsType[*anorak_service.MCPEditError](err); ok {
		ctx.JSON(http.StatusBadRequest, map[string]string{"errorMessage": refused.Message, "field": refused.Field})
		return
	} else if err != nil {
		ctx.JSONError(err.Error())
		return
	}
	uses, unknown, err := anorak_service.ListMCPServerUsers(ctx, pipelineSiteOf(ctx).Repo, ref.Commit, fileStem(req.File), req.Overlay)
	if err != nil {
		ctx.ServerError("ListMCPServerUsers", err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{
		"content": string(content), "view": anorak_service.BuildMCPServerView(req.File, content), "server": anorak_service.MCPServerMetaOf(req.File, content),
		"uses": uses, "uses_unknown": unknown,
	})
}

func fileStem(p string) string {
	return strings.TrimSuffix(strings.TrimSuffix(path.Base(p), ".yaml"), ".yml")
}
