// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelines templates.TplName = "repo/settings/pipelines"

func Pipelines(ctx *context.Context) {
	ctx.Data["Title"] = ctx.Tr("repo.settings.pipelines")
	ctx.Data["PageIsSettingsPipelines"] = true

	isPipelineRepo, err := anorak_model.IsPipelineRepo(ctx, ctx.Repo.Repository.ID)
	if err != nil {
		ctx.ServerError("IsPipelineRepo", err)
		return
	}
	ctx.Data["IsPipelineRepo"] = isPipelineRepo
	repo := ctx.Repo.Repository
	if isPipelineRepo {
		if ctx.Data["CIUsedBy"], err = anorak_model.ListReadableCILinkUsers(ctx, ctx.Doer, repo.ID); err != nil {
			ctx.ServerError("ListReadableCILinkUsers", err)
			return
		}
		if !setReviewData(ctx, repo) {
			return
		}
		if err := repo.LoadOwner(ctx); err != nil {
			ctx.ServerError("LoadOwner", err)
			return
		}
		if isStore, _ := ctx.Data["AnorakIsStore"].(bool); repo.Owner.IsOrganization() && !isStore { // never a user's, nor a store, whose access follows its code repo
			setting, err := anorak_model.GetPipelineSetting(ctx, repo.ID)
			if err != nil {
				ctx.ServerError("GetPipelineSetting", err)
				return
			}
			ctx.Data["CanShareWithMembers"], ctx.Data["MembersOwnRepos"] = true, setting.MembersOwnRepos
		}
	} else {
		store, err := anorak_model.OwnStoreOf(ctx, repo.ID)
		if err != nil {
			ctx.ServerError("OwnStoreOf", err)
			return
		}
		if store != nil {
			ctx.Data["OwnStore"] = store
			ctx.Data["OwnStoreCloneURL"] = repo_model.ComposeHTTPSCloneURL(ctx, store.OwnerName, store.Name)
			if !setReviewData(ctx, store) {
				return
			}
		} else {
			ctx.Data["Review"] = &anorak_service.ReviewRule{}
		}
		setting, err := anorak_model.GetPipelineSetting(ctx, repo.ID)
		if err != nil {
			ctx.ServerError("GetPipelineSetting", err)
			return
		}
		ctx.Data["WritersPromote"] = setting.WritersPromote
	}

	ctx.HTML(http.StatusOK, tplPipelines)
}

// setReviewData gives the page what "Before changes go live" says for repo, the pipeline repository it's about.
func setReviewData(ctx *context.Context, repo *repo_model.Repository) bool {
	rule, err := anorak_service.ReadReviewRule(ctx, repo)
	if err != nil {
		ctx.ServerError("ReadReviewRule", err)
		return false
	}
	ctx.Data["Review"], ctx.Data["ReviewRepo"] = rule, repo
	return true
}

// PipelinesPromotePost saves who may promote in the repo's own pipeline store (its admins, or everyone who can change
// its code) and "Before changes go live", for the store or, on a pipeline repository, itself.
func PipelinesPromotePost(ctx *context.Context) {
	repo := ctx.Repo.Repository
	isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("IsPipelineRepo", err)
		return
	}
	reviewed := repo
	if !isCI {
		if err := anorak_model.SetWritersPromote(ctx, repo.OwnerID, repo.ID, ctx.FormBool("writers_promote")); err != nil {
			ctx.ServerError("SetWritersPromote", err)
			return
		}
		if reviewed, err = anorak_model.OwnStoreOf(ctx, repo.ID); err != nil {
			ctx.ServerError("OwnStoreOf", err)
			return
		}
	}
	if v := ctx.FormString("review_approvals"); v != "" && reviewed != nil { // "" keeps custom rules as they are
		n, err := strconv.ParseInt(v, 10, 64)
		if err == nil {
			err = anorak_service.SetReviewRule(ctx, reviewed, n)
		}
		if errors.Is(err, strconv.ErrSyntax) || errors.Is(err, strconv.ErrRange) || errors.Is(err, util.ErrInvalidArgument) {
			ctx.JSONError(ctx.Tr("repo.settings.pipelines_review_invalid"))
			return
		} else if err != nil {
			ctx.ServerError("SetReviewRule", err)
			return
		}
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/pipelines")
}

func PipelinesRepoPost(ctx *context.Context) {
	if isStore, _ := ctx.Data["AnorakIsStore"].(bool); isStore {
		ctx.JSONError(ctx.Tr("repo.settings.pipelines_store_stays"))
		return
	}
	if err := anorak_service.SetPipelineRepo(ctx, ctx.Repo.Repository, ctx.FormBool("pipeline_repo")); errors.Is(err, util.ErrInvalidArgument) {
		ctx.JSONError(err.Error())
		return
	} else if err != nil {
		ctx.ServerError("SetPipelineRepo", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/pipelines")
}

// PipelinesMembersPost saves whether members' own repos may use this org pipeline repo through team read.
func PipelinesMembersPost(ctx *context.Context) {
	err := anorak_service.SetMembersOwnRepos(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormBool("members_own_repos"))
	if errors.Is(err, util.ErrInvalidArgument) {
		ctx.JSONError(ctx.Tr("repo.settings.pipelines_members_not_org"))
		return
	} else if err != nil {
		ctx.ServerError("SetMembersOwnRepos", err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.settings.update_settings_success"))
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/pipelines")
}
