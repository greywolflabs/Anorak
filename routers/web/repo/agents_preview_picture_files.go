// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/preview"
	"gitea.dev/services/context"
)

// livePictureApp is the app of the open picture the path names, for the session's person on the task; it answered
// the refusal itself when there is none.
func livePictureApp(ctx *context.Context) (*anorak_model.AgentApp, bool) {
	task, ok := agentPreviewTask(ctx)
	if !ok {
		return nil, false
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	if ctx.Doer == nil {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "not found"})
		return nil, false
	}
	app, code, err := preview.LivePicture(ctx, ctx.Session.ID(), ctx.Doer.ID, ctx.PathParam("pic"), ctx.Repo.Repository.ID, task.Index)
	switch {
	case err != nil:
		agentInternalError(ctx, err)
	case code != "":
		ctx.JSON(preview.CodeStatus(code), api.AgentError{Error: code, Message: preview.CodeText(code)})
	default:
		return app, true
	}
	return nil, false
}

// AgentTaskPreviewDownload saves a file the app in the person's open picture downloaded (docs/anorak/agents.md,
// "Files, copied text and new windows"), streamed from the agent host, never kept here. Only the picture's driver, in
// the session its socket is open in, never for a request another site started.
func AgentTaskPreviewDownload(ctx *context.Context) {
	if site := ctx.Req.Header.Get("Sec-Fetch-Site"); site == "cross-site" || site == "same-site" { // typed or linked is "none"
		ctx.JSON(http.StatusForbidden, api.AgentError{Error: preview.CodeNotAllowed, Message: preview.CodeText(preview.CodeNotAllowed)})
		return
	}
	file := ctx.PathParam("id")
	if !agent.ValidPictureID(file) {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such file"})
		return
	}
	app, ok := livePictureApp(ctx)
	if !ok {
		return
	}
	f, err := anorak_service.ReadPictureFile(ctx, app.HostID, ctx.Doer.ID, ctx.PathParam("pic"), file)
	if err != nil {
		pictureFileFailed(ctx, err)
		return
	}
	defer f.Close()
	h := ctx.Resp.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(f.Name))
	h.Set("Content-Length", strconv.FormatInt(f.Size, 10))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	ctx.Resp.WriteHeader(http.StatusOK)
	if _, err := io.Copy(ctx.Resp, f); err != nil {
		log.Debug("preview: a picture's download broke off: %v", err)
		panic(http.ErrAbortHandler) // the browser sees the download fail, not a short file
	}
}

// AgentTaskPreviewUpload takes a file the person chose for the file picker the app in their open picture opened,
// at most agent.MaxPictureFile, and streams it to the agent host: it answers the upload's ID, which the panel then
// gives the picker. Only the picture's driver, in the session its socket is open in.
func AgentTaskPreviewUpload(ctx *context.Context) {
	chooser, name := ctx.FormString("chooser"), ctx.FormString("name")
	if !agent.ValidPictureID(chooser) || !agent.ValidFileName(name) {
		ctx.JSON(http.StatusBadRequest, api.AgentError{Error: "bad_file", Message: "the file's name or its picker is missing"})
		return
	}
	size := ctx.Req.ContentLength
	if size > agent.MaxPictureFile {
		ctx.JSON(http.StatusRequestEntityTooLarge, api.AgentError{Error: "too_big", Message: "The file is larger than the 100 MiB a picture takes."})
		return
	}
	if size < 0 {
		ctx.JSON(http.StatusLengthRequired, api.AgentError{Error: "bad_file", Message: "the file's size is missing"})
		return
	}
	app, ok := livePictureApp(ctx)
	if !ok {
		return
	}
	id, err := anorak_service.SendPictureFile(ctx, app.HostID, ctx.Doer.ID, ctx.PathParam("pic"), chooser, name, size, http.MaxBytesReader(ctx.Resp, ctx.Req.Body, size))
	if err != nil {
		pictureFileFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]string{"id": id})
}

// pictureFileFailed answers why a picture's file didn't cross.
func pictureFileFailed(ctx *context.Context, err error) {
	switch {
	case errors.Is(err, anorak_service.ErrPictureNoFile):
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: preview.CodeEnded, Message: "The file isn't in the picture any more."})
	case errors.Is(err, anorak_service.ErrPictureNoChooser):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "no_chooser", Message: "The app's file picker closed. Open it again in the picture."})
	case errors.Is(err, anorak_service.ErrPictureFull):
		ctx.JSON(http.StatusConflict, api.AgentError{Error: "full", Message: "The picture holds as many uploads as it takes. Close it and open it again."})
	case errors.Is(err, anorak_service.ErrTerminalAway), errors.Is(err, anorak_service.ErrPreviewTimeout):
		ctx.JSON(http.StatusBadGateway, api.AgentError{Error: preview.CodeHostUnreachable, Message: preview.CodeText(preview.CodeHostUnreachable)})
	case errors.Is(err, anorak_service.ErrPreviewBusy):
		ctx.JSON(http.StatusTooManyRequests, api.AgentError{Error: preview.CodeBusy, Message: preview.CodeText(preview.CodeBusy)})
	default:
		log.Warn("preview: a picture's file didn't cross: %v", err)
		ctx.JSON(http.StatusBadGateway, api.AgentError{Error: "error", Message: "The file couldn't be moved. Try again."})
	}
}
