// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The Anorak agents API, specified in docs/anorak/agents.md ("Operations"). Reads follow Code read, anonymous
// visitors of a public repo included, through AgentsReadable; writes go through anorak_service.RunAgentCommand,
// which checks the rest.
// Responses never repeat request content.

// AgentsReadable answers 404 unless agents are on and the doer can read the code. It runs before the sign-in check,
// so a disabled feature answers 404 to everyone.
func AgentsReadable(ctx *context.APIContext) {
	if !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		ctx.APIErrorNotFound()
	}
}

// AgentTaskVisible answers a task the doer may not see, a node task without Actions read, as one that doesn't exist.
func AgentTaskVisible(ctx *context.APIContext) {
	hidden, err := anorak_service.AgentTaskHidden(ctx, ctx.Repo.Permission, ctx.Repo.Repository.ID, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.APIErrorInternal(err)
	} else if hidden {
		ctx.APIErrorNotFound()
	}
}

func agentTaskIndex(ctx *context.APIContext) (int64, bool) {
	index := ctx.PathParamInt64("index")
	if index <= 0 {
		ctx.APIErrorNotFound()
		return 0, false
	}
	return index, true
}

func decodeAgentBody[T any](ctx *context.APIContext) (*T, bool) {
	return common.DecodeAgentBody[T](ctx.Base)
}

func writeAgentError(ctx *context.APIContext, err error) {
	if !common.AgentRefusal(ctx.Base, err) {
		ctx.APIErrorInternal(err)
	}
}

func runAgentCommand(ctx *context.APIContext, index int64, cmd anorak_service.AgentCommand) {
	if ctx.Doer == nil {
		ctx.APIError(http.StatusUnauthorized, "sign in first")
		return
	}
	cmd.IdempotencyKey = ctx.Req.Header.Get("Idempotency-Key")
	cmd.PublicOnly = ctx.PublicOnly
	result, err := anorak_service.RunAgentCommand(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, cmd)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, cmd.Op, result)
}

// ListAgentTasks lists the repo's agent tasks, newest first.
func ListAgentTasks(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks repository repoListAgentTasks
	// ---
	// summary: List the repository's agent tasks, newest first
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
	// - name: before
	//   in: query
	//   description: the index the previous page ended at
	//   type: integer
	//   format: int64
	// - name: limit
	//   in: query
	//   description: page size, at most 50
	//   type: integer
	// - name: status
	//   in: query
	//   description: only tasks with this status
	//   type: string
	// - name: driver_id
	//   in: query
	//   description: only tasks this user drives
	//   type: integer
	//   format: int64
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentTaskList"
	//   "404":
	//     "$ref": "#/responses/notFound"

	tasks, err := anorak_service.ListAgentTasks(ctx, ctx.Repo.Repository, anorak_service.AgentTaskFilter{
		Before: ctx.FormInt64("before"), Limit: ctx.FormInt("limit"), Status: agent.Status(ctx.FormString("status")), DriverID: ctx.FormInt64("driver_id"),
		Perm: &ctx.Repo.Permission,
	})
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	pending, err := anorak_service.PendingAgentSaves(ctx, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	live, err := anorak_service.LiveAgents(ctx, tasks...)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	pinned, err := agentTasksPinned(ctx, tasks)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	project, err := common.AgentTaskProjectOf(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	out := make([]*api.AgentTask, 0, len(tasks))
	for _, t := range tasks {
		a := common.ToAPIAgentTask(t, pending, ctx.Doer, ctx.Repo.Permission, live)
		a.Pinned = pinned[t.ID]
		project.Fill(a)
		out = append(out, a)
	}
	ctx.JSON(http.StatusOK, out)
}

// CreateAgentTask starts a task.
func CreateAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks repository repoCreateAgentTask
	// ---
	// summary: Start an agent task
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
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/CreateAgentTaskOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "201":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	opt, ok := decodeAgentBody[api.CreateAgentTaskOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, 0, anorak_service.AgentCommand{
		Op: anorak_service.OpCreate, Title: opt.Title, BaseBranch: opt.BaseBranch, Agent: opt.Agent, Engine: opt.Engine, Model: opt.Model, Text: opt.Text,
		Mode: agent.Phase(opt.Mode), Attachments: opt.Attachments, Reviewers: common.FromAPIReviewerIDs(opt.Reviewers), Issues: common.FromAPIIssueLinks(opt.Issues),
		Repos: common.FromAPITaskRepos(opt.Repos), WorkspaceMode: util.Iif(opt.WorkspaceMode == "own_branch", "", agent.WorkspaceMode(opt.WorkspaceMode)),
		Pick: opt.WorkspaceMode,
	})
}

// SetAgentTaskSettings sets what an agent task's next turns run as and who reviews them.
func SetAgentTaskSettings(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/settings repository repoSetAgentTaskSettings
	// ---
	// summary: Set what an agent task's next turns run as and who reviews them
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
	//     "$ref": "#/definitions/AgentSettingsOption"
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
	opt, ok := decodeAgentBody[api.AgentSettingsOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpSettings, Agent: opt.Agent, Engine: opt.Engine, Model: opt.Model, Reviewers: common.FromAPIReviewerIDs(opt.Reviewers), Reviews: opt.Reviews, MCPAllowed: opt.MCPAllowed})
}

