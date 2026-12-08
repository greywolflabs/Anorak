// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// pipelineMCP is what the tool pickers offer of the CI commit's MCP servers: the servers, and where a server's tools
// are listed by a POST, or why the viewer can't list them: no_code_repo, no_actions_write.
type pipelineMCP struct {
	Servers   []anorak_service.MCPServerEntry `json:"servers"`
	ToolsLink string                          `json:"tools_link,omitempty"` // the server's name appended
	Off       string                          `json:"off,omitempty"`
}

// pipelineMCPFor reads the commit's MCP servers for the tool pickers; nil without any.
func pipelineMCPFor(ctx *context.Context, ref anorak_service.PipelineRef) (*pipelineMCP, bool) {
	site := pipelineSiteOf(ctx)
	servers, err := anorak_service.ListMCPServers(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("ListMCPServers", err)
		return nil, false
	}
	if len(servers) == 0 {
		return nil, true
	}
	m := &pipelineMCP{Servers: servers}
	switch {
	case site.Code == nil:
		m.Off = "no_code_repo"
	case ctx.Doer == nil || !ctx.Repo.Permission.CanWrite(unit.TypeActions):
		m.Off = "no_actions_write"
	default:
		m.ToolsLink = site.Page("/mcp-tools", url.Values{"ref_type": {"commit"}, "ref": {ref.Commit}}) + "&server="
	}
	return m, true
}

// PipelineMCPToolsJSON lists one of the CI commit's MCP servers' tools for a code repo's node editor, signed in with
// the code repo's Actions secrets. Only people who can change its Actions may, as they can use those secrets in a
// workflow already. It's a POST, so the cross-origin check refuses one another site sends with their cookies.
func PipelineMCPToolsJSON(ctx *context.Context) {
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isCI {
		ctx.JSONErrorNotFound()
		return
	}
	site, _, ok := codePipelineSite(ctx)
	if !ok {
		return
	} else if site == nil {
		ctx.JSONErrorNotFound()
		return
	}
	if !ctx.Repo.Permission.CanWrite(unit.TypeActions) {
		ctx.JSON(http.StatusForbidden, map[string]string{"errorMessage": ctx.Locale.TrString("repo.pipelines_editor_mcp_off_no_actions_write")})
		return
	}
	server := ctx.FormString("server")
	if !pipeline.IsMCPServerName(server) {
		ctx.JSONErrorNotFound()
		return
	}
	ref, err := anorak_service.ResolvePipelineRef(ctx, site.Repo, ctx.FormString("ref_type"), ctx.FormString("ref"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	read, done, err := anorak_service.CICommitReader(ctx, site.Repo, ref.Commit)
	if err != nil {
		ctx.ServerError("CICommitReader", err)
		return
	}
	defer done()
	list, err := anorak_service.ListMCPTools(ctx, ctx.Doer, site.Code, site.Repo, read, server)
	if err != nil {
		ctx.ServerError("ListMCPTools", err)
		return
	}
	ctx.JSON(http.StatusOK, list)
}

// mcpUsesSecrets reports whether the viewer may use a code repo's Actions secrets from the builder: people who can
// change its code and its Actions, who could use them in a workflow already. code is nil on the CI repo's own tab.
func mcpUsesSecrets(ctx *context.Context, code *repo_model.Repository) bool {
	return code != nil && !code.IsArchived && ctx.Doer != nil && ctx.Repo.Permission.CanWrite(unit.TypeCode) && ctx.Repo.Permission.CanWrite(unit.TypeActions)
}

// mcpSecretSuggestion is a secret name "Signs in with" offers, and whose secret it is.
type mcpSecretSuggestion struct {
	Name string `json:"name"`
	From string `json:"from"`
}

// mcpSecretNamesFor lists the code repo's and its owner's secret names for the people who may use them; nil for
// everyone else, who type the name.
func mcpSecretNamesFor(ctx *context.Context) ([]mcpSecretSuggestion, bool) {
	code := pipelineSiteOf(ctx).Code
	if !mcpUsesSecrets(ctx, code) {
		return nil, true
	}
	names, err := anorak_service.MCPSecretNames(ctx, code)
	if err != nil {
		ctx.ServerError("MCPSecretNames", err)
		return nil, false
	}
	if err := code.LoadOwner(ctx); err != nil {
		ctx.ServerError("LoadOwner", err)
		return nil, false
	}
	owner := ctx.Locale.TrString("repo.pipelines_mcp_secret_from_user", code.OwnerName)
	if code.Owner.IsOrganization() {
		owner = ctx.Locale.TrString("repo.pipelines_mcp_secret_from_org", code.OwnerName)
	}
	out := make([]mcpSecretSuggestion, 0, len(names))
	for _, n := range names {
		s := mcpSecretSuggestion{Name: n.Name, From: code.FullName()}
		if n.Owner {
			s.From = owner
		}
		out = append(out, s)
	}
	return out, true
}

// mcpTestRequest is a server page's form as it is now.
type mcpTestRequest struct {
	File    string `json:"file"`
	Content string `json:"content"`
}

// PipelineMCPTestJSON is a server page's Test connection on a code repo's tab: it lists the tools of the unsaved form,
// signed in with the code repo's Actions secrets, for the people who may use them. Nothing is cached, saved or called.
// It's a POST, so the cross-origin check refuses one another site sends with their cookies.
func PipelineMCPTestJSON(ctx *context.Context) {
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); isCI {
		ctx.JSONErrorNotFound()
		return
	}
	var req mcpTestRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 8*pipeline.MaxMCPServerFileSize)).Decode(&req); err != nil {
		ctx.JSONError("the server file is too large or isn't JSON")
		return
	}
	if !pipeline.IsMCPServerPath(req.File) {
		ctx.JSONErrorNotFound()
		return
	}
	site, _, ok := codePipelineSite(ctx)
	if !ok {
		return
	} else if site == nil {
		ctx.JSONErrorNotFound()
		return
	}
	if site.Code.IsArchived {
		ctx.JSON(http.StatusForbidden, map[string]string{"errorMessage": ctx.Locale.TrString("repo.pipelines_mcp_test_off_archived", site.Code.FullName())})
		return
	}
	if !mcpUsesSecrets(ctx, site.Code) {
		ctx.JSON(http.StatusForbidden, map[string]string{"errorMessage": ctx.Locale.TrString("repo.pipelines_mcp_test_off_perm", site.Code.FullName())})
		return
	}
	check, err := anorak_service.CheckMCPConnection(ctx, ctx.Doer, site.Code, site.Repo, req.File, []byte(req.Content))
	if err != nil {
		ctx.ServerError("CheckMCPConnection", err)
		return
	}
	ctx.JSON(http.StatusOK, check)
}

