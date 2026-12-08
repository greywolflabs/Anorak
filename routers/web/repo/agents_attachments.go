// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"os"

	"gitea.dev/modules/httpcache"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/storage"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/attachment"
	"gitea.dev/services/context"
)

// AgentTaskUploadAttachment stores a file the driver attaches to their next message, as one of the repo's
// attachments with the issues' allowed types and size, answering its UUID.
func AgentTaskUploadAttachment(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	may, err := anorak_service.MayAttach(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, index)
	if err != nil {
		ctx.ServerError("MayAttach", err)
		return
	}
	if !may {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	uploadAttachment(ctx, ctx.Repo.Repository.ID, attachment.UploadAttachmentForIssue)
}

// AgentUploadAttachment stores a file for the first instruction of a task the doer is about to start, as
// AgentTaskUploadAttachment does for a task's next message.
func AgentUploadAttachment(ctx *context.Context) {
	may, err := anorak_service.CanRunAgents(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository)
	if err != nil {
		ctx.ServerError("CanRunAgents", err)
		return
	}
	if !may {
		ctx.HTTPError(http.StatusForbidden)
		return
	}
	uploadAttachment(ctx, ctx.Repo.Repository.ID, attachment.UploadAttachmentForIssue)
}

// AgentTaskRemoveAttachment removes one of the doer's uploads to this repo that no message sent yet.
func AgentTaskRemoveAttachment(ctx *context.Context) {
	removed, err := anorak_service.RemoveUnsentAttachment(ctx, ctx.Repo.Repository, ctx.Doer, ctx.PathParam("uuid"))
	if err != nil {
		ctx.ServerError("RemoveUnsentAttachment", err)
		return
	}
	if !removed {
		ctx.HTTPError(http.StatusNotFound)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// AgentTaskAttachment serves a file one of the task's messages sent, to whoever reads the task.
func AgentTaskAttachment(ctx *context.Context) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return
	}
	a, err := anorak_service.TaskAttachment(ctx, ctx.Repo.Repository, index, ctx.PathParam("uuid"))
	if errors.Is(err, anorak_service.ErrNoTaskAttachment) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("TaskAttachment", err)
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
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("Open", err)
		return
	}
	defer fr.Close()
	httplib.ServeUserContentByFile(ctx.Req, ctx.Resp, fr, httplib.ServeHeaderOptions{Filename: a.Name})
}
