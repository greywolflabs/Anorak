// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"
	"strconv"

	"gitea.dev/models/unit"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// projectWebState is the state the query names (chat, at), or false once it answered.
func projectWebState(ctx *context.Context) (*anorak_service.ProjectState, bool) {
	if !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		agentWebFailed(ctx, anorak_service.ErrNoProjectState)
		return nil, false
	}
	var chat int64
	if v := ctx.FormString("chat"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			agentWebFailed(ctx, anorak_service.ErrNoProjectState)
			return nil, false
		}
		chat = n
	}
	s, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, chat, ctx.FormString("at"))
	if err != nil {
		agentWebFailed(ctx, err)
		return nil, false
	}
	return s, true
}

// ProjectFilesHead is the commit a state of the project shows now and its last change, which the Files page asks again
// to follow a live state.
func ProjectFilesHead(ctx *context.Context) {
	s, ok := projectWebState(ctx)
	if !ok {
		return
	}
	head, err := anorak_service.ProjectStateHead(ctx, ctx.Repo.Permission, ctx.Repo.Repository, s)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, head)
}

// ProjectFilesFolder is a folder of the state, each entry with when it last changed.
func ProjectFilesFolder(ctx *context.Context) {
	s, ok := projectWebState(ctx)
	if !ok {
		return
	}
	folder, err := anorak_service.ProjectFolder(ctx, ctx.Repo.Repository, s, ctx.FormString("sha"), ctx.FormString("path"),
		ctx.FormInt("skip"), ctx.Req.URL.Query()["open"])
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, folder)
}

// ProjectFilesFile is one file of the state, as the Files page opens it to read.
func ProjectFilesFile(ctx *context.Context) {
	s, ok := projectWebState(ctx)
	if !ok {
		return
	}
	file, err := anorak_service.ProjectFileOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, s, ctx.FormString("sha"), ctx.FormString("path"), ctx.Locale)
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, file)
}

// ProjectFilesNames is every file path of the state, for the Files page's filter.
func ProjectFilesNames(ctx *context.Context) {
	s, ok := projectWebState(ctx)
	if !ok {
		return
	}
	list, err := anorak_service.ProjectFileNames(ctx, ctx.Repo.Repository, s, ctx.FormString("sha"), ctx.FormInt("skip"))
	if err != nil {
		agentWebFailed(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, list)
}
