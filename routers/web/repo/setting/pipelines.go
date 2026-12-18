// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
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
		if ctx.Data["AdminsPutLive"], err = putlive.AdminsPutLive(ctx, repo.ID); err != nil {
			ctx.ServerError("AdminsPutLive", err)
			return
		}
		if err := repo.LoadOwner(ctx); err != nil {
			ctx.ServerError("LoadOwner", err)
			return
		}
		if repo.Owner.IsOrganization() { // never a user's
			setting, err := anorak_model.GetPipelineSetting(ctx, repo.ID)
			if err != nil {
				ctx.ServerError("GetPipelineSetting", err)
				return
			}
			ctx.Data["CanShareWithMembers"], ctx.Data["MembersOwnRepos"] = true, setting.MembersOwnRepos
		}
	} else if !setLinksData(ctx, repo) {
		return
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

// PipelinesPromotePost saves a pipeline repository's "Who can put changes live" and "Before changes go live".
func PipelinesPromotePost(ctx *context.Context) {
	repo := ctx.Repo.Repository
	isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("IsPipelineRepo", err)
		return
	}
	if !isCI {
		ctx.NotFound(nil)
		return
	}
	if v := ctx.FormString("admins_put_live"); v != "" {
		if err := anorak_service.SetAdminsPutLive(ctx, ctx.Doer, repo, v == "true"); errors.Is(err, util.ErrInvalidArgument) {
			ctx.JSONError(err.Error())
			return
		} else if err != nil {
			ctx.ServerError("SetAdminsPutLive", err)
			return
		}
	}
	if v := ctx.FormString("review_approvals"); v != "" { // "" keeps custom rules as they are
		n, err := strconv.ParseInt(v, 10, 64)
		if err == nil {
			err = anorak_service.SetReviewRule(ctx, ctx.Doer, repo, n)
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

// settingsLink is a linked pipeline repository on the code repository's Settings › Pipelines.
type settingsLink struct {
	Repo      *repo_model.Repository
	Pipelines int // its files with a row here
}

// settingsUse is a single pipeline the code repository uses from a repository it doesn't link.
type settingsUse struct {
	Name, From, File, Link string
}

// setLinksData gives the code repository's page its links, what it may link, and its single-pipeline uses.
func setLinksData(ctx *context.Context, repo *repo_model.Repository) bool {
	links, err := anorak_model.ListCILinks(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("ListCILinks", err)
		return false
	}
	triggers, err := anorak_model.ListTriggers(ctx, repo.ID)
	if err != nil {
		ctx.ServerError("ListTriggers", err)
		return false
	}
	rows := make([]settingsLink, 0, len(links))
	for _, l := range links {
		row := settingsLink{Repo: l}
		for _, t := range triggers {
			if t.IsFileOwned() && t.CIRepoID == l.ID {
				row.Pipelines++
			}
		}
		rows = append(rows, row)
	}
	linkable, err := anorak_service.LinkableCIRepos(ctx, ctx.Doer, repo)
	if err != nil {
		ctx.ServerError("LinkableCIRepos", err)
		return false
	}
	linkable = slices.DeleteFunc(linkable, func(r *repo_model.Repository) bool {
		return slices.ContainsFunc(links, func(l *repo_model.Repository) bool { return l.ID == r.ID })
	})
	visible, err := anorak_service.ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return false
	}
	var uses []settingsUse
	for _, t := range triggers {
		if t.IsFileOwned() {
			continue
		}
		use := settingsUse{Name: t.Name, File: t.PipelineFile(), Link: repo.Link() + "/pipelines/shared/" + strconv.FormatInt(t.ID, 10)}
		if i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID }); i >= 0 {
			use.From = visible[i].FullName()
		}
		uses = append(uses, use)
	}
	ctx.Data["Links"], ctx.Data["Linkable"], ctx.Data["SingleUses"] = rows, linkable, uses
	return true
}

// PipelinesLinkPost links the pipeline repository ci_repo_id: its pipelines start here as each one's Starts on says.
func PipelinesLinkPost(ctx *context.Context) {
	ci, err := repo_model.GetRepositoryByID(ctx, ctx.FormInt64("ci_repo_id"))
	if repo_model.IsErrRepoNotExist(err) {
		ctx.JSONError(ctx.Tr("repo.settings.pipelines_link_unknown"))
		return
	} else if err != nil {
		ctx.ServerError("GetRepositoryByID", err)
		return
	}
	err = anorak_service.LinkCIRepo(ctx, ctx.Doer, ctx.Repo.Repository, ci)
	if err == nil && ctx.FormString("from") == "pipelines" { // linked from the Pipelines tab, which shows its pipelines next
		ctx.Flash.Success(ctx.Tr("repo.settings.pipelines_linked"))
		ctx.JSONRedirect(ctx.Repo.RepoLink + "/pipelines?ci=" + url.QueryEscape(ci.FullName()))
		return
	}
	linkDone(ctx, err, "repo.settings.pipelines_linked")
}

// PipelinesUnlinkPost unlinks the pipeline repository ci_repo_id: its pipelines stop starting here.
func PipelinesUnlinkPost(ctx *context.Context) {
	linkDone(ctx, anorak_service.UnlinkCIRepo(ctx, ctx.Doer, ctx.Repo.Repository, ctx.FormInt64("ci_repo_id")), "repo.settings.pipelines_unlinked")
}

func linkDone(ctx *context.Context, err error, done string) {
	switch {
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, util.ErrPermissionDenied):
		ctx.JSONError(err.Error())
	case err != nil:
		ctx.ServerError("link", err)
	default:
		ctx.Flash.Success(ctx.Tr(done))
		ctx.JSONRedirect(ctx.Repo.RepoLink + "/settings/pipelines")
	}
}
