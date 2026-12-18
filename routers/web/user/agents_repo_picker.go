// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"strconv"
	"strings"

	repo_model "gitea.dev/models/repo"
	api "gitea.dev/modules/structs"
	"gitea.dev/routers/common"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// AgentsRepoPicker lists repos the doer may add to a task of the repo with ID home: one they drive (task, its index)
// or the one a composer starts, named from text and issues. pick=<id>:<name> asks about the composer's picks again.
func AgentsRepoPicker(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	home, err := repo_model.GetRepositoryByID(ctx, ctx.FormInt64("home"))
	if repo_model.IsErrRepoNotExist(err) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetRepositoryByID", err)
		return
	}
	ask := anorak_service.RepoPickerAsk{Task: ctx.FormInt64("task"), Query: ctx.FormString("q"), Text: ctx.FormString("text")}
	for _, p := range ctx.FormStrings("pick") {
		id, name, _ := strings.Cut(p, ":")
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			ask.Picked = append(ask.Picked, anorak_service.RepoPickID{ID: n, Name: name})
		}
	}
	for id := range strings.SplitSeq(ctx.FormString("issues"), ",") {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			ask.Issues = append(ask.Issues, n)
		}
	}
	picker, err := anorak_service.PickRepos(ctx, ctx.Doer, home, ask)
	if err != nil {
		if !common.AgentRefusal(ctx.Base, err) {
			ctx.ServerError("PickRepos", err)
		}
		return
	}
	out := api.AgentRepoPicker{Blocked: picker.Blocked, NameDefault: picker.NameDefault, NameIssue: picker.NameIssue, Found: toAPIRepoPicks(picker.Found), Picked: toAPIRepoPicks(picker.Picked)}
	ctx.JSON(http.StatusOK, out)
}

func toAPIRepoPicks(picks []*anorak_service.RepoPick) []*api.AgentRepoPick {
	out := make([]*api.AgentRepoPick, 0, len(picks))
	for _, p := range picks {
		out = append(out, &api.AgentRepoPick{
			ID: p.Repo.ID, FullName: p.Repo.FullName(), Owner: p.Repo.OwnerName, Name: p.Repo.Name, Visibility: p.Visibility,
			WhyNot: p.Why, MorePrivate: p.MorePrivate, MoreOpen: p.MoreOpen, PublicName: p.PublicName,
		})
	}
	return out
}
