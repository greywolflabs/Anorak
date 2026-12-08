// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"
	"strconv"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/docs/source"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// Settings → AI → Sources: a person's outside sources of Drive
// search. Every page and action takes the signed-in person's own source IDs only.

const (
	tplSettingsSources     templates.TplName = "user/settings/sources"
	tplSettingsSource      templates.TplName = "user/settings/source"
	tplSettingsSourceEdit  templates.TplName = "user/settings/source_edit"
	tplSettingsSourceTest  templates.TplName = "user/settings/source_test"
	docSourcePagesPageSize                   = 50
	docSourceKindLogin                       = "website_login"
)

// DocSourceRow is a source as the list and its page show it.
type DocSourceRow struct {
	*anorak_model.DocSource
	Link        string
	Repos       int
	SoFar       int64 // pages the running fetch has reached
	KindName    string
	NextSoon    bool // due, or not fetched yet
	ChosenBooks int  // a library's chosen books
}

func docSourcesLink() string { return setting.AppSubURL + "/user/settings/sources" }

func docSourceLink(id int64) string { return docSourcesLink() + "/" + strconv.FormatInt(id, 10) }

// SourcesOn serves the Sources pages to whom may have outside sources, 404 otherwise.
func SourcesOn(ctx *context.Context) {
	if !anorak_service.DocSourcesOn(ctx.Doer) {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["PageIsSettingsSources"] = true
	ctx.Data["DocSourcesLink"] = docSourcesLink()
	ctx.Data["DocSourceMaxPages"] = setting.AnorakDocs.MaxSourcePages
	ctx.Data["DocSourceDefaultCap"] = min(anorak_service.DocSourcePageCap, setting.AnorakDocs.MaxSourcePages)
}

func docSourceRow(ctx *context.Context, s *anorak_model.DocSource) (*DocSourceRow, error) {
	row := &DocSourceRow{DocSource: s, Link: docSourceLink(s.ID), KindName: ctx.Locale.TrString("repo.docs.sources.kind_website")}
	switch {
	case s.IsLive():
		row.KindName = ctx.Locale.TrString("repo.docs.sources.kind_kiwix")
		row.ChosenBooks = len(anorak_service.DocSourceBookNames(s))
		if row.ChosenBooks == 0 {
			row.ChosenBooks = min(s.Pages, source.KiwixMaxBooks)
		}
	case s.IsGit():
		row.KindName = ctx.Locale.TrString("repo.docs.sources.kind_git")
	case s.HasLogin():
		row.KindName = ctx.Locale.TrString("repo.docs.sources.kind_website_login")
	}
	links, err := anorak_model.ListDocSourceReposBySource(ctx, s.ID)
	if err != nil {
		return nil, err
	}
	row.Repos = len(links)
	row.NextSoon = s.State == anorak_model.DocSourceNew || s.NextFetchUnix <= timeutil.TimeStampNow()
	if s.State == anorak_model.DocSourceFetching {
		if row.SoFar, err = anorak_model.CountDocSourcePagesInRun(ctx, s.ID, s.Run); err != nil {
			return nil, err
		}
	}
	return row, nil
}

// Sources lists the person's sources with the form that adds one.
func Sources(ctx *context.Context) {
	list, err := anorak_service.ListDocSources(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("ListDocSources", err)
		return
	}
	rows := make([]*DocSourceRow, len(list))
	for i, s := range list {
		if rows[i], err = docSourceRow(ctx, s); err != nil {
			ctx.ServerError("docSourceRow", err)
			return
		}
	}
	ctx.Data["Title"] = ctx.Tr("repo.docs.sources.title")
	ctx.Data["DocSources"] = rows
	ctx.Data["DocSourcesFull"] = len(list) >= setting.AnorakDocs.MaxSources
	ctx.Data["DocSourcesMax"] = setting.AnorakDocs.MaxSources
	ctx.HTML(http.StatusOK, tplSettingsSources)
}

// docSourceForm reads the form. The login fields left empty keep the saved login (saved), and the plain website kind
// removes one; a git repository's token goes with its remove box.
func docSourceForm(ctx *context.Context, saved *anorak_model.DocSource) anorak_service.DocSourceForm {
	form := anorak_service.DocSourceForm{
		Kind: source.KindWebsite, Name: ctx.FormString("name"), Address: ctx.FormString("address"), PageCap: ctx.FormInt("page_cap"), Refresh: ctx.FormString("refresh"),
	}
	if ctx.FormString("kind") == source.KindKiwix {
		form.Kind = source.KindKiwix
		return form
	}
	hasSaved := saved != nil && saved.HasLogin()
	if ctx.FormString("kind") == source.KindGit {
		form.Kind, form.Branch, form.Folder = source.KindGit, ctx.FormString("branch"), ctx.FormString("folder")
		switch token := ctx.FormTrim("token"); {
		case token != "":
			form.Login = &source.Login{Kind: source.LoginToken, Value: token}
		case hasSaved && ctx.FormBool("token_remove"):
			form.Login = &source.Login{}
		}
		return form
	}
	if ctx.FormString("kind") != docSourceKindLogin {
		if hasSaved {
			form.Login = &source.Login{}
		}
		return form
	}
	l := &source.Login{Kind: ctx.FormString("login_kind")}
	if l.Kind == source.LoginHeader {
		l.Header, l.Value = ctx.FormTrim("header"), ctx.FormString("value")
	} else {
		l.Kind, l.Username, l.Password = source.LoginBasic, ctx.FormTrim("username"), ctx.FormString("password")
	}
	if hasSaved && l.Kind == saved.LoginKind && l.Username == "" && l.Password == "" && l.Header == "" && l.Value == "" {
		return form
	}
	form.Login = l
	return form
}

// docSourceTest answers the form's Test button with its result, shown in the form.
func docSourceTest(ctx *context.Context, id int64, form anorak_service.DocSourceForm) {
	res, err := anorak_service.TestDocSource(ctx, ctx.Doer, id, form)
	switch {
	case errors.Is(err, util.ErrNotExist):
		ctx.JSONErrorNotFound()
		return
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.Data["DocSourceTestError"] = err.Error()
	case err != nil:
		ctx.JSONErrorAuto(err)
		return
	default:
		ctx.Data["DocSourceTest"] = res
	}
	ctx.HTML(http.StatusOK, tplSettingsSourceTest)
}

// SourcesPost adds a source, or with test only tests the form.
func SourcesPost(ctx *context.Context) {
	form := docSourceForm(ctx, nil)
	if ctx.FormBool("test") {
		docSourceTest(ctx, 0, form)
		return
	}
	s, err := anorak_service.CreateDocSource(ctx, ctx.Doer, form)
	if err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.added", s.Name))
	ctx.JSONRedirect(docSourceLink(s.ID))
}

func getDocSource(ctx *context.Context) *anorak_model.DocSource {
	s, err := anorak_service.GetDocSource(ctx, ctx.Doer, ctx.PathParamInt64("id"))
	if errors.Is(err, anorak_service.ErrDocSourceNotExist) {
		ctx.NotFound(nil)
		return nil
	} else if err != nil {
		ctx.ServerError("GetDocSource", err)
		return nil
	}
	return s
}

// Source shows one source: its status, links and pages.
func Source(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	row, err := docSourceRow(ctx, s)
	if err != nil {
		ctx.ServerError("docSourceRow", err)
		return
	}
	links, err := anorak_service.ListDocSourceLinks(ctx, ctx.Doer, s.ID)
	if err != nil {
		ctx.ServerError("ListDocSourceLinks", err)
		return
	}
	ctx.Data["Title"] = s.Name
	ctx.Data["DocSource"] = row
	ctx.Data["DocSourceLinks"] = links
	if s.IsLive() {
		books, chosen, err := anorak_service.DocSourceBooks(ctx, ctx.Doer, s.ID)
		if err != nil {
			ctx.ServerError("DocSourceBooks", err)
			return
		}
		row.ChosenBooks = chosen
		ctx.Data["DocSourceBooks"] = books
		ctx.Data["DocSourceBooksMax"] = source.KiwixMaxBooks
		ctx.HTML(http.StatusOK, tplSettingsSource)
		return
	}
	filter := ctx.FormTrim("q")
	page := max(ctx.FormInt("page"), 1)
	pages, n, err := anorak_service.ListDocSourcePages(ctx, ctx.Doer, s.ID, filter, page, docSourcePagesPageSize)
	if err != nil {
		ctx.ServerError("ListDocSourcePages", err)
		return
	}
	ctx.Data["DocSourcePages"] = pages
	ctx.Data["DocSourcePagesTotal"] = n
	ctx.Data["DocSourceFilter"] = filter
	ctx.Data["DocSourcePageBase"] = setting.AppSubURL + "/user/settings/drive/-/sources/" + strconv.FormatInt(s.ID, 10) + "/"
	ctx.Data["DocSourcePersonalDrive"] = anorak_service.PersonalDriveOn(ctx.Doer)
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(n).PerPageLimit(docSourcePagesPageSize).CurPage(page).Build()
	ctx.HTML(http.StatusOK, tplSettingsSource)
}

// SourceEdit shows the form that changes a source.
func SourceEdit(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	ctx.Data["Title"] = s.Name
	ctx.Data["DocSource"] = s
	ctx.HTML(http.StatusOK, tplSettingsSourceEdit)
}

// SourceEditPost saves a source's form, or with test only tests it, with the saved login when the form keeps it.
func SourceEditPost(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	form := docSourceForm(ctx, s)
	if ctx.FormBool("test") {
		docSourceTest(ctx, s.ID, form)
		return
	}
	if _, err := anorak_service.UpdateDocSource(ctx, ctx.Doer, s.ID, form); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.saved"))
	ctx.JSONRedirect(docSourceLink(s.ID))
}

// SourceBooksPost saves the books a library is searched in.
func SourceBooksPost(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	if err := ctx.Req.ParseForm(); err != nil { // FormStrings reads only a multipart body
		ctx.JSONError(err.Error())
		return
	}
	if err := anorak_service.SetDocSourceBooks(ctx, ctx.Doer, s.ID, ctx.Req.PostForm["book"]); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.books_saved"))
	ctx.JSONRedirect(docSourceLink(s.ID))
}

// SourceFetchPost fetches a source now.
func SourceFetchPost(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	if err := anorak_service.FetchDocSourceNow(ctx, ctx.Doer, s.ID); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.fetch_queued"))
	ctx.JSONRedirect(docSourceLink(s.ID))
}

// SourceDeletePost deletes a source with its pages and links.
func SourceDeletePost(ctx *context.Context) {
	s := getDocSource(ctx)
	if s == nil {
		return
	}
	if err := anorak_service.DeleteDocSource(ctx, ctx.Doer, s.ID); err != nil {
		ctx.JSONErrorAuto(err)
		return
	}
	ctx.Flash.Success(ctx.Tr("repo.docs.sources.deleted", s.Name))
	ctx.JSONRedirect(docSourcesLink())
}
