// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"os"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/httpcache"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	attachment_service "gitea.dev/services/attachment"
	"gitea.dev/services/context"
	"gitea.dev/services/context/upload"
)

// The task page's own actions over the API, with the web routes' checks (docs/anorak/agents.md, "Operations").

var errNoAgentTask = &api.AgentError{Error: "not_found", Message: "no such task"}

// PinAgentTask pins a task for you
func PinAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/pin repository repoAgentPin
	// ---
	// summary: Pin a task for you
	// description: Pins are yours alone, on any task you can read.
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
	//     "$ref": "#/responses/AgentTaskPin"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	setAgentTaskPinned(ctx, true)
}

// UnpinAgentTask unpins a task for you
func UnpinAgentTask(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/unpin repository repoAgentUnpin
	// ---
	// summary: Unpin a task for you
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
	//     "$ref": "#/responses/AgentTaskPin"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	setAgentTaskPinned(ctx, false)
}

// setAgentTaskPinned needs only that the doer may read the task, which AgentTaskVisible checked: a pin is their own.
func setAgentTaskPinned(ctx *context.APIContext, pin bool) {
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	repo := ctx.Repo.Repository
	if _, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index); err != nil {
		ctx.APIErrorInternal(err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, errNoAgentTask)
		return
	}
	set := anorak_model.UnpinAgentTask
	if pin {
		set = anorak_model.PinAgentTask
	}
	if err := set(ctx, ctx.Doer.ID, repo.ID, index); err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, api.AgentTaskPin{Pinned: pin})
}

// GetAgentTaskUpstream previews sending a task's work upstream
func GetAgentTaskUpstream(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/upstream repository repoAgentGetUpstream
	// ---
	// summary: Preview sending a task's work upstream
	// description: Where the work goes on GitHub, the commits not upstream yet, its pull request there, and why
	//   nothing can be sent, if so. 409 no_upstream for a repository not imported from GitHub.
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
	//     "$ref": "#/responses/AgentUpstreamPreview"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	repo := ctx.Repo.Repository
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	} else if !has {
		ctx.JSON(http.StatusNotFound, errNoAgentTask)
		return
	}
	preview, err := anorak_service.PreviewUpstreamSend(ctx, ctx.Doer, ctx.Repo.Permission, repo, task)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, preview)
}

// SendAgentTaskUpstream sends a task's work upstream
func SendAgentTaskUpstream(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/upstream repository repoAgentSendUpstream
	// ---
	// summary: Send a task's work upstream
	// description: The task's driver or a repository admin pushes the previewed head to its branch on GitHub and opens
	//   or updates its pull request there. A branch that moved since the preview answers 409 stale with the head now.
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
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/AgentSendUpstreamOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentUpstreamPreview"
	//   "403":
	//     "$ref": "#/responses/AgentError"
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
	opt, ok := decodeAgentBody[api.AgentSendUpstreamOption](ctx)
	if !ok {
		return
	}
	result, err := anorak_service.SendUpstream(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index, opt.HeadSHA)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, result)
}

// FetchAgentTaskUpstream fetches the upstream's branches for a task's sender
func FetchAgentTaskUpstream(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/upstream/fetch repository repoAgentFetchTaskUpstream
	// ---
	// summary: Fetch the upstream's branches with your sign-in, and get the task's send preview again
	// description: For the task's driver or a repository admin, signed in to GitHub with the repository's sign-in or
	//   else their own from their Git hosts; a private upstream that Anorak can't fetch by itself gets its base branch
	//   this way. Up to 10 minutes. 502 fetch_failed when the fetch fails; 409 fetching while another runs.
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
	//     "$ref": "#/responses/AgentUpstreamPreview"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/AgentError"
	//   "502":
	//     "$ref": "#/responses/AgentError"
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	result, err := anorak_service.FetchTaskUpstream(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index)
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, result)
}

// UploadAgentTaskAttachment uploads a file for the driver's next message
func UploadAgentTaskAttachment(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/tasks/{index}/attachments repository repoAgentUploadAttachment
	// ---
	// summary: Upload a file for the driver's next message
	// description: Stored as one of the repository's attachments with the issues' allowed types and size, until a
	//   message sends its UUID in attachments.
	// consumes:
	// - multipart/form-data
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
	// - name: name
	//   in: query
	//   description: name of the file, else the upload's
	//   type: string
	// - name: attachment
	//   in: formData
	//   description: the file
	//   type: file
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentAttachment"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	may, err := anorak_service.MayAttach(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !may {
		ctx.APIError(http.StatusForbidden, "only the task's driver attaches files to its messages")
		return
	}
	uploadAgentAttachment(ctx)
}

