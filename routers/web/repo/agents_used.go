// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"net/http"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// AgentTaskAgents is who worked on the task, with a page of its finished sub-agents, as the API's answer.
func AgentTaskAgents(ctx *context.Context) {
	task, ok := agentWebTaskCaughtUp(ctx)
	if !ok {
		return
	}
	used, err := anorak_service.TaskAgentsUsed(ctx, task, ctx.FormInt("page"), cmp.Or(ctx.FormInt("limit"), anorak_service.SubAgentsFirstPage), time.Now().Unix())
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	ctx.SetTotalCountHeader(used.PreviousTotal)
	ctx.JSON(http.StatusOK, common.ToAPIAgentsUsed(used))
}

// AgentTaskSubAgent is one sub-agent with a page of its events, as the API's answer, with the people who answered its
// approvals, as the events route names them, and its answer rendered as an agent's message is.
func AgentTaskSubAgent(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	answer, events, err := common.AgentSubAgent(ctx, ctx.Repo.Repository, ctx.Doer, index, ctx.PathParamInt64("seq"), ctx.FormInt64("after"))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	var people []int64
	for _, e := range events {
		if e.Actor.Type == agent.ActorUser {
			people = append(people, e.Actor.UserID)
		}
	}
	users, err := agentUsers(ctx, people)
	if err != nil {
		agentInternalError(ctx, err)
		return
	}
	page := struct {
		*common.SubAgentAnswer
		Users      map[int64]agentUser `json:"users"`
		AnswerHTML string              `json:"answer_html"` // empty for the page to show the text as it is
	}{SubAgentAnswer: answer, Users: users}
	if a := answer.Answered; a != nil && a.Status == string(agent.ToolOK) && !agent.IsOmitted(a.Output) && len(a.Output) <= agentRenderEventMax {
		page.AnswerHTML, _ = renderAgentText(ctx, answer.SubAgent.Seq, a.Output)
	}
	ctx.JSON(http.StatusOK, page)
}

// agentWebTaskCaughtUp is the path's task as its journal stands, answering 404 as the API does.
func agentWebTaskCaughtUp(ctx *context.Context) (*anorak_model.AgentTask, bool) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return nil, false
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		agentWebFailed(ctx, err)
		return nil, false
	}
	return task, true
}
