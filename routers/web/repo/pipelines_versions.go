// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"

	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/json"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/util"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplPipelineVersions templates.TplName = "repo/pipelines/versions"

// pipelineVersionRow is one row of History.
type pipelineVersionRow struct {
	*anorak_service.Version
	Live   bool   // production's newest
	View   string // the Pipelines page on this version
	Export string // this version as a .zip
}

// storeClone is the Clone box: the pipeline repository's clone addresses, as its Code button offers them, and its page.
type storeClone struct {
	*repo_model.CloneLink
	Link        string
	Export      string        // production as a .zip
	Title, Desc template.HTML // the box's own, "" for the pipeline repository's
}

func storeCloneOf(ctx *context.Context, repo *repo_model.Repository) *storeClone {
	return &storeClone{
		CloneLink: repo.CloneLink(ctx, ctx.Doer),
		Link:      repo.Link(),
		Export:    repo.Link() + "/archive/" + util.PathEscapeSegments(repo.DefaultBranch) + ".zip",
	}
}

// PipelinesVersions is History: production's versions, newest first, all or one pipeline's, with Clone and Export.
func PipelinesVersions(ctx *context.Context) {
	site := pipelineSiteOf(ctx)
	if isCI, _ := ctx.Data["IsAnorakPipelineRepo"].(bool); !isCI {
		code, _, ok := codePipelineSite(ctx)
		if !ok {
			return
		}
		if code == nil {
			ctx.NotFound(nil)
			return
		}
		site = code
		ctx.Data["PipelineSite"] = site
	}
	if !shared_anorak.SetPipelinesPage(ctx, shared_anorak.PipelinesHistory) {
		return
	}
	ctx.Data["Title"] = ctx.Tr("repo.pipelines_sub_history")
	ctx.Data["StoreClone"] = storeCloneOf(ctx, site.Repo)
	if site.Code != nil && !setHistoryRepos(ctx, site) {
		return
	}
	if site.Repo.IsEmpty {
		ctx.HTML(http.StatusOK, tplPipelineVersions)
		return
	}
	file := ctx.FormString("file")
	ctx.Data["VersionsFile"] = file
	prod, err := anorak_service.ResolvePipelineRef(ctx, site.Repo, "branch", site.Repo.DefaultBranch)
	if err != nil {
		ctx.ServerError("ResolvePipelineRef", err)
		return
	}
	files, err := anorak_service.ListPipelineFiles(ctx, site.Repo, prod.Commit)
	if err != nil {
		ctx.ServerError("ListPipelineFiles", err)
		return
	}
	var pipelines []string
	for _, f := range files.Files {
		pipelines = append(pipelines, f.Path)
	}
	ctx.Data["VersionsPipelines"] = pipelines
	page := max(ctx.FormInt("page"), 1)
	versions, total, err := anorak_service.ListVersions(ctx, site.Repo, file, page)
	if err != nil {
		ctx.ServerError("ListVersions", err)
		return
	}
	rows := make([]*pipelineVersionRow, 0, len(versions))
	for _, v := range versions {
		view := site.Link + "?" + site.RefQuery("commit", v.Commit)
		if file != "" {
			view += "&file=" + url.QueryEscape(file)
		}
		rows = append(rows, &pipelineVersionRow{
			Version: v, Live: v.Commit == prod.Commit, View: view,
			Export: site.Repo.Link() + "/archive/" + v.Commit + ".zip",
		})
	}
	ctx.Data["Versions"] = rows
	if !setRestore(ctx, site) {
		return
	}
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(int64(total)).PerPageLimit(anorak_service.VersionsPageSize).CurPage(page).Build()
	ctx.HTML(http.StatusOK, tplPipelineVersions)
}

// historyRepo is a linked pipeline repo whose History a code repo's History offers when it links several.
type historyRepo struct {
	Name string
	Link string
	On   bool
}

// setHistoryRepos fills History of a code repo linking several pipeline repos the doer can read: which one it shows.
func setHistoryRepos(ctx *context.Context, site *pipelineSite) bool {
	links, _, err := codeLinks(ctx)
	if err != nil {
		ctx.ServerError("codeLinks", err)
		return false
	}
	if len(links) < 2 {
		return true
	}
	repos := make([]historyRepo, len(links))
	for i, l := range links {
		repos[i] = historyRepo{Name: l.Repo.FullName(), Link: site.Link + "/history?ci=" + url.QueryEscape(l.Repo.FullName()), On: l.Repo.ID == site.Repo.ID}
	}
	ctx.Data["HistoryRepos"] = repos
	return true
}