// RenameAgentTask renames an agent task.
func RenameAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/title repository repoRenameAgentTask
	// ---
	// summary: Rename an agent task, keeping its branch and pull request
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
	//     "$ref": "#/definitions/AgentTitleOption"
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
	opt, ok := decodeAgentBody[api.AgentTitleOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpRename, Title: opt.Title})
}

// GetAgentTask gets one agent task.
func GetAgentTask(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index} repository repoGetAgentTask
	// ---
	// summary: Get an agent task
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
	//     "$ref": "#/responses/AgentTask"
	//   "404":
	//     "$ref": "#/responses/notFound"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	pending, err := anorak_service.PendingAgentSaves(ctx, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	live, err := anorak_service.LiveAgents(ctx, task)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	pinned, err := agentTasksPinned(ctx, []*anorak_model.AgentTask{task})
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	project, err := common.AgentTaskProjectOf(ctx, ctx.Doer, ctx.Repo.Repository)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	a := common.ToAPIAgentTask(task, pending, ctx.Doer, ctx.Repo.Permission, live)
	a.Pinned = pinned[task.ID]
	project.Fill(a)
	ctx.JSON(http.StatusOK, a)
}

// agentTasksPinned is which of the tasks the doer pinned, by task ID: none signed out.
func agentTasksPinned(ctx *context.APIContext, tasks []*anorak_model.AgentTask) (map[int64]bool, error) {
	if ctx.Doer == nil {
		return map[int64]bool{}, nil
	}
	return anorak_model.AgentTasksPinned(ctx, ctx.Doer.ID, tasks)
}

// GetAgentTaskGit gets where an agent task's work stands in git.
func GetAgentTaskGit(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/git repository repoGetAgentTaskGit
	// ---
	// summary: Get an agent task's branch, commits and pull request readiness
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
	//     "$ref": "#/responses/AgentTaskGit"
	//   "404":
	//     "$ref": "#/responses/notFound"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	gitState, err := anorak_service.AgentTaskGit(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gitState)
}

// GetAgentTaskDiff lists the files an agent task's branch changed since it left its base.
func GetAgentTaskDiff(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/git/diff repository repoGetAgentTaskDiff
	// ---
	// summary: List the files an agent task's branch changed since it left its base, at its head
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
	// - name: sha
	//   in: query
	//   description: the task's head, as its git answers it
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentTaskDiff"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	task, ok := agentTaskOf(ctx)
	if !ok {
		return
	}
	diff, err := anorak_service.AgentTaskDiff(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), false)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, diff)
}

