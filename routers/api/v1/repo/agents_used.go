// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"net/http"
	"time"

	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ListAgentTaskAgents lists who worked on a task: its agents and its sub-agents.
func ListAgentTaskAgents(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/agents repository repoListAgentTaskAgents
	// ---
	// summary: List the agents that ran a task's turns and the sub-agents they started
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
	// - name: page
	//   in: query
	//   description: page of the finished sub-agents the main agent started, from 1
	//   type: integer
	// - name: limit
	//   in: query
	//   description: page size, at most 50, 20 when left out
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentTaskAgents"
	//   "404":
	//     "$ref": "#/responses/notFound"

	task, ok := agentTaskOf(ctx)
	if !ok {
		return
	}
	used, err := anorak_service.TaskAgentsUsed(ctx, task, ctx.FormInt("page"), cmp.Or(ctx.FormInt("limit"), anorak_service.SubAgentsFirstPage), time.Now().Unix())
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.SetTotalCountHeader(used.PreviousTotal)
	ctx.JSON(http.StatusOK, common.ToAPIAgentsUsed(used))
}

// GetAgentTaskSubAgent gets one sub-agent of a task with a page of its events.
func GetAgentTaskSubAgent(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/sub-agents/{seq} repository repoGetAgentTaskSubAgent
	// ---
	// summary: Get a sub-agent of a task, by the seq of the call that started it, with what it was asked and answered and a page of its events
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
	// - name: seq
	//   in: path
	//   description: seq of the tool call that started the sub-agent
	//   type: integer
	//   format: int64
	//   required: true
	// - name: after
	//   in: query
	//   description: the last seq of its events the client has, 0 for the start; at most 200 come a page
	//   type: integer
	//   format: int64
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentSubAgentDetail"
	//   "404":
	//     "$ref": "#/responses/notFound"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	answer, _, err := common.AgentSubAgent(ctx, ctx.Repo.Repository, ctx.Doer, index, ctx.PathParamInt64("seq"), ctx.FormInt64("after"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, answer)
}
