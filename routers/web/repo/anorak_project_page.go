// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strconv"

	"gitea.dev/models/unit"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// A project's own pages (docs/anorak/agents.md, "The project's page").

const tplProjectFiles templates.TplName = "repo/project/files"

var projectFilesTexts = []string{
	"label", "last_saved_by", "made", "as_it_was_after", "back_to_now", "chat_files", "chat_files_added", "back_to_project", "file_last",
	"formatted", "source", "raw", "back", "folder_empty", "more_files", "loading", "read_failed", "retry", "file_gone",
	"file_too_large", "file_binary", "file_lfs", "file_link", "updated", "history", "compare",
}

// projectPageState is the state the query names (chat, at), or nil once the page answered 404.
func projectPageState(ctx *context.Context) *anorak_service.ProjectState {
	if ctx.Repo.Project == nil || !ctx.Repo.Permission.CanRead(unit.TypeCode) {
		ctx.NotFound(nil)
		return nil
	}
	var chat int64
	if v := ctx.FormString("chat"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			ctx.NotFound(nil)
			return nil
		}
		chat = n
	}
	s, err := anorak_service.ProjectStateOf(ctx, ctx.Repo.Permission, ctx.Repo.Repository, chat, ctx.FormString("at"))
	if projectPageFailed(ctx, err) {
		return nil
	}
	return s
}

// projectPageFailed answers a page whose state or path refused as 404 and anything else as a server error.
func projectPageFailed(ctx *context.Context, err error) bool {
	if err == nil {
		return false
	}
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok && ae.Status == http.StatusNotFound {
		ctx.NotFound(nil)
	} else {
		ctx.ServerError("project page", err)
	}
	return true
}

// ProjectFiles is a project's Files page: its top folder, a folder opened or a file opened to read, in the state the
// address names.
func ProjectFiles(ctx *context.Context) {
	s := projectPageState(ctx)
	if s == nil {
		return
	}
	p := ctx.PathParam("*")
	kind, err := anorak_service.ProjectPathKind(ctx, ctx.Repo.Repository, s, p)
	if projectPageFailed(ctx, err) {
		return
	}
	head, err := anorak_service.ProjectStateHead(ctx, ctx.Repo.Permission, ctx.Repo.Repository, s)
	if projectPageFailed(ctx, err) {
		return
	}
	texts := map[string]string{}
	for _, name := range projectFilesTexts {
		texts[name] = ctx.Locale.TrString("agents.project.files_" + name)
	}
	ctx.Data["PageIsProjectFiles"] = true
	ctx.Data["ProjectFiles"] = map[string]any{
		"repoLink": ctx.Repo.RepoLink, "name": ctx.Repo.Project.Name, "query": s.Query().Encode(), "head": head, "path": p, "kind": kind, "texts": texts,
	}
	ctx.HTML(http.StatusOK, tplProjectFiles)
}

// projectCodePage takes a project's code page: its home is Files, and a /src address goes to the same file and state
// on Files once the reader may read that state. It says whether it answered.
func projectCodePage(ctx *context.Context) bool {
	if ctx.Repo.Project == nil {
		return false
	}
	if ctx.PathParam("*") == "" { // the project's own address; every /src one names at least its ref
		ProjectFiles(ctx)
		return true
	}
	ProjectCodeRedirect(ctx)
	return true
}

// ProjectCodeRedirect sends a project's code page, its ref and path resolved, to the same file and state on Files.
func ProjectCodeRedirect(ctx *context.Context) {
	if ctx.Repo.Project == nil {
		return
	}
	s, err := anorak_service.ProjectRefState(ctx, ctx.Repo.Permission, ctx.Repo.Repository, ctx.Repo.RefFullName, ctx.Repo.CommitID)
	if projectPageFailed(ctx, err) {
		return
	}
	if _, err := anorak_service.ProjectPathKind(ctx, ctx.Repo.Repository, s, ctx.Repo.TreePath); projectPageFailed(ctx, err) {
		return
	}
	page := "files"
	if ctx.Repo.TreePath != "" {
		page += "/" + util.PathEscapeSegments(ctx.Repo.TreePath)
	}
	ctx.Redirect(anorak_service.ProjectStateLink(ctx.Repo.Repository, page, s))
}
