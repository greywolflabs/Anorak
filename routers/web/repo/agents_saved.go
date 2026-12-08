// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"fmt"
	"net/http"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/templates"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplAgentSavedWork templates.TplName = "repo/agents/saved"

// AgentSavedWork lists the repo's saved agent work the viewer may see, newest first, a page at a time.
func AgentSavedWork(ctx *context.Context) {
	saves, next, err := anorak_service.ListAgentSaves(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.FormInt64("before"), 0)
	if err != nil {
		ctx.ServerError("ListAgentSaves", err)
		return
	}
	ids := make([]int64, 0, len(saves))
	for _, s := range saves {
		ids = append(ids, s.UserID)
	}
	persons, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		ctx.ServerError("GetUsersMapByIDs", err)
		return
	}
	ctx.Data["Title"] = ctx.Tr("agents.saved.title")
	ctx.Data["PageIsAgentSavedWork"] = true
	ctx.Data["AgentSaves"] = saves
	ctx.Data["AgentSavePersons"] = persons
	ctx.Data["AgentSavesNext"] = next
	if agentsNav(ctx) {
		ctx.HTML(http.StatusOK, tplAgentSavedWork)
	}
}

// AgentSavedWorkDownload streams a saved bundle the viewer may see, under a name the server makes.
func AgentSavedWorkDownload(ctx *context.Context) {
	save, err := anorak_service.GetVisibleAgentSave(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.PathParamInt64("id"))
	if _, notFound := errors.AsType[*anorak_service.AgentError](err); notFound {
		ctx.NotFound(nil)
		return
	}
	if err != nil {
		ctx.ServerError("GetVisibleAgentSave", err)
		return
	}
	bundle, err := anorak_service.OpenAgentSaveBundle(save)
	if err != nil {
		ctx.ServerError("OpenAgentSaveBundle", err)
		return
	}
	defer bundle.Close()
	ctx.Resp.Header().Set("X-Anorak-Save-Checksum", save.Checksum)
	ctx.ServeContent(bundle, context.ServeHeaderOptions{
		Filename: fmt.Sprintf("%s-saved-%d.bundle", ctx.Repo.Repository.Name, save.ID), ContentLength: &save.Size, LastModified: save.CompletedUnix.AsTime(),
	})
}
