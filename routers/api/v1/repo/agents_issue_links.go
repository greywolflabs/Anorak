// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"
	"strings"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/setting"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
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

// GetIssueEpic answers an epic's steps and board.
func GetIssueEpic(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/issues/{index}/epic issue issueGetEpic
	// ---
	// summary: Get an epic's steps and project board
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentEpic"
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
	v, err := anorak_service.IssueEpic(ctx, ctx.Doer, issue)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if v == nil {
		ctx.APIErrorNotFound()
		return
	}
	ctx.JSON(http.StatusOK, epicJSON(ctx, issue, v))
}

// epicJSON is an epic as the API answers it.
func epicJSON(ctx *context.APIContext, issue *issues_model.Issue, v *anorak_service.EpicView) *api.AgentEpic {
	out := &api.AgentEpic{
		Index: issue.Index, State: v.Epic.State, TaskIndex: v.Epic.MakerIndex, Steps: make([]*api.AgentEpicStep, 0, len(v.Steps)), Done: v.Done,
		Missing: v.Missing, ProjectNote: v.ProjectNote, ChecklistStale: v.ChecklistStale,
	}
	if v.Epic.MakerTaskID == 0 || !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) { // who made it only to readers of its task
		out.TaskIndex = 0
	}
	for _, s := range v.Steps {
		out.Steps = append(out.Steps, &api.AgentEpicStep{Number: s.Number, Index: s.Issue.Index, Title: s.Issue.Title, HTMLURL: s.Issue.HTMLURL(ctx), State: s.State})
	}
	if v.Pilot != nil {
		since := v.Epic.PilotSince.AsTime()
		out.Autopilot = api.AgentEpicAutopilot{On: true, Pilot: v.Pilot.Name, Since: &since}
		if anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
			out.Autopilot.TaskIndex = v.PilotTaskIndex
		}
	}
	if v.Epic.StoppedReason != "" {
		out.Autopilot.Stopped = &api.AgentEpicPilotStop{Reason: v.Epic.StoppedReason, Step: v.Epic.StoppedStep, At: v.Epic.StoppedUnix.AsTime()}
	}
	if v.Project != nil {
		out.Project = &api.AgentEpicProject{ID: v.Project.ID, Title: v.Project.Title, HTMLURL: setting.AppURL + strings.TrimPrefix(v.Project.Link(ctx), setting.AppSubURL+"/")}
	}
	return out
}

// epicIssue is the issue of an epic route, nil once it has answered.
func epicIssue(ctx *context.APIContext) *issues_model.Issue {
	if !anorak_service.AgentsOn(ctx) {
		ctx.APIErrorNotFound()
		return nil
	}
	if ctx.Doer == nil {
		ctx.APIError(http.StatusUnauthorized, "sign in first")
		return nil
	}
	return getRepoIssueByIndexForDoer(ctx, ctx.PathParamInt64("index"))
}

// MakeIssueEpicSingle turns an epic back into a single issue.
func MakeIssueEpicSingle(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/epic/single issue issueMakeEpicSingle
	// ---
	// summary: Make an epic a single issue again, while no step but the first has started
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
	//   description: index of the epic's issue
	//   type: integer
	//   format: int64
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	issue := epicIssue(ctx)
	if issue == nil {
		return
	}
	if err := anorak_service.MakeEpicSingle(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue, ctx.Req.Header.Get("Idempotency-Key")); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// MoveIssueEpicBoard moves an epic's board to the repository's owner.
func MoveIssueEpicBoard(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/issues/{index}/epic/board issue issueMoveEpicBoard
	// ---
	// summary: Move an epic's board from the repository, or none, to a project of the repository's owner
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
	//   description: index of the epic's issue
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
	//     "$ref": "#/responses/AgentEpic"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"

	issue := epicIssue(ctx)
	if issue == nil {
		return
	}
	if ctx.Req.Header.Get("Idempotency-Key") == "" {
		ctx.APIError(http.StatusUnprocessableEntity, "an Idempotency-Key is required")
		return
	}
	if err := anorak_service.MoveEpicBoard(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue); err != nil {
		writeAgentError(ctx, err)
		return
	}
	v, err := anorak_service.IssueEpic(ctx, ctx.Doer, issue)
	if err != nil || v == nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, epicJSON(ctx, issue, v))
}

// SetIssueEpicAutopilot switches an epic's auto pilot on, as the doer, or off.
func SetIssueEpicAutopilot(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/issues/{index}/epic/autopilot issue issueSetEpicAutopilot
	// ---
	// summary: Switch an epic's auto pilot on, with you as its pilot, or off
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
	//   description: index of the epic's issue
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
	//     "$ref": "#/definitions/AgentEpicAutopilotOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentEpic"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	issue := epicIssue(ctx)
	if issue == nil {
		return
	}
	form := web.GetForm[*api.AgentEpicAutopilotOption](ctx)
	if err := anorak_service.SetEpicAutopilot(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, issue, form.On, ctx.Req.Header.Get("Idempotency-Key")); err != nil {
		writeAgentError(ctx, err)
		return
	}
	v, err := anorak_service.IssueEpic(ctx, ctx.Doer, issue)
	if err != nil || v == nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, epicJSON(ctx, issue, v))
}
