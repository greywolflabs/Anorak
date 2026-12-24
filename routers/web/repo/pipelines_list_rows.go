// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"cmp"
	"net/url"
	"path"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// fileRow is one row of a list's pipeline files: a file, or on a code repository's list a pipeline it uses.
type fileRow struct {
	Path     string
	Base     string
	Folder   string
	Link     string
	Filter   string // what the filter box matches
	Title    string
	Dot      string
	Tag      string // live, off or update
	TagTitle string
	Text     string
	Broken   bool
	Use      int64    // the use whose own page the row opens, 0 for a file's page
	use      *listUse // the use the row stands for, also on its file's page
}

// fileRowFolder is a folder's rows, "" the top level.
type fileRowFolder struct {
	Folder string
	Rows   []*fileRow
}

// useGroup is a pipeline repository the list shows no files of, with the pipelines the code repository uses from it.
type useGroup struct {
	Repo    string // "" for the ones it may no longer use, which nothing names
	Folders []fileRowFolder
}

// listUse is a pipeline the code repository uses, as its list shows it.
type listUse struct {
	T      *anorak_model.Trigger
	CI     *repo_model.Repository // nil when the code repository may no longer use its pipeline repository
	Events string
	Dot    string
	Pinned int    // the version it stays on, 0 for none or one no longer in the history
	Update bool   // newer versions change its pipeline
	Off    string // why nothing starts it, "" while it is on
}

func (u *listUse) tag() (tag, title string) {
	switch {
	case u.Off != "":
		return "off", u.Off
	case u.Update:
		return "update", ""
	}
	return "live", ""
}

// listUses reads the pipelines the code repository uses from pipeline repositories, oldest first.
func listUses(ctx *context.Context) ([]*listUse, bool) {
	if uses, ok := ctx.Data["listUses"].([]*listUse); ok {
		return uses, true
	}
	code := ctx.Repo.Repository
	triggers, err := anorak_model.ListTriggers(ctx, code.ID)
	if err != nil {
		ctx.ServerError("ListTriggers", err)
		return nil, false
	}
	visible, err := anorak_service.ListVisiblePipelineRepos(ctx, code)
	if err != nil {
		ctx.ServerError("ListVisiblePipelineRepos", err)
		return nil, false
	}
	latest, err := anorak_model.LatestShownRuns(ctx, code.ID)
	if err != nil {
		ctx.ServerError("LatestRuns", err)
		return nil, false
	}
	uses := []*listUse{}
	pinned := map[*repo_model.Repository][]*anorak_model.Trigger{} // by pipeline repo, whose versions are read once
	for _, t := range triggers {
		if t.IsFileOwned() {
			continue
		}
		u := &listUse{T: t, Events: eventsSummary(ctx, t.Events), Off: useOffText(ctx, t.OffReason)}
		if i := slices.IndexFunc(visible, func(r *repo_model.Repository) bool { return r.ID == t.CIRepoID }); i >= 0 {
			u.CI = visible[i]
			if t.CIRefType == anorak_model.CIRefVersion {
				if v, err := anorak_service.VersionAt(ctx, visible[i], t.CIRef); err == nil {
					u.Pinned = v.Number
				}
				pinned[visible[i]] = append(pinned[visible[i]], t)
			}
		}
		switch {
		case u.Off != "":
		case u.CI == nil:
			u.Off = ctx.Locale.TrString("repo.pipelines_shared_hidden")
		case t.HasStageLine():
			u.Off = ctx.Locale.TrString("repo.pipelines_shared_stage_line", pipeline.FormatStages(t.Stages))
		case !t.Enabled:
			u.Off = ctx.Locale.TrString("repo.pipelines_list_off_here")
		}
		if r := latest[t.ID]; r != nil {
			switch r.Status {
			case anorak_model.RunSuccess:
				u.Dot = "ok"
			case anorak_model.RunFailure, anorak_model.RunCancelled:
				u.Dot = "fail"
			default:
				u.Dot = "run"
			}
		}
		uses = append(uses, u)
	}
	for ci, ts := range pinned {
		updates, err := anorak_service.PendingUseUpdates(ctx, ci, ts)
		if err != nil { // the rows show without their tags rather than not at all
			log.Error("PendingUseUpdates(%s): %v", ci.FullName(), err)
			continue
		}
		for _, u := range uses {
			u.Update = u.Update || updates[u.T.ID].Pending()
		}
	}
	ctx.Data["listUses"] = uses
	return uses, true
}