// GetAgentTaskDiffFile gets one changed file's patch.
func GetAgentTaskDiffFile(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/git/diff/file repository repoGetAgentTaskDiffFile
	// ---
	// summary: Get the patch of one file an agent task's branch changed, at its head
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
	// - name: sha
	//   in: query
	//   description: the task's head, as its git answers it
	//   type: string
	//   required: true
	// - name: path
	//   in: query
	//   description: the file's path, as the list names it
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentTaskDiffFile"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"

	task, ok := agentTaskOf(ctx)
	if !ok {
		return
	}
	file, err := anorak_service.AgentTaskDiffFile(ctx, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("sha"), ctx.FormString("path"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, file)
}

// agentTaskOf is the path's task, or false once it answered.
func agentTaskOf(ctx *context.APIContext) (*anorak_model.AgentTask, bool) {
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return nil, false
	}
	task, err := anorak_service.GetAgentTask(ctx, ctx.Repo.Repository, index)
	if err != nil {
		writeAgentError(ctx, err)
		return nil, false
	}
	return task, true
}

// ListAgentTaskEvents lists a task's durable events after a seq.
func ListAgentTaskEvents(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/events repository repoListAgentTaskEvents
	// ---
	// summary: List a task's durable events after a seq, in order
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
	// - name: after
	//   in: query
	//   description: the last seq the client has, 0 for the start
	//   type: integer
	//   format: int64
	// - name: limit
	//   in: query
	//   description: page size, at most 256
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentEventPage"
	//   "404":
	//     "$ref": "#/responses/notFound"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	events, next, err := anorak_service.ListAgentEvents(ctx, ctx.Repo.Repository, index, ctx.FormInt64("after"), ctx.FormInt("limit"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	hider, err := anorak_service.NewReaderHider(ctx, ctx.Repo.Repository.ID, ctx.Doer)
	if err == nil {
		err = hider.Events(ctx, events)
	}
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	// the documented api.AgentEventPage, with each envelope passed through raw, so numbers in data keep their exact form
	page := struct {
		Events []json.Value `json:"events"`
		Next   int64        `json:"next"`
	}{Events: make([]json.Value, 0, len(events)), Next: next}
	for _, e := range events {
		b, err := json.Marshal(e)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		}
		page.Events = append(page.Events, b)
	}
	ctx.JSON(http.StatusOK, page)
}

// SendAgentMessage send the driver's next instruction.
func SendAgentMessage(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/messages repository repoAgentSendMessage
	// ---
	// summary: Send the driver's next instruction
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
	//     "$ref": "#/definitions/AgentMessageOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentMessageOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpMessage, Text: opt.Text, Mode: agent.Phase(opt.Mode), AfterSeq: opt.AfterSeq, Attachments: opt.Attachments})
}

// AddAgentComment comment on a task; a comment never reaches the engine.
func AddAgentComment(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/comments repository repoAgentAddComment
	// ---
	// summary: Comment on a task; a comment never reaches the engine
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
	//     "$ref": "#/definitions/AgentCommentOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentCommentOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpComment, Text: opt.Text})
}

// EditAgentPlan edit the latest plan revision, which needs approving again.
func EditAgentPlan(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/plan repository repoAgentEditPlan
	// ---
	// summary: Edit the latest plan revision, which needs approving again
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
	//     "$ref": "#/definitions/AgentPlanOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentPlanOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpEditPlan, RevisionID: opt.RevisionID, Text: opt.Text, Steps: anorak_service.PlanSteps(opt.Steps)})
}

// ApproveAgentPlan approve the latest plan revision and queue the build turn.
func ApproveAgentPlan(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/plan/approve repository repoAgentApprovePlan
	// ---
	// summary: Approve the latest plan revision and queue the build turn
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
	//     "$ref": "#/definitions/AgentApprovePlanOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentApprovePlanOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpApprovePlan, RevisionID: opt.RevisionID})
}

// ResumeAgentTask resume a stopped or failed task.
func ResumeAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/resume repository repoAgentResume
	// ---
	// summary: Resume a stopped or failed task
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
	//     "$ref": "#/definitions/AgentResumeOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentResumeOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpResume, AfterSeq: opt.AfterSeq})
}

