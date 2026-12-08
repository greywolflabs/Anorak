// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"path"

	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineNodeFile templates.TplName = "repo/pipelines/node_file"

// nodeFileEditorData is what the node file page's YAML editor starts from.
type nodeFileEditorData struct {
	pipelineEditing
	View        *anorak_service.NodeFileView `json:"view"` // nil for a file only the changeset has
	DraftOnly   bool                         `json:"draft_only,omitempty"`
	Uses        []nodeFileUse                `json:"uses"` // Used by, which the page redraws after every edit
	UsesUnknown string                       `json:"uses_unknown,omitempty"`
	UseLink     string                       `json:"use_link"` // a Used by row's node page, {file} and {node} replaced
	Texts       map[string]string            `json:"texts"`
	// what the form's kind cards offer, as on a node page
	Login       string                                  `json:"login,omitempty"`
	Org         string                                  `json:"org,omitempty"`
	Tools       []pipeline.ToolSpec                     `json:"tools"`
	OutputTypes []string                                `json:"output_types"`
	Models      map[string]anorak_service.EngineChoices `json:"models"`
	MCP         *pipelineMCP                            `json:"mcp,omitempty"`
}

var nodeFileTexts = []string{
	"yaml_note", "kind_agent", "kind_prompt", "kind_tool", "gone", "delete_nothing", "unapplied", "card", "runs", "name", "used_as", "description",
	"description_placeholder", "inputs_hint", "no_inputs", "input_name", "input_type", "input_default", "input_required", "default_none",
	"default_required", "options", "add_option", "add_input", "values", "per_use", "used_by", "nodes_1", "nodes_n", "sets", "defaults_only",
	"reach",
}

// nodeFileUse is a row of the node file page's Used by panel.
type nodeFileUse struct {
	anorak_service.NodeFileUse
	Link string `json:"link"`
	Base string `json:"base"` // the file's name, its path in the tooltip
}

// nodeFileUses lists the Used by rows of a node file's content, against the commit and a changeset's other files.
func nodeFileUses(ctx *context.Context, ref anorak_service.PipelineRef, file string, content []byte, overlay map[string]anorak_service.FileDraft) ([]nodeFileUse, string, error) {
	nf, _ := pipeline.ParseNodeFile(file, content)
	uses, unknown, err := anorak_service.ListNodeFileUsers(ctx, pipelineSiteOf(ctx).Repo, ref.Commit, file, nf, overlay)
	if err != nil {
		return nil, "", err
	}
	rows := make([]nodeFileUse, 0, len(uses))
	for _, u := range uses {
		rows = append(rows, nodeFileUse{NodeFileUse: u, Link: pipelineSiteOf(ctx).NodeLink(ref.Type, ref.Name, u.File, u.Node, 0), Base: path.Base(u.File)})
	}
	return rows, unknown, nil
}