// versionsRestore is what History's Restore buttons need: the doer saves drafts here, so may restore or ask to.
type versionsRestore struct {
	Link       string            `json:"link"`
	CanPromote bool              `json:"can_promote"` // else Ask to restore
	TakeBack   string            `json:"take_back"`
	Texts      map[string]string `json:"texts"`
}

// restoreWaiting is the doer's restore waiting for review, which History says above the list.
type restoreWaiting struct {
	Number int64
	Title  string
	URL    string
}

// setRestore fills History's Restore for people who save drafts here, and their restore waiting for review.
func setRestore(ctx *context.Context, site *pipelineSite) bool {
	saver, err := site.draftSaver(ctx)
	if err != nil {
		ctx.ServerError("draftSaver", err)
		return false
	} else if !saver {
		return true
	}
	r := &versionsRestore{Link: site.Post("restore"), CanPromote: site.Perm.CanPromote(), TakeBack: site.Post("restore/take-back"), Texts: map[string]string{}}
	for _, k := range nodeEditorTexts {
		r.Texts[k] = ctx.Locale.TrString("repo.pipelines_editor_" + k)
	}
	data, err := json.Marshal(r)
	if err != nil {
		ctx.ServerError("Marshal", err)
		return false
	}
	ctx.Data["VersionsRestore"], ctx.Data["VersionsRestoreJSON"] = r, string(data)
	pr, has, err := anorak_service.RestorePull(ctx, site.Repo, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("RestorePull", err)
		return false
	}
	if has {
		ctx.Data["RestoreWaiting"] = &restoreWaiting{Number: pr.Index, Title: pr.Issue.Title, URL: site.Repo.Link() + "/pulls/" + strconv.FormatInt(pr.Index, 10)}
	}
	return true
}

// PipelineRestorePost puts production back to one of its versions, all of it or one file, as a promote; with check it
// answers what the dialog shows. A one-file restore the checks refuse says so, and that restoring everything may pass.
func PipelineRestorePost(ctx *context.Context) {
	var req struct {
		Version    string  `json:"version"`
		File       string  `json:"file"`
		Check      bool    `json:"check"`
		Production string  `json:"production"`
		Note       string  `json:"note"`
		Reviewers  []int64 `json:"reviewers"`
		Teams      []int64 `json:"teams"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(ctx.Resp, ctx.Req.Body, 64*1024)).Decode(&req); err != nil {
		ctx.JSONError("the request isn't JSON")
		return
	}
	site := pipelineSiteOf(ctx)
	var out any
	var err error
	if req.Check {
		var c *anorak_service.ProposalCheck
		if c, err = anorak_service.CheckRestore(ctx, ctx.Doer, site.Perm, site.Repo, req.Version, req.File); err == nil {
			for _, f := range c.Files {
				labelStarts(ctx, f)
			}
		}
		out = c
	} else {
		out, err = anorak_service.Restore(ctx, &anorak_service.RestoreInput{
			Doer: ctx.Doer, Perm: site.Perm, Repo: site.Repo, Version: req.Version, File: req.File, Production: req.Production,
			Note: req.Note, Reviewers: req.Reviewers, Teams: req.Teams,
		})
	}
	if invalid, ok := errors.AsType[*anorak_service.ProposalInvalid](err); ok && req.File != "" {
		ctx.JSON(http.StatusUnprocessableEntity, map[string]any{"errors": invalid.Findings, "errorMessage": invalid.Error(), "restore_all": true})
		return
	}
	shared_anorak.AnswerProposal(ctx, out, err)
}

// PipelineRestoreTakeBackPost closes the doer's restore waiting for review.
func PipelineRestoreTakeBackPost(ctx *context.Context) {
	err := anorak_service.TakeBackRestore(ctx, ctx.Doer, pipelineSiteOf(ctx).Repo)
	shared_anorak.AnswerProposal(ctx, map[string]bool{"ok": true}, err)
}