// fileRows are a list's pipeline files by folder as l lists them; href is a file's page, its path appended.
func fileRows(folders []anorak_service.PipelineFolder, l *listedFiles, href string) []fileRowFolder {
	out := make([]fileRowFolder, 0, len(folders))
	for _, f := range folders {
		rows := make([]*fileRow, 0, len(f.Files))
		for _, p := range f.Files {
			r := &fileRow{
				Path: p.Path, Base: p.Base(), Folder: p.Folder, Link: href + url.QueryEscape(p.Path), Filter: p.Path + " " + p.Name,
				Title: p.Description, Broken: p.Broken, Tag: l.Tags[p.Path], Text: l.Subtitles[p.Path],
			}
			if fr := l.Runs[p.Path]; fr != nil {
				r.Dot = fr.Dot
			}
			rows = append(rows, r)
		}
		out = append(out, fileRowFolder{Folder: f.Folder, Rows: rows})
	}
	return out
}

// useRow is u's own row, which opens its page: named by its file, or by its typed name for an older line of several.
func useRow(ctx *context.Context, u *listUse) *fileRow {
	file := u.T.PipelineFile()
	r := &fileRow{Path: file, Base: u.T.Name, Link: sharedUseLink(ctx.Repo.Repository, u.T.ID), Filter: file + " " + u.T.Name, Dot: u.Dot, Text: u.Events, Use: u.T.ID, use: u}
	if file != "" {
		r.Base = path.Base(file)
		if dir := path.Dir(file); dir != "." {
			r.Folder = dir
		}
	}
	if u.CI != nil {
		r.Filter += " " + u.CI.FullName()
	}
	if u.Pinned > 0 {
		r.Text = ctx.Locale.TrString("repo.pipelines_list_pinned", u.Pinned) + " · " + r.Text
	}
	r.Tag, r.TagTitle = u.tag()
	return r
}

// addRow puts r after its file's last row, else at the end of its folder, which it adds when the list has none.
func addRow(folders []fileRowFolder, r *fileRow) []fileRowFolder {
	for i := range folders {
		if folders[i].Folder != r.Folder {
			continue
		}
		at := len(folders[i].Rows)
		for j, o := range folders[i].Rows {
			if o.Path == r.Path {
				at = j + 1
			}
		}
		folders[i].Rows = slices.Insert(folders[i].Rows, at, r)
		return folders
	}
	if r.Folder == "" { // the top level has no heading, so it goes first
		return slices.Insert(folders, 0, fileRowFolder{Rows: []*fileRow{r}})
	}
	return append(folders, fileRowFolder{Folder: r.Folder, Rows: []*fileRow{r}})
}

// nameRows says a use's typed name before what starts it where its file has several rows, the only place a list does.
func nameRows(folders []fileRowFolder) {
	n := map[string]int{}
	for _, f := range folders {
		for _, r := range f.Rows {
			n[r.Path]++
		}
	}
	for _, f := range folders {
		for _, r := range f.Rows {
			if r.use != nil && r.Path != "" && n[r.Path] > 1 {
				r.Text = r.use.T.Name + " · " + r.Text
			}
		}
	}
}

