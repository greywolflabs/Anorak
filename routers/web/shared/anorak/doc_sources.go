// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Repo Settings → Agents → Outside sources: an admin links one
// of their own sources to the repo's Drive search; any admin unlinks.

// repoDocSourcesData fills the section: the repo's links, live or paused, and the doer's own sources left to link.
func repoDocSourcesData(ctx *context.Context) error {
	if !setting.AnorakDocs.OutsideSourcesOn() {
		return nil
	}
	linked, err := anorak_service.ListRepoDocSources(ctx, ctx.Repo.Repository)
	if err != nil {
		return err
	}
	own, err := anorak_service.ListDocSources(ctx, ctx.Doer)
	if err != nil {
		return err
	}
	ids := make(map[int64]bool, len(linked))
	for _, l := range linked {
		ids[l.Source.ID] = true
	}
	linkable := make([]*anorak_model.DocSource, 0, len(own))
	for _, s := range own {
		if !ids[s.ID] {
			linkable = append(linkable, s)
		}
	}
	ctx.Data["RepoDocSourcesOn"] = true
	ctx.Data["RepoDocSources"] = linked
	ctx.Data["RepoDocSourcesLinkable"] = linkable
	ctx.Data["RepoDocSourcesCanLink"] = anorak_service.DocSourcesOn(ctx.Doer)
	return nil
}

// RepoDocSourceLinkPost links one of the doer's sources to the repo.
func RepoDocSourceLinkPost(ctx *context.Context) {
	if err := anorak_service.LinkDocSource(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormInt64("source_id")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.linked"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}

// RepoDocSourceUnlinkPost takes a source out of the repo's search.
func RepoDocSourceUnlinkPost(ctx *context.Context) {
	if err := anorak_service.UnlinkDocSource(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormInt64("source_id")); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.unlinked"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/agents")
}
