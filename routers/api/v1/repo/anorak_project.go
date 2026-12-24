// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	access_model "gitea.dev/models/perm/access"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/shared"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// GetAgentProjectHistory lists the changes to a project
func GetAgentProjectHistory(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/project/history repository repoGetAgentProjectHistory
	// ---
	// summary: List the changes to a project, newest first
	// description: The main branch's changes (or a chat's, or those before at), 404 not_a_project in a code repository.
	//   A state the reader may not see answers 404 not_found, as one that doesn't exist.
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
	// - name: chat
	//   in: query
	//   description: an own-branch chat's index, for its state
	//   type: integer
	//   format: int64
	// - name: at
	//   in: query
	//   description: a commit, for the project as it was then
	//   type: string
	// - name: path
	//   in: query
	//   description: only the changes to this file or folder
	//   type: string
	// - name: page
	//   in: query
	//   description: page number of results to return (1-based)
	//   type: integer
	// - name: limit
	//   in: query
	//   description: page size of results, at most 50
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/ProjectHistory"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	var chat int64
	if v := ctx.FormString("chat"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			writeAgentError(ctx, anorak_service.ErrNoProjectState)
			return
		}
		chat = n
	}
	s, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, chat, ctx.FormString("at"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	out, err := anorak_service.ProjectHistory(ctx, ctx.Repo.Permission, ctx.Repo.Repository, s, ctx.FormString("path"), ctx.FormInt("page"), ctx.FormInt("limit"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, out)
}

// RenameAgentProject renames a project
func RenameAgentProject(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/agents/project repository repoRenameAgentProject
	// ---
	// summary: Rename a project
	// description: Changes the project's name only; its address changes with the repository's own rename. 403 forbidden
	//   unless an admin of it, 404 not_a_project in a code repository, 409 name_taken when the owner has a project of
	//   that name.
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
	//     "$ref": "#/definitions/RenameProjectOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/Repository"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	opt, ok := decodeAgentBody[api.RenameProjectOption](ctx)
	if !ok {
		return
	}
	if err := anorak_service.RenameProject(ctx, ctx.Repo.Permission, ctx.Repo.Repository, opt.Name); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, shared.ToRepo(ctx, ctx.Repo.Repository, ctx.Repo.Permission))
}

// AddCodeToAgentProject makes a project a code repository
func AddCodeToAgentProject(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/project/code repository repoAddCodeToAgentProject
	// ---
	// summary: Add code to a project
	// description: Turns on the parts a new repository has (Issues, Pull Requests and Pipelines among them) and removes
	//   the project mark, as Add code to this project in its Settings. Nothing is copied, and there is no way back.
	//   403 forbidden unless an admin of it, 404 not_a_project in a code repository, 409 turn_running while a Same
	//   files chat of it has a Work turn queued or running.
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
	//     "$ref": "#/responses/Repository"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	repo := ctx.Repo.Repository
	if err := anorak_service.AddCode(ctx, ctx.Repo.Permission, repo); err != nil {
		writeAgentError(ctx, err)
		return
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, ctx.Doer) // the parts it has now
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, shared.ToRepo(ctx, repo, perm))
}

// GetAgentProjectPick answers how the doer's next new chat in a project works
func GetAgentProjectPick(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/project/pick repository repoGetAgentProjectPick
	// ---
	// summary: How your next new chat in a project works
	// description: Your last pick of Same files or Own branch in the project, as its page's prompt box starts a chat,
	//   else same_files. 404 not_found unless you may start chats there, 404 not_a_project in a code repository.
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
	//     "$ref": "#/responses/AgentProjectPick"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	if !mayPickInProject(ctx) {
		return
	}
	pick, err := anorak_service.ProjectPick(ctx, ctx.Doer.ID, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, api.AgentProjectPick{WorkspaceMode: pick})
}

// SetAgentProjectPick sets how the doer's next new chat in a project works
func SetAgentProjectPick(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/project/pick repository repoSetAgentProjectPick
	// ---
	// summary: Set how your next new chat in a project works
	// description: Same as picking Same files or Own branch in the project's prompt box. Starting a chat that names
	//   workspace_mode sets it too. An agent's push token is refused, as on every agents API write.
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
	//     "$ref": "#/definitions/AgentProjectPick"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentProjectPick"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	if !mayPickInProject(ctx) {
		return
	}
	opt, ok := decodeAgentBody[api.AgentProjectPick](ctx)
	if !ok {
		return
	}
	if err := anorak_service.SetProjectPick(ctx, ctx.Doer, ctx.Repo.Repository, opt.WorkspaceMode); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, api.AgentProjectPick{WorkspaceMode: opt.WorkspaceMode})
}

// mayPickInProject answers 404 to whoever may not start chats in the repo, as the page offers them no prompt box.
func mayPickInProject(ctx *context.APIContext) bool {
	can, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return false
	} else if !can {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such repository"})
		return false
	}
	return true
}
