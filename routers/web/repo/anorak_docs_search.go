// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Drive search: file names and text across the whole Drive, and
// the tasks' artifacts the viewer may read.

const (
	tplDocsSearch     templates.TplName = "repo/docs/search"
	tplDocsSourcePage templates.TplName = "repo/docs/source_page"
)

const docsUnsearchableMax = 3 // named under the results; more are counted

// DocsSearchRow is a file of the results. An artifact's row names its task, which links to the task's artifacts; an
// outside source's page links to its fetched text.
type DocsSearchRow struct {
	*anorak_service.DriveSearchFile
	Link, Folder string
	IsPDF        bool
	By           *user_model.User
	TaskLink     string
}

// DocsUnsearchableRow is a file search finds only by name.
type DocsUnsearchableRow struct {
	Sep, Name, Link string // Sep goes before the name: nothing, a comma or "and"
	State           anorak_model.DocTextState
}

// DocsSearch shows the files matching ?q=, twenty a page.
func DocsSearch(ctx *context.Context) {
	q := strings.TrimSpace(ctx.FormString("q"))
	if q == "" {
		ctx.Redirect(docsLink(ctx, ""))
		return
	}
	docsData(ctx, "")
	if v := docsStorageData(ctx); v != nil && v.Reason != "" && !v.LastOK.IsZero() {
		ctx.Data["DocsSearchAsOf"] = v.LastOK // the share doesn't answer: results are as its last check left them
	}
	ctx.Data["Title"] = ctx.Locale.TrString("repo.docs.search_title", q)
	ctx.Data["DocsCrumbSuffix"] = ctx.Locale.TrString("repo.docs.search_crumb")
	ctx.Data["DocsKeyword"] = q
	page := min(max(ctx.FormInt("page"), 1), 100*1000) // bounded, so the offset can't overflow
	var reader anorak_service.DriveReader
	if !docsPersonal(ctx) {
		reader = anorak_service.DriveReaderFor(ctx, ctx.Repo.Permission)
	}
	reader.Sources = true
	in := anorak_service.ParseDriveIn(ctx.FormString("in"))
	if !docsSearchFilter(ctx, reader, in, q) {
		return
	}
	res, err := anorak_service.SearchDriveIn(ctx, docsDrive(ctx), reader, in, q, page)
	if errors.Is(err, anorak_service.ErrDocSourceNotExist) {
		ctx.NotFound(nil)
		return
	}
	if live, ok := errors.AsType[*anorak_service.DocSourceLiveError](err); ok {
		ctx.Data["DocsSearchLiveError"] = live.Error()
		ctx.HTML(http.StatusOK, tplDocsSearch)
		return
	}
	if errors.Is(err, anorak_service.ErrDocsSearchNotReady) {
		ctx.Data["DocsSearchNotReady"] = true
		ctx.HTML(http.StatusOK, tplDocsSearch)
		return
	}
	if per := anorak_service.DocsSearchPage; err == nil && len(res.Files) == 0 && (page-1)*per >= res.Total && res.Total > 0 {
		page = (res.Total + per - 1) / per // an old link past the last page shows the last page
		res, err = anorak_service.SearchDriveIn(ctx, docsDrive(ctx), reader, in, q, page)
	}
	if err != nil {
		ctx.ServerError("SearchDrive", err)
		return
	}
	found := make([]*anorak_model.Doc, 0, len(res.Files))
	for _, f := range res.Files {
		if f.Doc != nil {
			found = append(found, f.Doc)
		}
	}
	writers, err := docsWriters(ctx, found)
	if err != nil {
		ctx.ServerError("docsWriters", err)
		return
	}
	rows := make([]*DocsSearchRow, len(res.Files))
	for i, f := range res.Files {
		if f.Live != nil {
			rows[i] = &DocsSearchRow{DriveSearchFile: f, Link: docsSourceLiveLink(ctx, f.Source.ID, f.Live.Path)}
			continue
		}
		if f.Page != nil {
			rows[i] = &DocsSearchRow{DriveSearchFile: f, Link: docsSourcePageLink(ctx, f.Source.ID, f.Page.ID)}
			continue
		}
		rows[i] = &DocsSearchRow{
			DriveSearchFile: f, Link: docsLink(ctx, f.Doc.Path().String()), Folder: f.Doc.Folder,
			IsPDF: f.Doc.MediaType == "application/pdf", By: writers[f.Doc.ID],
		}
		if f.Task != nil {
			rows[i].Link = docsArtifactRow(ctx, f.Task.Index, f.Doc).Link
			rows[i].TaskLink = docsArtifactsLink(ctx) + "?task=" + strconv.FormatInt(f.Task.Index, 10)
		}
	}
	ctx.Data["DocsResults"] = rows
	ctx.Data["DocsResultsTotal"] = res.Total
	ctx.Data["DocsResultsAbout"] = res.About
	if in.Kind != "" && in.Kind != anorak_service.DriveInFiles { // the note is about Drive files
		ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(int64(res.Total)).PerPageLimit(anorak_service.DocsSearchPage).CurPage(page).Build()
		ctx.HTML(http.StatusOK, tplDocsSearch)
		return
	}

	unsearchable, n, err := anorak_service.ListDriveUnsearchable(ctx, docsDrive(ctx), docsUnsearchableMax)
	if err != nil {
		ctx.ServerError("ListDriveUnsearchable", err)
		return
	}
	if n <= docsUnsearchableMax {
		named := make([]*DocsUnsearchableRow, len(unsearchable))
		for i, u := range unsearchable {
			named[i] = &DocsUnsearchableRow{Name: u.Doc.Name, Link: docsLink(ctx, u.Doc.Path().String()), State: u.Text.State}
			switch {
			case i == 0:
			case i == len(unsearchable)-1:
				named[i].Sep = " " + ctx.Locale.TrString("repo.docs.search_and") + " "
			default:
				named[i].Sep = ", "
			}
		}
		ctx.Data["DocsUnsearchable"] = named
	}
	ctx.Data["DocsUnsearchableCount"] = n
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(int64(res.Total)).PerPageLimit(anorak_service.DocsSearchPage).CurPage(page).Build()
	ctx.HTML(http.StatusOK, tplDocsSearch)
}

