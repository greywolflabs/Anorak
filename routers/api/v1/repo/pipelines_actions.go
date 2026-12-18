// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// StartPipelineNodeTest tests one node of a file of the repository on its own, as the node page's Test does.
func StartPipelineNodeTest(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/node-tests repository repoStartPipelineNodeTest
	// ---
	// summary: Test one node of a pipeline file, or of the repository's own workflow file, as you
	// description: The repository holds the file, a pipeline repository or the repository whose workflow file it is.
	//   The test runs as an Actions run of the run's code repository, with its Actions secrets, given the needs and
	//   inputs the node had in that run. Who may test is as on the node page.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/NodeTestRequest"
	// responses:
	//   "201":
	//     "$ref": "#/responses/NodeTest"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	req := web.GetForm[*api.NodeTestRequest](ctx)
	test, err := anorak_service.StartNodeTestAPI(ctx, ctx.Doer, ctx.Repo.Repository, *req)
	if err != nil {
		writeAgentError(ctx, anorak_service.NodeTestAPIError(err))
		return
	}
	ctx.JSON(http.StatusCreated, test)
}

// GetPipelineNodeTest reads one of the caller's own node tests.
func GetPipelineNodeTest(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/node-tests/{id} repository repoGetPipelineNodeTest
	// ---
	// summary: Get one of your node tests, with its jobs and the failed jobs' log excerpts
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: id
	//   in: path
	//   description: id of the test
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/NodeTest"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	test, err := anorak_service.NodeTestAnswer(ctx, ctx.Doer, ctx.Repo.Repository, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentError(ctx, anorak_service.NodeTestAPIError(err))
		return
	}
	ctx.JSON(http.StatusOK, test)
}

// TestPipelineMCPServer is an MCP server page's Test connection on the code repository's tab.
func TestPipelineMCPServer(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/pipelines/mcp-test repository repoTestPipelineMCPServer
	// ---
	// summary: List an MCP server's tools, signed in with the repository's Actions secrets, as Test connection does
	// description: The repository is the code repository; the server file is in a pipeline repository it links. Give
	//   the file's content to test it unsaved, or leave it out for the file at ref_type and ref (the default branch
	//   by default). Needs write access to the code and Actions. A program server starts on the repository's agent
	//   host in your account, only as you allowed it. Nothing is saved.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/MCPTestRequest"
	// responses:
	//   "200":
	//     "$ref": "#/responses/MCPCheck"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	req := web.GetForm[*api.MCPTestRequest](ctx)
	check, err := anorak_service.CheckMCPServerAPI(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, *req)
	writePipelineAnswer(ctx, check, err)
}

// ListPipelineLinks lists the pipeline repositories the code repository links, and those it can link.
func ListPipelineLinks(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/links repository repoListPipelineLinks
	// ---
	// summary: List the pipeline repositories the repository links, and those you may link it to, as Settings → Pipelines
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineLinks"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	links, err := anorak_service.ListPipelineLinks(ctx, ctx.Doer, ctx.Repo.Repository)
	writePipelineAnswer(ctx, links, err)
}

// LinkPipelineRepo links the code repository to a pipeline repository.
func LinkPipelineRepo(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/pipelines/links/{ci_owner}/{ci_repo} repository repoLinkPipelineRepo
	// ---
	// summary: Link the repository to a pipeline repository it may use, as Settings → Pipelines does
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: ci_owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: ci_repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineLinks"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	ci, ok := pipelineRepoParam(ctx)
	if !ok {
		return
	}
	pipelineLinkDone(ctx, anorak_service.LinkCIRepo(ctx, ctx.Doer, ctx.Repo.Repository, ci))
}

// UnlinkPipelineRepo removes the code repository's link to a pipeline repository.
func UnlinkPipelineRepo(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/pipelines/links/{ci_owner}/{ci_repo} repository repoUnlinkPipelineRepo
	// ---
	// summary: Unlink a pipeline repository, as Settings → Pipelines does; triggers that use it keep running
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the repo
	//   type: string
	//   required: true
	// - name: ci_owner
	//   in: path
	//   description: owner of the pipeline repository
	//   type: string
	//   required: true
	// - name: ci_repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineLinks"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	ci, ok := pipelineRepoParam(ctx)
	if !ok {
		return
	}
	pipelineLinkDone(ctx, anorak_service.UnlinkCIRepo(ctx, ctx.Doer, ctx.Repo.Repository, ci.ID))
}

// pipelineRepoParam is the pipeline repository the path names, 404 when it doesn't exist.
func pipelineRepoParam(ctx *context.APIContext) (*repo_model.Repository, bool) {
	ci, err := repo_model.GetRepositoryByOwnerAndName(ctx, ctx.PathParam("ci_owner"), ctx.PathParam("ci_repo"))
	if err == nil {
		var perm access_model.Permission
		if perm, err = access_model.GetDoerRepoPermission(ctx, ci, ctx.Doer); err == nil && !perm.CanRead(unit.TypeCode) {
			err = repo_model.ErrRepoNotExist{}
		}
	}
	if repo_model.IsErrRepoNotExist(err) {
		ctx.APIErrorNotFound("no such pipeline repository")
		return nil, false
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return nil, false
	}
	return ci, true
}

func pipelineLinkDone(ctx *context.APIContext, err error) {
	if errors.Is(err, util.ErrInvalidArgument) {
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	links, err := anorak_service.ListPipelineLinks(ctx, ctx.Doer, ctx.Repo.Repository)
	writePipelineAnswer(ctx, links, err)
}

// GetPipelineRepoSettings reads a pipeline repository's settings.
func GetPipelineRepoSettings(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/pipelines/settings repository repoGetPipelineRepoSettings
	// ---
	// summary: Read a pipeline repository's settings, as its Settings → Pipelines shows them
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineRepoSettings"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	settings, err := anorak_service.ReadPipelineRepoSettings(ctx, ctx.Repo.Repository)
	writePipelineAnswer(ctx, settings, err)
}

// EditPipelineRepoSettings changes a pipeline repository's settings.
func EditPipelineRepoSettings(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/pipelines/settings repository repoEditPipelineRepoSettings
	// ---
	// summary: Change a pipeline repository's settings, as its Settings → Pipelines does; a value left out or null stays
	// description: Every value is checked before any is saved. A server error can still leave the values before it
	//   saved (in the order admins_put_live, review_approvals, members_own_repos), so read the settings again.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   description: owner of the repo
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   description: name of the pipeline repository
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/EditPipelineRepoSettingsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/PipelineRepoSettings"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "423":
	//     "$ref": "#/responses/repoArchivedError"
	opt := web.GetForm[*api.EditPipelineRepoSettingsOption](ctx)
	settings, err := anorak_service.EditPipelineRepoSettings(ctx, ctx.Doer, ctx.Repo.Repository, *opt)
	writePipelineAnswer(ctx, settings, err)
}