// UploadAgentAttachment uploads a file for the first instruction of a task you're about to start
func UploadAgentAttachment(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/agents/attachments repository repoAgentUploadNewTaskAttachment
	// ---
	// summary: Upload a file for the first instruction of a task you're about to start
	// description: As a task's attachments, sent with the create's attachments.
	// consumes:
	// - multipart/form-data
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
	// - name: name
	//   in: query
	//   description: name of the file, else the upload's
	//   type: string
	// - name: attachment
	//   in: formData
	//   description: the file
	//   type: file
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/AgentAttachment"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "413":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/AgentError"
	may, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !may {
		ctx.APIError(http.StatusForbidden, "you can't run agents in this repository")
		return
	}
	uploadAgentAttachment(ctx)
}

func uploadAgentAttachment(ctx *context.APIContext) {
	if !setting.Attachment.Enabled {
		ctx.APIErrorNotFound("attachments are off")
		return
	}
	file, header, err := ctx.Req.FormFile("attachment")
	if err != nil {
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: "the body is a multipart form with the file as attachment"})
		return
	}
	defer file.Close()
	name := header.Filename
	if query := ctx.FormString("name"); query != "" {
		name = query
	}
	a, err := attachment_service.UploadAttachmentForIssue(ctx, attachment_service.NewLimitedUploaderKnownSize(file, header.Size), &repo_model.Attachment{
		Name:       name,
		UploaderID: ctx.Doer.ID,
		RepoID:     ctx.Repo.Repository.ID,
	})
	switch {
	case upload.IsErrFileTypeForbidden(err):
		ctx.JSON(http.StatusUnprocessableEntity, api.AgentError{Error: "invalid", Message: err.Error()})
	case errors.Is(err, util.ErrContentTooLarge):
		ctx.JSON(http.StatusRequestEntityTooLarge, api.AgentError{Error: "too_large", Message: err.Error()})
	case err != nil:
		ctx.APIErrorInternal(err)
	default:
		ctx.JSON(http.StatusCreated, api.AgentAttachment{UUID: a.UUID})
	}
}

// RemoveAgentAttachment removes an upload of yours that no message sent yet
func RemoveAgentAttachment(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/agents/attachments/{uuid} repository repoAgentRemoveAttachment
	// ---
	// summary: Remove an upload of yours that no message sent yet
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
	// - name: uuid
	//   in: path
	//   description: UUID of the upload
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "404":
	//     "$ref": "#/responses/notFound"
	removed, err := anorak_service.RemoveUnsentAttachment(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParam("uuid"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if !removed {
		ctx.APIErrorNotFound()
		return
	}
	ctx.Status(http.StatusNoContent)
}

// GetAgentTaskAttachment downloads a file one of the task's messages sent
func GetAgentTaskAttachment(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/tasks/{index}/attachments/{uuid} repository repoAgentGetAttachment
	// ---
	// summary: Download a file one of the task's messages sent
	// produces:
	// - application/octet-stream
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
	// - name: uuid
	//   in: path
	//   description: UUID of the attachment, as the message's event names it
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     description: the file
	//     schema:
	//       type: file
	//   "404":
	//     "$ref": "#/responses/notFound"
	index, ok := agentTaskIndex(ctx)
	if !ok {
		return
	}
	a, err := anorak_service.TaskAttachment(ctx, ctx.Repo.Repository, index, ctx.PathParam("uuid"))
	if errors.Is(err, anorak_service.ErrNoTaskAttachment) {
		ctx.APIErrorNotFound()
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if setting.Attachment.Storage.ServeDirect() {
		if u, err := storage.Attachments.ServeDirectURL(a.RelativePath(), a.Name, ctx.Req.Method, nil); u != nil && err == nil {
			ctx.Redirect(u.String())
			return
		}
	}
	if httpcache.HandleGenericETagPrivateCache(ctx.Req, ctx.Resp, `"`+a.UUID+`"`, a.CreatedUnix.AsTimePtr()) {
		return
	}
	fr, err := storage.Attachments.Open(a.RelativePath())
	if errors.Is(err, os.ErrNotExist) {
		ctx.APIErrorNotFound()
		return
	} else if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	defer fr.Close()
	httplib.ServeUserContentByFile(ctx.Req, ctx.Resp, fr, httplib.ServeHeaderOptions{Filename: a.Name})
}
