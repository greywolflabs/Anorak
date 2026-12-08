// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ListAgentTaskIssues lists the issues linked to a task that the doer can read.
func ListAgentTaskIssues(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/issues repository repoListAgentTaskIssues
	// ---
	// summary: List the issues linked to an agent task that you can read, in the order they were linked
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentIssueLinkList"
	//   "404":
	//     "$ref": "#/responses/notFound"

	task, ok := agentTaskOf(ctx)
	if !ok {
		return
	}
	links, err := anorak_service.VisibleTaskIssueLinks(ctx, ctx.Doer, ctx.PublicOnly, task)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentIssueLink, 0, len(links))
	for _, l := range links {
		out = append(out, &api.AgentIssueLink{
			IssueID: l.Issue.ID, Repository: l.Issue.Repo.FullName(), Number: l.Issue.Index, Title: l.Issue.Title, State: l.Issue.State(),
			HTMLURL: l.Issue.HTMLURL(ctx), Closes: l.Closes,
		})
	}
	ctx.JSON(http.StatusOK, out)
}

// LinkAgentTaskIssue links an issue to a task, or changes whether a linked one closes on merge.
func LinkAgentTaskIssue(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/issues repository repoLinkAgentTaskIssue
	// ---
	// summary: Link an issue to an agent task, or change whether a linked one closes on merge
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
	//     "$ref": "#/definitions/AgentLinkIssueOption"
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
	opt, ok := decodeAgentBody[api.AgentLinkIssueOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpLinkIssue, IssueID: opt.IssueID, Closes: opt.Closes == nil || *opt.Closes})
}

// UnlinkAgentTaskIssue removes an issue's link from a task.
func UnlinkAgentTaskIssue(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/tasks/{index}/issues/{issue_id} repository repoUnlinkAgentTaskIssue
	// ---
	// summary: Unlink an issue from an agent task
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
	// - name: issue_id
	//   in: path
	//   description: ID of the issue
	//   type: integer
	//   format: int64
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
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpUnlinkIssue, IssueID: ctx.PathParamInt64("issue_id")})
}

// ListIssueAgentTasks lists the agent tasks linked to an issue that the doer can read.
func ListIssueAgentTasks(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/{index}/agent-tasks issue issueListAgentTasks
	// ---
	// summary: List a page of the agent tasks linked to an issue that you can read, newest first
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
	//   description: index of the issue
	//   type: integer
	//   format: int64
	//   required: true
	// - name: before
	//   in: query
	//   description: the next of the previous page
	//   type: integer
	//   format: int64
	// - name: limit
	//   in: query
	//   description: page size, at most 50
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentLinkedTaskPage"
	//   "404":
	//     "$ref": "#/responses/notFound"

	if !anorak_service.AgentsOn(ctx) {
		ctx.APIErrorNotFound()
		return
	}
	issue := getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
	if issue == nil {
		return
	}
	if issue.IsPull {
		ctx.APIErrorNotFound()
		return
	}
	tasks, next, err := anorak_service.VisibleIssueTasks(ctx, ctx.Doer, ctx.PublicOnly, issue.ID, ctx.FormInt64("before"), ctx.FormInt("limit"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentLinkedTask, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, &api.AgentLinkedTask{
			Repository: t.Repo.FullName(), Index: t.Task.Index, Title: t.Task.Title, Status: string(t.Task.Status),
			HTMLURL: t.Repo.HTMLURL() + "/agents/" + strconv.FormatInt(t.Task.Index, 10), Closes: t.Closes,
		})
	}
	ctx.JSON(http.StatusOK, &api.AgentLinkedTaskPage{Tasks: out, Next: next})
}
