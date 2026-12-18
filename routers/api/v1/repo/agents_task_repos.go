// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// AddAgentTaskRepo has a task change another repository, on a branch of its own there.
func AddAgentTaskRepo(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/repos repository repoAddAgentTaskRepo
	// ---
	// summary: Have an agent task change another repository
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
	// - name: index
	//   in: path
	//   description: index of the task
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentTaskRepoOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentTaskRepoOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpAddRepo, Repos: common.FromAPITaskRepos([]api.AgentTaskRepoOption{*opt})})
}

// RemoveAgentTaskRepo stops a task changing one of its added repositories.
func RemoveAgentTaskRepo(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/tasks/{index}/repos/{repo_owner}/{repo_name} repository repoRemoveAgentTaskRepo
	// ---
	// summary: Stop an agent task changing one of its added repositories, while it has no open or merged pull request there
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
	// - name: index
	//   in: path
	//   description: index of the task
	//   type: integer
	//   format: int64
	//   required: true
	// - name: repo_owner
	//   in: path
	//   description: owner of the added repository, now or when added
	//   type: string
	//   required: true
	// - name: repo_name
	//   in: path
	//   description: name of the added repository, now or when added
	//   type: string
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpRemoveRepo, Repo: addedRepoName(ctx)})
}

// RestoreAgentTaskRepo recreates a deleted added repository's task branch at its last checkpoint.
func RestoreAgentTaskRepo(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/repos/{repo_owner}/{repo_name}/restore repository repoRestoreAgentTaskRepo
	// ---
	// summary: Recreate an agent task's deleted branch in one of its added repositories, at the last commit the task recorded there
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
	// - name: index
	//   in: path
	//   description: index of the task
	//   type: integer
	//   format: int64
	//   required: true
	// - name: repo_owner
	//   in: path
	//   description: owner of the added repository, now or when added
	//   type: string
	//   required: true
	// - name: repo_name
	//   in: path
	//   description: name of the added repository, now or when added
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	if err := anorak_service.RestoreTaskRepo(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, addedRepoName(ctx)); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

func addedRepoName(ctx *context.APIContext) string {
	return ctx.PathParam("repo_owner") + "/" + ctx.PathParam("repo_name")
}

// SetAgentTaskMergeOrder sets the order Merge all merges a task's pull requests in.
func SetAgentTaskMergeOrder(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/agents/tasks/{index}/merge-order repository repoSetAgentTaskMergeOrder
	// ---
	// summary: Set the order Merge all merges an agent task's pull requests in, every repository it changes included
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
	// - name: index
	//   in: path
	//   description: index of the task
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMergeOrderOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentMergeOrderOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpMergeOrder, MergeOrder: opt.Order})
}

// MergeAllAgentTask merges every open pull request of a task with added repositories, in order, as the caller.
func MergeAllAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/merge-all repository repoMergeAllAgentTask
	// ---
	// summary: Merge every open pull request of an agent task that changes several repositories, in its merge order, stopping at the first problem
	// description: Send the order and pull requests the task's git answer gives as merge_all.next. The run starts at once and the answer comes before it ends; the task's git answer follows it.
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
	// - name: index
	//   in: path
	//   description: index of the task
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentMergeAllOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentMergeAllOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpMergeAll, MergeOrder: opt.Order, MergePRs: common.FromAPIMergePicks(opt.PRs)})
}