// DocsSearchChip is a filter of the search: everything, Drive files, artifacts or one outside source.
type DocsSearchChip struct {
	Name, Link string
	Source     *anorak_model.DocSource
	On         bool
}

const docsSearchSourceChips = 4 // the rest go under More sources

// docsSearchFilter sets the filter chips when there is more than Drive files to pick from.
func docsSearchFilter(ctx *context.Context, reader anorak_service.DriveReader, in anorak_service.DriveIn, q string) bool {
	sources, err := anorak_service.DriveSources(ctx, docsDrive(ctx))
	if err != nil {
		ctx.ServerError("DriveSources", err)
		return false
	}
	ctx.Data["DocsIn"] = ctx.FormString("in")
	if len(sources) == 0 && !reader.Artifacts {
		return true
	}
	link := func(area string) string {
		v := url.Values{"q": {q}}
		if area != "" {
			v.Set("in", area)
		}
		return docsLink(ctx, "") + "/-/search?" + v.Encode()
	}
	chips := []*DocsSearchChip{
		{Name: ctx.Locale.TrString("repo.docs.search_in_all"), Link: link(""), On: in.Kind == ""},
		{Name: ctx.Locale.TrString("repo.docs.files"), Link: link(anorak_service.DriveInFiles), On: in.Kind == anorak_service.DriveInFiles},
	}
	if reader.Artifacts {
		chips = append(chips, &DocsSearchChip{Name: ctx.Locale.TrString("repo.docs.artifacts"), Link: link(anorak_service.DriveInArtifacts), On: in.Kind == anorak_service.DriveInArtifacts})
	}
	var more, live []*DocsSearchChip
	for i, s := range sources {
		chip := &DocsSearchChip{
			Name: s.Name, Source: s, Link: link(anorak_service.DriveInSource + "-" + strconv.FormatInt(s.ID, 10)),
			On: in.Kind == anorak_service.DriveInSource && in.SourceID == s.ID,
		}
		if s.IsLive() && in.Kind == "" {
			live = append(live, chip)
		}
		if i < docsSearchSourceChips {
			chips = append(chips, chip)
		} else {
			more = append(more, chip)
			if chip.On {
				ctx.Data["DocsSearchMoreOn"] = true
			}
		}
	}
	ctx.Data["DocsSearchChips"] = chips
	ctx.Data["DocsSearchMore"] = more
	ctx.Data["DocsSearchLive"] = live // searched live, so only by their own chip
	return true
}

func docsSourceLiveLink(ctx *context.Context, sourceID int64, p string) string {
	return docsLink(ctx, "") + "/-/sources/" + strconv.FormatInt(sourceID, 10) + "/live?" + url.Values{"path": {p}}.Encode()
}