// mcpAllowRequest is a program server page's Allow or Remove: the definition the page showed, at its commit.
type mcpAllowRequest struct {
	File   string `json:"file"`
	Commit string `json:"commit"`
	Digest string `json:"digest"`
	Remove bool   `json:"remove"`
}

// PipelineMCPAllowJSON gives or removes the signed-in person's own allowance of a program server, so it may start in
// their account on an agent host. It's a POST, so the cross-origin check refuses one another site sends with their
// cookies.
func PipelineMCPAllowJSON(ctx *context.Context) {
	var req mcpAllowRequest
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 4*1024)).Decode(&req); err != nil {
		ctx.JSONError("the request isn't JSON")
		return
	}
	if !pipeline.IsMCPServerPath(req.File) {
		ctx.JSONErrorNotFound()
		return
	}
	site := pipelineSiteOf(ctx)
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		var ok bool
		if site, _, ok = codePipelineSite(ctx); !ok {
			return
		} else if site == nil {
			ctx.JSONErrorNotFound()
			return
		}
	}
	ciRepo := site.Repo
	ref, err := anorak_service.ResolvePipelineRef(ctx, ciRepo, "commit", req.Commit)
	if errors.Is(err, util.ErrNotExist) {
		ctx.JSONErrorNotFound()
		return
	} else if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	err = anorak_service.AllowMCPProgramAt(ctx, ctx.Doer, ciRepo, ref.Commit, req.File, req.Digest, req.Remove)
	switch {
	case errors.Is(err, anorak_service.ErrMCPDefinitionMoved):
		ctx.JSON(http.StatusConflict, map[string]string{"errorMessage": ctx.Locale.TrString("repo.pipelines_mcp_allow_moved")})
		return
	case errors.Is(err, util.ErrNotExist):
		ctx.JSONErrorNotFound()
		return
	case err != nil:
		ctx.ServerError("AllowMCPProgramAt", err)
		return
	}
	content, err := anorak_service.ReadPipelineSource(ctx, ciRepo, ref.Commit, req.File)
	if err != nil {
		ctx.ServerError("ReadPipelineSource", err)
		return
	}
	s, ok := anorak_service.ProgramServerOf(req.File, content)
	if !ok {
		ctx.JSONErrorNotFound()
		return
	}
	view, err := anorak_service.MCPAllowanceOf(ctx, ctx.Doer, ciRepo, s)
	if err != nil {
		ctx.ServerError("MCPAllowanceOf", err)
		return
	}
	ctx.JSON(http.StatusOK, view)
}