// TakeOverAgentTask take over a waiting task from its driver.
func TakeOverAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/takeover repository repoAgentTakeover
	// ---
	// summary: Take over a waiting task from its driver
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
	//     "$ref": "#/definitions/AgentTakeoverOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentTakeoverOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpTakeover, DriverID: opt.DriverID})
}

// OpenAgentPullRequest record the pull request opened from the task branch.
func OpenAgentPullRequest(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/pull repository repoAgentOpenPullRequest
	// ---
	// summary: Open the task's pull request from its branch to its base, or record one opened elsewhere (pr_index)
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
	//     "$ref": "#/definitions/AgentOpenPROption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentOpenPROption](ctx)
	if !ok {
		return
	}
	if opt.PRIndex != 0 {
		runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpOpenPR, PRIndex: opt.PRIndex})
		return
	}
	if ctx.Doer == nil {
		ctx.APIError(http.StatusUnauthorized, "sign in first")
		return
	}
	result, err := anorak_service.OpenTaskPull(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, ctx.Req.Header.Get("Idempotency-Key"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, anorak_service.OpOpenPR, result)
}

// AddAgentTaskToProject adds the task's branch to its project.
func AddAgentTaskToProject(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/add repository repoAgentAddToProject
	// ---
	// summary: Merge the task's branch into its project's main branch, as the task's driver
	// description: Only in a project. Refused with not_a_project, no_branch, turn_running, done, stale (the branch moved, current.head), nothing_to_add, clash (current.paths, and current.base, the project head it is with) and busy as 409, and with protected as 403 when the main branch's protection refuses it.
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
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/AgentAddToProjectOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentAddToProjectOption](ctx)
	if !ok {
		return
	}
	result, err := anorak_service.AddToProject(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, common.FromAPIAddToProject(ctx.Base, opt))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	common.AgentCommandResult(ctx.Base, anorak_service.OpAddToProject, result)
}

// StopAgentTask stop the task's queued or running turn.
func StopAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/stop repository repoAgentStop
	// ---
	// summary: Stop the task's queued or running turn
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpStop})
}

// CloseAgentTask close the task.
func CloseAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/close repository repoAgentClose
	// ---
	// summary: Close the task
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpClose})
}

// ArchiveAgentTask puts the task away without completing it, also once completed.
func ArchiveAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/archive repository repoAgentArchive
	// ---
	// summary: Archive the task, also a completed one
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpArchive})
}

// ReopenAgentTask reopens a completed or archived task.
func ReopenAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/reopen repository repoAgentReopen
	// ---
	// summary: Reopen a completed task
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpReopen})
}

// DeleteAgentTask deletes a task that runs nothing.
func DeleteAgentTask(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/tasks/{index} repository repoDeleteAgentTask
	// ---
	// summary: Delete a task that runs nothing, with its conversation, and its branch when asked; its pull request stays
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
	// - name: branch
	//   in: query
	//   description: delete the task's branch too, refused when it has an open pull request or the doer may not delete it
	//   type: boolean
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	if err := anorak_service.DeleteAgentTask(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, ctx.FormBool("branch")); err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AnswerAgentApproval answers the task's pending tool approval.
func AnswerAgentApproval(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/approvals/{request_id} repository repoAgentAnswerApproval
	// ---
	// summary: Answer the task's pending tool approval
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
	// - name: request_id
	//   in: path
	//   description: the pending approval request
	//   type: string
	//   required: true
	// - name: Idempotency-Key
	//   in: header
	//   description: makes a retry return the first result
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentAnswerOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentCommandResult"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	//   "503":
	//     "$ref": "#/responses/AgentError"

	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	opt, ok := decodeAgentBody[api.AgentAnswerOption](ctx)
	if !ok {
		return
	}
	runAgentCommand(ctx, index, anorak_service.AgentCommand{Op: anorak_service.OpAnswer, RequestID: ctx.PathParam("request_id"), Decision: agent.ApprovalDecision(opt.Decision)})
}
