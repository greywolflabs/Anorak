// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	"gitea.dev/services/anorak/preview"
	"gitea.dev/services/context"
)

type agentPreviewPass struct {
	URL string `json:"url"`
}

// agentPreviewTask is the path's task while previews are on for its repo; off, it answers not found.
func agentPreviewTask(ctx *context.Context) (*anorak_model.AgentTask, bool) {
	index, ok := agentWebIndex(ctx)
	if !ok {
		return nil, false
	}
	repo := ctx.Repo.Repository
	if on, err := preview.SwitchedOn(ctx, repo.ID); err != nil {
		agentInternalError(ctx, err)
		return nil, false
	} else if !on {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "not found"})
		return nil, false
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		agentInternalError(ctx, err)
		return nil, false
	} else if !has {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "no such task"})
		return nil, false
	}
	return task, true
}

// agentPreviewDone answers a preview action: nothing, or its code.
func agentPreviewDone(ctx *context.Context, code string, err error) {
	switch {
	case err != nil:
		agentInternalError(ctx, err)
	case code != "":
		ctx.JSON(preview.CodeStatus(code), api.AgentError{Error: code, Message: preview.CodeText(code)})
	default:
		ctx.Status(http.StatusNoContent)
	}
}

// AgentTaskPreviewStop stops the task's app for its driver, Stop the app in the Preview tab's menu.
func AgentTaskPreviewStop(ctx *context.Context) {
	if task, ok := agentPreviewTask(ctx); ok {
		code, err := preview.StopForDriver(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("run"))
		agentPreviewDone(ctx, code, err)
	}
}

// AgentTaskPreviewLook says the driver has the Preview tab open and visible, which keeps the app from the idle rule.
func AgentTaskPreviewLook(ctx *context.Context) {
	if task, ok := agentPreviewTask(ctx); ok {
		code, err := preview.NoteLooking(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task)
		agentPreviewDone(ctx, code, err)
	}
}

// AgentTaskPreviewReopen opens the preview of the app in the driver's Terminal again after a stop rule closed it.
func AgentTaskPreviewReopen(ctx *context.Context) {
	if task, ok := agentPreviewTask(ctx); ok {
		code, err := preview.ReopenForDriver(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task)
		agentPreviewDone(ctx, code, err)
	}
}

type agentPreviewOutput struct {
	Output string `json:"output"`
}

// AgentTaskPreviewOutput answers the driver what an app run of theirs printed, as its agent host kept it, or its last
// lines (docs/anorak/agents.md, "The app's output").
func AgentTaskPreviewOutput(ctx *context.Context) {
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	task, ok := agentPreviewTask(ctx)
	if !ok {
		return
	}
	output, code, err := preview.ReadOutput(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, task, ctx.FormString("run"), ctx.FormInt("lines"))
	if err != nil || code != "" {
		agentPreviewDone(ctx, code, err)
		return
	}
	ctx.JSON(http.StatusOK, agentPreviewOutput{Output: output})
}

// AgentTaskPreview answers the task's driver an address with a pass to a port of the task's app, for the frame or a
// tab (docs/anorak/agents.md, "Getting in"). Previews off, it is not found.
func AgentTaskPreview(ctx *context.Context) {
	task, ok := agentPreviewTask(ctx)
	if !ok {
		return
	}
	repo := ctx.Repo.Repository
	path := ctx.FormString("path")
	if path == "" {
		path = "/"
	}
	if !preview.ValidPath(path) {
		ctx.JSON(http.StatusBadRequest, api.AgentError{Error: "bad_path", Message: "the path has to be one of the app's"})
		return
	}
	url, code, err := preview.Issue(ctx, ctx.Resp, ctx.Req, &preview.PassRequest{
		Doer: ctx.Doer, Perm: ctx.Repo.Permission, Repo: repo, Task: task, SessionID: ctx.Session.ID(),
		Port: ctx.FormInt("port"), Path: path, Tab: ctx.FormBool("tab"),
	})
	switch {
	case err != nil:
		agentInternalError(ctx, err)
	case code != "":
		ctx.JSON(preview.CodeStatus(code), api.AgentError{Error: code, Message: preview.CodeText(code)})
	default:
		ctx.JSON(http.StatusOK, agentPreviewPass{URL: url})
	}
}
