// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"fmt"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

func toAPIAgentSavedWork(ctx *context.APIContext, s *anorak_model.AgentSave, withRefs bool) *api.AgentSavedWork {
	out := &api.AgentSavedWork{
		ID: s.ID, PersonID: s.UserID, Kind: string(s.Kind), Reason: string(s.Reason), Tasks: s.Tasks, Size: s.Size, Checksum: s.Checksum,
		Saved: s.CompletedUnix.AsTime(), DownloadURL: fmt.Sprintf("%s/agents/saved/%d/download", ctx.Repo.Repository.APIURL(), s.ID),
	}
	if out.Tasks == nil {
		out.Tasks = []int64{}
	}
	if m := s.Manifest; m != nil {
		out.Branch, out.Head = m.Branch, m.Head
		if withRefs {
			for _, r := range m.Refs {
				out.Refs = append(out.Refs, &api.AgentSavedRef{Name: r.Name, SHA: r.SHA})
			}
		}
	}
	return out
}

// ListAgentSavedWork lists the repo's saved agent work the caller may see
func ListAgentSavedWork(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/saved repository repoListAgentSavedWork
	// ---
	// summary: List the repo's saved agent work the caller may see, newest first
	// description: A person sees their own while they can read the repo's code; admins see everyone's. The Link header links the next page, if any, with rel next.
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
	//   description: list the saves older than this ID, for the next page
	//   type: integer
	//   format: int64
	// - name: limit
	//   in: query
	//   description: page size, at most 50
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentSavedWorkList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	saves, next, err := anorak_service.ListAgentSaves(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.FormInt64("before"), ctx.FormInt("limit"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	out := make([]*api.AgentSavedWork, 0, len(saves))
	for _, s := range saves {
		out = append(out, toAPIAgentSavedWork(ctx, s, false))
	}
	ctx.SetCursorLinkHeader("before", next)
	ctx.JSON(http.StatusOK, out)
}

// GetAgentSavedWork shows one saved agent work the caller may see, with its refs
func GetAgentSavedWork(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/saved/{id} repository repoGetAgentSavedWork
	// ---
	// summary: Get one saved agent work the caller may see, with its refs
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
	// - name: id
	//   in: path
	//   description: id of the saved work
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentSavedWork"
	//   "404":
	//     "$ref": "#/responses/notFound"
	save, err := anorak_service.GetVisibleAgentSave(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, toAPIAgentSavedWork(ctx, save, true))
}

// DownloadAgentSavedWork streams one saved agent work's bundle the caller may see
func DownloadAgentSavedWork(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/agents/saved/{id}/download repository repoDownloadAgentSavedWork
	// ---
	// summary: Download one saved agent work's git bundle the caller may see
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
	// - name: id
	//   in: path
	//   description: id of the saved work
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     description: the git bundle
	//   "404":
	//     "$ref": "#/responses/notFound"
	save, err := anorak_service.GetVisibleAgentSave(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.PathParamInt64("id"))
	if err != nil {
		writeAgentError(ctx, err)
		return
	}
	bundle, err := anorak_service.OpenAgentSaveBundle(save)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	defer bundle.Close()
	ctx.Resp.Header().Set("X-Anorak-Save-Checksum", save.Checksum)
	ctx.ServeContent(bundle, context.ServeHeaderOptions{
		Filename: fmt.Sprintf("%s-saved-%d.bundle", ctx.Repo.Repository.Name, save.ID), ContentLength: &save.Size, LastModified: save.CompletedUnix.AsTime(),
	})
}