// PipelineNodeFile is a node file's page: its YAML, which code writers edit on a branch, and the nodes using it.
func PipelineNodeFile(ctx *context.Context, file string) {
	ref, ok := pipelineRef(ctx)
	if !ok {
		return
	}
	ciRepo := pipelineSiteOf(ctx).Repo
	data := nodeFileEditorData{pipelineEditing: pipelineEditingFor(ctx, ref, file), Texts: map[string]string{}}
	data.UseLink = pipelineSiteOf(ctx).Page("/{file}/{node}", refQuery(ref.Type, ref.Name))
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
		ctx.Data["NodeFileTooLarge"] = true
	case err != nil:
		ctx.ServerError("ReadPipelineSource", err)
		return
	default:
		data.View = anorak_service.BuildNodeFileView(file, content)
		data.Content = string(content)
		if data.ReadOnly == "" {
			if data.Blob, err = anorak_service.PipelineFileBlobID(ctx, ciRepo, ref.Commit, file); err != nil {
				ctx.ServerError("PipelineFileBlobID", err)
				return
			}
		}
	}
	kind := pipeline.Kind("")
	if data.View != nil {
		kind = data.View.Kind
	}
	data.Uses, data.UsesUnknown, err = nodeFileUses(ctx, ref, file, content, nil)
	if err != nil {
		ctx.ServerError("ListNodeFileUsers", err)
		return
	}
	for _, k := range nodeEditorTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	for _, k := range canvasTexts {
		data.Texts[k] = ctx.Locale.TrString("repo.pipelines_canvas_" + k)
	}
	for _, k := range nodeFileTexts {
		data.Texts["node_file_"+k] = ctx.Locale.TrString("repo.pipelines_node_file_" + k)
	}
	data.Texts["node_file_unused"] = ctx.Locale.TrString("repo.pipelines_node_file_unused", ciRepo.FullName())
	if !setNodeFileChoices(ctx, &data) {
		return
	}
	if kind == pipeline.KindTool || kind == pipeline.KindAgent || kind == "" {
		var ok bool
		if data.MCP, ok = pipelineMCPFor(ctx, ref); !ok {
			return
		}
	}
	b, err := json.Marshal(data)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return
	}
	site := pipelineSiteOf(ctx)
	list := site.Page("", url.Values{"ref_type": {ref.Type}, "ref": {ref.Name}})
	ctx.Data["NodeFileBack"], ctx.Data["NodeFileBackText"] = list, ctx.Locale.TrString("repo.pipelines")
	from := ctx.FormString("file")
	if !anorak_service.CanonicalPipelinePath(from) {
		from = ""
	}
	if from != "" {
		ctx.Data["NodeFileBack"], ctx.Data["NodeFileBackText"] = list+"&file="+url.QueryEscape(from), from
		if node := ctx.FormString("node"); pipeline.IsNodeID(node) {
			ctx.Data["NodeFileBack"], ctx.Data["NodeFileBackText"] = site.NodeLink(ref.Type, ref.Name, from, node, 0), node
		}
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines")
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesFiles) {
		return
	}
	setPipelineRef(ctx, ref)
	ctx.Data["ListNodeFile"] = file
	if !setPageList(ctx, from) {
		return
	}
	ctx.Data["NodeFilePath"] = file
	ctx.Data["NodeFileKind"] = string(kind)
	ctx.Data["NodeFileVisual"] = data.View != nil && data.View.YAMLError == ""
	ctx.Data["NodeFileUses"] = data.Uses
	ctx.Data["NodeFileUsesUnknown"] = data.UsesUnknown
	ctx.Data["NodeFileEditor"] = string(b)
	ctx.HTML(http.StatusOK, tplPipelineNodeFile)
}

// setNodeFileChoices fills what the form's kind cards offer, as setNodeEditor does for a node page.
func setNodeFileChoices(ctx *context.Context, data *nodeFileEditorData) bool {
	data.Tools, data.OutputTypes = pipeline.Tools(), pipeline.OutputTypes
	if pipelineSiteOf(ctx).Repo.Owner.IsOrganization() {
		data.Org = pipelineSiteOf(ctx).Repo.Owner.Name
	}
	if ctx.Doer != nil {
		data.Login = ctx.Doer.Name
	}
	data.Models = engineModels(ctx)
	return data.Models != nil
}

// engineModels are the models and efforts per engine from the hosts the viewer may sign in on; nil after a server error.
func engineModels(ctx *context.Context) map[string]anorak_service.EngineChoices {
	var choices []anorak_service.EngineChoices
	if ctx.Doer != nil {
		var err error
		if choices, err = anorak_service.UserModelChoices(ctx, ctx.Doer); err != nil {
			ctx.ServerError("UserModelChoices", err)
			return nil
		}
	}
	models := map[string]anorak_service.EngineChoices{}
	for _, in := range pipeline.Kinds()[pipeline.KindAgent].Inputs { // prompt nodes take the same engines
		if in.Name == "engine" {
			for _, engine := range in.Choices {
				models[engine] = anorak_service.ChoicesFor(choices, engine)
			}
		}
	}
	return models
}
