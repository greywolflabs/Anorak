// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/url"
	"slices"

	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// prepareCreateRepoType keeps the repo type picked on the create page, and the code repo Make one came from (link_to),
// when the form is shown again with an error.
func prepareCreateRepoType(ctx *context.Context) {
	ctx.Data["repo_type"] = ctx.FormString("repo_type")
	ctx.Data["link_to"] = ctx.FormInt64("link_to")
}

// prefillCreateRepo fills the create page from a code repo's Make one: Pipeline picked, its name, initialized so it has
// a branch to save to, private when the code is.
func prefillCreateRepo(ctx *context.Context) {
	if ctx.FormString("repo_type") != "pipeline" {
		return
	}
	prepareCreateRepoType(ctx)
	ctx.Data["repo_name"] = ctx.FormString("repo_name")
	ctx.Data["auto_init"] = ctx.FormBool("auto_init")
	if ctx.FormBool("private") {
		ctx.Data["private"] = true
	}
}

// finishCreateRepoType makes a just created repo a CI repo when that type was picked. The repo exists either way,
// so a failure only warns, and the setting can still be turned on in Settings > Pipelines.
// It answers where the page goes next: the new repo, or for a pipeline repo made by Make one the code repo's Pipelines
// tab, which asks its admin to link it.
func finishCreateRepoType(ctx *context.Context, repo *repo_model.Repository) string {
	if ctx.FormString("repo_type") != "pipeline" {
		return repo.Link()
	}
	if err := anorak_service.SetPipelineRepo(ctx, repo, true); err != nil {
		log.Error("SetPipelineRepo(%s): %v", repo.FullName(), err)
		ctx.Flash.Warning(ctx.Tr("repo.pipelines_repo_type_failed"))
		return repo.Link()
	}
	if link, err := linkBackTo(ctx, repo, ctx.FormInt64("link_to")); err != nil {
		log.Error("linkBackTo(%s): %v", repo.FullName(), err)
	} else if link != "" {
		return link
	}
	return repo.Link()
}

// linkBackTo is the Pipelines tab of the code repo codeID, offering to link the new pipeline repo ci, when the doer is
// an admin there who may link it; "" otherwise. The address is the code repo's own, never one from the request.
func linkBackTo(ctx *context.Context, ci *repo_model.Repository, codeID int64) (string, error) {
	if codeID <= 0 {
		return "", nil
	}
	code, err := repo_model.GetRepositoryByID(ctx, codeID)
	if repo_model.IsErrRepoNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, code, ctx.Doer)
	if err != nil {
		return "", err
	}
	if !anorak_service.CanEditTriggers(perm, code) {
		return "", nil
	}
	linkable, err := anorak_service.LinkableCIRepos(ctx, ctx.Doer, code)
	if err != nil || !slices.ContainsFunc(linkable, func(r *repo_model.Repository) bool { return r.ID == ci.ID }) {
		return "", err
	}
	return code.Link() + "/pipelines?link=" + url.QueryEscape(ci.FullName()), nil
}
