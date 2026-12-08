// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ListPipelineRunAsOKs lists a pipeline node's Run as OKs.
func ListPipelineRunAsOKs(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/run-as repository repoListPipelineRunAsOKs
	// ---
	// summary: List a pipeline node's Run as OKs on a ref's branch, or on the tags, as the node page does
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: ref_type
	//   in: query
	//   description: branch, tag or commit (a commit lists the default branch's)
	//   type: string
	// - name: ref
	//   in: query
	//   description: the branch, tag or commit; the default branch when left out
	//   type: string
	// - name: file
	//   in: query
	//   description: the pipeline file
	//   type: string
	//   required: true
	// - name: node
	//   in: query
	//   description: the node's id
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/RunAsOKList"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	oks, err := anorak_service.RunAsOKsAt(ctx, ctx.Repo.Repository, ctx.FormString("ref_type"), ctx.FormString("ref"), ctx.FormString("file"), ctx.FormString("node"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, oks)
}

// GivePipelineRunAsOK gives the caller's Run as OK for a pipeline node.
func GivePipelineRunAsOK(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/run-as repository repoGivePipelineRunAsOK
	// ---
	// summary: Let a pipeline node run as you when no person starts its run, for the node as a ref has it
	// description: As the node page's Run as does. It needs write access to the pipeline repository's code, and holds
	//   until someone else pushes a change to the node there.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/GiveRunAsOKOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/RunAsOKList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt := web.GetForm[*api.GiveRunAsOKOption](ctx)
	if err := anorak_service.GiveRunAsOKAPI(ctx, ctx.Doer, ctx.Repo.Repository, *opt); err != nil {
		writeAgentError(ctx, err)
		return
	}
	oks, err := anorak_service.RunAsOKsAt(ctx, ctx.Repo.Repository, opt.RefType, opt.Ref, opt.File, opt.Node)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, oks)
}

// RemovePipelineRunAsOK removes a person's Run as OK for a pipeline node.
func RemovePipelineRunAsOK(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/run-as/{user} repository repoRemovePipelineRunAsOK
	// ---
	// summary: Remove a Run as OK for a pipeline node, your own or, for those who may push to its branch, anyone's
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: user
	//   in: path
	//   description: the person whose OK it is
	//   type: string
	//   required: true
	// - name: ref_type
	//   in: query
	//   description: branch, tag or commit
	//   type: string
	// - name: ref
	//   in: query
	//   description: the branch, tag or commit; the default branch when left out
	//   type: string
	// - name: file
	//   in: query
	//   description: the pipeline file
	//   type: string
	//   required: true
	// - name: node
	//   in: query
	//   description: the node's id
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/RunAsOKList"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	holder, err := user_model.GetUserByName(ctx, ctx.PathParam("user"))
	if user_model.IsErrUserNotExist(err) {
		ctx.APIErrorNotFound("no such user")
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	refType, ref, file, node := ctx.FormString("ref_type"), ctx.FormString("ref"), ctx.FormString("file"), ctx.FormString("node")
	if err := anorak_service.RemoveRunAsOKAPI(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, holder, refType, ref, file, node); err != nil {
		writeAgentError(ctx, err)
		return
	}
	oks, err := anorak_service.RunAsOKsAt(ctx, ctx.Repo.Repository, refType, ref, file, node)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, oks)
}

// GetPipelineMCPAllowance answers the caller's allowance of a program MCP server.
func GetPipelineMCPAllowance(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/mcp-servers/{name}/allowance repository repoGetPipelineMCPAllowance
	// ---
	// summary: Get your allowance of a program MCP server, as a ref of the pipeline repository has the server
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: name
	//   in: path
	//   description: the server's name, its file mcp/{name}.yaml
	//   type: string
	//   required: true
	// - name: ref_type
	//   in: query
	//   description: branch, tag or commit
	//   type: string
	// - name: ref
	//   in: query
	//   description: the branch, tag or commit; the default branch when left out
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/MCPAllowance"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	a, err := anorak_service.MCPAllowanceAt(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParam("name"), ctx.FormString("ref_type"), ctx.FormString("ref"))
	writePipelineAnswer(ctx, a, err)
}

// AllowPipelineMCPServer allows a program MCP server to start in the caller's account on an agent host.
func AllowPipelineMCPServer(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/pipelines/mcp-servers/{name}/allowance repository repoAllowPipelineMCPServer
	// ---
	// summary: Allow a program MCP server to start in your account on an agent host, as a commit has it
	// description: As the server page's Allow does. A change to the program's command, arguments or environment
	//   needs allowing again.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: name
	//   in: path
	//   description: the server's name
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/AllowMCPServerOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/MCPAllowance"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt := web.GetForm[*api.AllowMCPServerOption](ctx)
	a, err := anorak_service.AllowMCPServerAPI(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParam("name"), opt.Commit, opt.Digest)
	writePipelineAnswer(ctx, a, err)
}

// RemovePipelineMCPAllowance removes the caller's allowance of a program MCP server.
func RemovePipelineMCPAllowance(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/mcp-servers/{name}/allowance repository repoRemovePipelineMCPAllowance
	// ---
	// summary: Remove your allowance of a program MCP server, whatever it reads now
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: name
	//   in: path
	//   description: the server's name
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.RemoveMCPAllowanceAPI(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParam("name")); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
