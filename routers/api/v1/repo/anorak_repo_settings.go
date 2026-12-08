// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"io"
	"net/http"

	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/api/v1/utils"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// The repository settings pages Gitea has no API for.

// GetRepoPublicAccess answers what people without access see of the repository.
func GetRepoPublicAccess(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/public_access repository repoGetPublicAccess
	// ---
	// summary: Get what people without access see of each unit of the repository, as Settings → Public Access shows it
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
	//     "$ref": "#/responses/RepoPublicAccess"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	access, err := anorak_service.RepoPublicAccessOf(ctx, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, access)
}

// SetRepoPublicAccess changes what people without access see of the units given.
func SetRepoPublicAccess(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/public_access repository repoSetPublicAccess
	// ---
	// summary: Change what people without access see of the units given, keeping the others
	// description: It applies to a private repository too, where anonymous-read shows the unit to everyone. A unit the
	//   repository doesn't have, or a value the unit doesn't take, changes nothing and answers 422.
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
	//     "$ref": "#/definitions/RepoPublicAccess"
	// responses:
	//   "200":
	//     "$ref": "#/responses/RepoPublicAccess"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	var set api.RepoPublicAccess
	if err := json.NewDecoder(io.LimitReader(ctx.Req.Body, 64*1024)).Decode(&set); err != nil {
		ctx.APIError(http.StatusUnprocessableEntity, "the body is an object of unit names and values")
		return
	}
	if err := anorak_service.SetRepoPublicAccess(ctx, ctx.Repo.Repository, set); err != nil {
		writeAgentError(ctx, err)
		return
	}
	GetRepoPublicAccess(ctx)
}

// GetRepoActionsPermissions answers what the repository's Actions job tokens may do.
func GetRepoActionsPermissions(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/actions/permissions repository repoGetActionsPermissions
	// ---
	// summary: Get what the repository's Actions job tokens may do, its owner's settings unless it overrides them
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
	//     "$ref": "#/responses/ActionsTokenPermissions"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	perms, err := anorak_service.RepoActionsTokenPermissionsOf(ctx, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, perms)
}

// EditRepoActionsPermissions changes what the repository's Actions job tokens may do.
func EditRepoActionsPermissions(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/actions/permissions repository repoEditActionsPermissions
	// ---
	// summary: Change what the repository's Actions job tokens may do
	// description: The mode and the limit are the repository's own only while override_owner_config is true; turning
	//   it on starts from the owner's settings. Fields left out keep their value.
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
	//     "$ref": "#/definitions/EditActionsTokenPermissionsOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/ActionsTokenPermissions"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	edit, err := anorak_service.ParseActionsTokenPermissionsEdit(ctx.Req.Body)
	if err == nil {
		err = anorak_service.EditRepoActionsTokenPermissions(ctx, ctx.Repo.Repository, edit)
	}
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	GetRepoActionsPermissions(ctx)
}

// ListRepoCollaborativeOwners lists the repository's Actions collaborative owners.
func ListRepoCollaborativeOwners(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/actions/collaborative_owners repository repoListCollaborativeOwners
	// ---
	// summary: List the owners whose private repositories' workflows may use this private repository's Actions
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
	//     "$ref": "#/responses/UserList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	owners, err := anorak_service.CollaborativeOwnersOf(ctx, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, convert.ToUsers(ctx, ctx.Doer, owners))
}

// AddRepoCollaborativeOwner adds an Actions collaborative owner.
func AddRepoCollaborativeOwner(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/actions/collaborative_owners/{collaborator} repository repoAddCollaborativeOwner
	// ---
	// summary: Let the workflows of a user's or an organization's private repositories use this private repository's Actions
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
	// - name: collaborator
	//   in: path
	//   description: the user or organization
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	setCollaborativeOwner(ctx, true)
}

// RemoveRepoCollaborativeOwner removes an Actions collaborative owner.
func RemoveRepoCollaborativeOwner(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/actions/collaborative_owners/{collaborator} repository repoRemoveCollaborativeOwner
	// ---
	// summary: Stop a collaborative owner's workflows from using this private repository's Actions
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
	// - name: collaborator
	//   in: path
	//   description: the user or organization
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	setCollaborativeOwner(ctx, false)
}

func setCollaborativeOwner(ctx *context.APIContext, add bool) {
	if err := anorak_service.SetCollaborativeOwner(ctx, ctx.Repo.Repository, ctx.PathParam("collaborator"), add); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// ListRepoLFSObjects lists the repository's LFS objects.
func ListRepoLFSObjects(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/lfs/objects repository repoListLFSObjects
	// ---
	// summary: List the Git LFS objects stored for the repository, as Settings → LFS does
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
	// - name: page
	//   in: query
	//   description: page number of results to return (1-based)
	//   type: integer
	// - name: limit
	//   in: query
	//   description: page size of results
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/LFSObjectList"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	objects, total, err := anorak_service.LFSObjectsOf(ctx, ctx.Repo.Repository, utils.GetListOptions(ctx))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.SetTotalCountHeader(total)
	ctx.JSON(http.StatusOK, objects)
}

// DeleteRepoLFSObject deletes one of the repository's LFS objects.
func DeleteRepoLFSObject(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/lfs/objects/{oid} repository repoDeleteLFSObject
	// ---
	// summary: Delete an LFS object of the repository for good
	// description: Its content leaves the store once no repository has it, and files in the history that point to it
	//   stop downloading.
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
	// - name: oid
	//   in: path
	//   description: the object's ID, its SHA-256
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	if err := anorak_service.DeleteLFSObject(ctx, ctx.Repo.Repository, ctx.PathParam("oid")); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