func docsSourcePageLink(ctx *context.Context, sourceID, pageID int64) string {
	return docsLink(ctx, "") + "/-/sources/" + strconv.FormatInt(sourceID, 10) + "/" + strconv.FormatInt(pageID, 10)
}

// DocsSourcePage shows the text fetched of an outside source's page, for a source the Drive's search covers.
func DocsSourcePage(ctx *context.Context) {
	src, page, parts, err := anorak_service.GetDriveSourcePage(ctx, docsDrive(ctx), ctx.PathParamInt64("source"), ctx.PathParamInt64("page"))
	if errors.Is(err, anorak_service.ErrDocSourceNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetDriveSourcePage", err)
		return
	}
	title := page.Title
	if title == "" {
		title = page.Path
	}
	texts := make([]string, len(parts))
	for i, p := range parts {
		texts[i] = p.Text
	}
	docsSourceView(ctx, src, title, &docsSourceText{URL: page.URL, Title: page.Title, State: page.State, Reason: page.Error, Cut: page.Cut, Fetched: page.FetchedUnix}, texts)
}

// docsSourceText is the text of a source's page as the fetched-text page shows it: Fetched 0 for a library's page read
// live.
type docsSourceText struct {
	URL, Title, Reason string
	State              anorak_model.DocTextState
	Cut                bool
	Fetched            timeutil.TimeStamp
	Book               string
}

func docsSourceView(ctx *context.Context, src *anorak_model.DocSource, title string, t *docsSourceText, texts []string) {
	docsData(ctx, "")
	crumbs := []DocsCrumb{{Name: ctx.Locale.TrString("repo.docs"), Link: docsLink(ctx, "")}, {Name: ctx.Locale.TrString("repo.docs.sources.title")}, {Name: src.Name}}
	if docsPersonal(ctx) {
		crumbs[1].Link = setting.AppSubURL + "/user/settings/sources"
		crumbs[2].Link = crumbs[1].Link + "/" + strconv.FormatInt(src.ID, 10)
	}
	ctx.Data["Title"] = title
	ctx.Data["DocsCrumbs"] = append(crumbs, DocsCrumb{Name: title})
	ctx.Data["DocsSource"] = src
	ctx.Data["DocsSourcePage"] = t
	ctx.Data["DocsSourceTitle"] = title
	var paragraphs []string
	for _, text := range texts {
		for para := range strings.SplitSeq(text, "\n") {
			if para = strings.TrimSpace(para); para != "" && (len(paragraphs) > 0 || para != t.Title) { // the text starts with the title
				paragraphs = append(paragraphs, para)
			}
		}
	}
	ctx.Data["DocsSourceText"] = paragraphs
	ctx.Data["DocsMaxTextSize"] = setting.AnorakDocs.MaxTextSize
	ctx.HTML(http.StatusOK, tplDocsSourcePage)
}

// DocsSourceLivePage shows a library's page read live, for a library the Drive's search covers: nothing is kept.
func DocsSourceLivePage(ctx *context.Context) {
	t, err := anorak_service.ReadDriveLive(ctx, docsDrive(ctx), ctx.PathParamInt64("source"), ctx.FormString("path"))
	if errors.Is(err, util.ErrNotExist) {
		ctx.NotFound(nil)
		return
	}
	if live, ok := errors.AsType[*anorak_service.DocSourceLiveError](err); ok {
		ctx.Data["DocsSourceLiveError"] = live.Error()
		docsData(ctx, "")
		ctx.Data["DocsCrumbs"] = []DocsCrumb{{Name: ctx.Locale.TrString("repo.docs"), Link: docsLink(ctx, "")}, {Name: ctx.Locale.TrString("repo.docs.sources.title")}, {Name: live.Source}}
		ctx.HTML(http.StatusOK, tplDocsSourcePage)
		return
	} else if err != nil {
		ctx.ServerError("ReadDriveLive", err)
		return
	}
	title := t.Title
	if title == "" {
		title = t.Path
	}
	texts := make([]string, len(t.Parts))
	for i, p := range t.Parts {
		texts[i] = p.Text
	}
	docsSourceView(ctx, t.Source, title, &docsSourceText{URL: t.URL, Title: t.Title, State: t.State, Reason: t.Reason, Cut: t.Cut, Book: t.BookTitle}, texts)
}