// groupRows are rows, a linked pipeline repository's files on a code repository's list, with the pipelines it uses from
// that repository: the use that stands in for a file's start rule says what starts it on the file's own row, as the
// file's page shows it, and every other use has its row after its file's.
func groupRows(ctx *context.Context, ci *repo_model.Repository, rows []fileRowFolder, uses []*listUse) ([]fileRowFolder, bool) {
	var triggers []*anorak_model.Trigger
	perFile := map[string]int{}
	for _, u := range uses {
		if u.CI != nil && u.CI.ID == ci.ID {
			triggers = append(triggers, u.T)
			perFile[u.T.PipelineFile()]++
		}
	}
	if len(triggers) == 0 {
		return rows, true
	}
	folds, _, err := anorak_service.CanUsePipelineRepo(ctx, ctx.Repo.Repository, ci)
	if err != nil {
		ctx.ServerError("CanUsePipelineRepo", err)
		return nil, false
	}
	byPath := map[string]*fileRow{}
	for _, f := range rows {
		for _, r := range f.Rows {
			byPath[r.Path] = r
		}
	}
	for _, u := range uses {
		if u.CI == nil || u.CI.ID != ci.ID {
			continue
		}
		file := u.T.PipelineFile()
		r := byPath[file]
		if r == nil || !folds || anorak_service.FoldedUse(triggers, ci, file) != u.T {
			rows = addRow(rows, useRow(ctx, u))
			continue
		}
		r.use, r.Filter = u, r.Filter+" "+u.T.Name
		if perFile[file] > 1 { // its own last run, not the file's here
			r.Dot = u.Dot
		}
		r.Text = u.Events + dotSuffix(ctx, r.Dot)
		r.Tag, r.TagTitle = u.tag()
	}
	nameRows(rows)
	return rows, true
}

// useGroups are the pipelines the code repository uses that no listed group shows: one group per pipeline repository,
// then the ones of repositories it may no longer use.
func useGroups(ctx *context.Context, uses []*listUse, listed []codeLink) []useGroup {
	sorted := slices.SortedStableFunc(slices.Values(uses), func(a, b *listUse) int {
		pa, pb := a.T.PipelineFile(), b.T.PipelineFile()
		return cmp.Or(cmp.Compare(path.Dir(pa), path.Dir(pb)), cmp.Compare(pa, pb))
	})
	var groups []useGroup
	var gone useGroup
	for _, u := range sorted {
		switch {
		case u.CI == nil:
			gone.Folders = addRow(gone.Folders, useRow(ctx, u))
		case slices.ContainsFunc(listed, func(l codeLink) bool { return l.Repo.ID == u.CI.ID }):
		default:
			i := slices.IndexFunc(groups, func(g useGroup) bool { return g.Repo == u.CI.FullName() })
			if i < 0 {
				groups, i = append(groups, useGroup{Repo: u.CI.FullName()}), len(groups)
			}
			groups[i].Folders = addRow(groups[i].Folders, useRow(ctx, u))
		}
	}
	slices.SortFunc(groups, func(a, b useGroup) int { return cmp.Compare(a.Repo, b.Repo) })
	if gone.Folders != nil {
		groups = append(groups, gone)
	}
	for _, g := range groups {
		nameRows(g.Folders)
	}
	return groups
}

// setUseGroups fills a code repository's list with the pipelines it uses that no linked group lists, and whether the
// viewer may use another.
func setUseGroups(ctx *context.Context) bool {
	uses, ok := listUses(ctx)
	if !ok {
		return false
	}
	links, _, err := codeLinks(ctx)
	if err != nil {
		ctx.ServerError("codeLinks", err)
		return false
	}
	code := ctx.Repo.Repository
	ctx.Data["UseGroups"] = useGroups(ctx, uses, links)
	ctx.Data["CanUseShared"] = ctx.IsSigned && !code.IsArchived && anorak_service.CanEditTriggers(ctx.Repo.Permission, code)
	return true
}

// dotSuffix says after a row's text that its last run is still going.
func dotSuffix(ctx *context.Context, dot string) string {
	switch dot {
	case "run":
		return " · " + ctx.Locale.TrString("actions.status.running")
	case "wait":
		return " · " + ctx.Locale.TrString("actions.status.waiting")
	}
	return ""
}
