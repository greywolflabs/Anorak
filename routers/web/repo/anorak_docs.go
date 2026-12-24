// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"bytes"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/renderhelper"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	docs_text "gitea.dev/modules/anorak/docs/text"
	"gitea.dev/modules/httplib"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/markup"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/drivedav"
	"gitea.dev/services/context"

	"github.com/klauspost/compress/gzhttp"
)

// The Docs tab of docs/anorak/design.md ("Docs and artifacts"): a repo's docs, kept outside git, replacing the wiki
//. Reads need the code unit; writes CanWriteDocs, which the
// store checks again. The same pages serve a person's own Drive in their settings
//, always the signed-in person's.

const (
	tplDocsList    templates.TplName = "repo/docs/list"
	tplDocsView    templates.TplName = "repo/docs/view"
	tplDocsEdit    templates.TplName = "repo/docs/edit"
	tplDocsHistory templates.TplName = "repo/docs/history"
)

// DocsCrumb is one step of a Docs page's breadcrumb.
type DocsCrumb struct {
	Name, Link string
}

// DocsFolder is a folder row of a Docs list: its docs at any depth and the newest change in it.
type DocsFolder struct {
	Name, Path, Link string
	Files            int
	Updated          timeutil.TimeStamp
	By               *user_model.User
	added            int  // its files added on the share that nobody opened yet
	onShare          bool // Files counts only what Anorak has read there
}

// FilesKnown reports whether Files can be said: on a share, folders under it may have files nobody opened yet.
func (f *DocsFolder) FilesKnown() bool { return !f.onShare }

// AddedOnShare reports whether every file in the folder was added on the share and nobody opened one yet.
func (f *DocsFolder) AddedOnShare() bool { return f.Files > 0 && f.added == f.Files }

// ByShare reports whether the folder's newest change was made on the share, outside Anorak.
func (f *DocsFolder) ByShare() bool { return docsIsShareUser(f.By) }

// DocsFile is a doc row of a Docs list, or a Docs page's doc. Text is how reading its latest revision's text went.
type DocsFile struct {
	*anorak_model.Doc
	Link string
	By   *user_model.User
	Text *anorak_model.DocText
}

// ByShare reports whether the file's latest change was made on the share, outside Anorak.
func (f *DocsFile) ByShare() bool { return docsIsShareUser(f.By) }

// PersonalDriveAssignment serves the Drive's pages on the signed-in person's own Drive, 404 for whom may have none.
func PersonalDriveAssignment(ctx *context.Context) {
	if !anorak_service.PersonalDriveOn(ctx.Doer) {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["DrivePersonal"] = true
	ctx.Data["PageIsSettingsDrive"] = true
}

func docsPersonal(ctx *context.Context) bool {
	personal, _ := ctx.Data["DrivePersonal"].(bool)
	return personal
}

// docsDrive is the Drive the page works on: the repo's, or the signed-in person's own.
func docsDrive(ctx *context.Context) anorak_service.Drive {
	if docsPersonal(ctx) {
		return anorak_service.PersonalDrive(ctx.Doer)
	}
	return anorak_service.RepoDrive(ctx.Repo.Repository)
}

func docsBase(ctx *context.Context) string {
	if docsPersonal(ctx) {
		return setting.AppSubURL + "/user/settings/drive"
	}
	return ctx.Repo.RepoLink + "/drive"
}

func docsLink(ctx *context.Context, p string) string {
	if p == "" {
		return docsBase(ctx)
	}
	return docsBase(ctx) + "/" + util.PathEscapeSegments(p)
}

// docsRenderContext renders a doc kept in folder, its links resolving in its Drive.
func docsRenderContext(ctx *context.Context, folder string) *markup.RenderContext {
	if docsPersonal(ctx) {
		return renderhelper.NewRenderContextPersonalDocs(ctx, docsBase(ctx), folder)
	}
	return renderhelper.NewRenderContextRepoDocs(ctx, ctx.Repo.Repository, folder)
}

func docsCrumbs(ctx *context.Context, p string) []DocsCrumb {
	crumbs := []DocsCrumb{{Name: ctx.Locale.TrString("repo.docs"), Link: docsLink(ctx, "")}}
	if p == "" {
		return crumbs
	}
	segments := strings.Split(p, "/")
	for i, seg := range segments {
		crumbs = append(crumbs, DocsCrumb{Name: seg, Link: docsLink(ctx, strings.Join(segments[:i+1], "/"))})
	}
	return crumbs
}

func canWriteDocs(ctx *context.Context) bool {
	if docsPersonal(ctx) {
		return anorak_service.PersonalDriveOn(ctx.Doer)
	}
	return ctx.Doer != nil && anorak_service.CanWriteDocs(ctx.Repo.Permission, ctx.Repo.Repository)
}

func docsData(ctx *context.Context, p string) {
	personal := docsPersonal(ctx)
	ctx.Data["Title"] = ctx.Locale.TrString("repo.docs")
	ctx.Data["PageIsDocs"] = true
	ctx.Data["DocsPath"] = p
	ctx.Data["DocsCrumbs"] = docsCrumbs(ctx, p)
	ctx.Data["DocsLink"] = docsLink(ctx, "")
	ctx.Data["CanWriteDocs"] = canWriteDocs(ctx)
	ctx.Data["DocsArchived"] = !personal && ctx.Repo.Repository.IsArchived
	limits, err := anorak_service.GetDriveLimits(ctx, docsDrive(ctx), docs.KindDoc)
	if err != nil {
		log.Error("drive limits: %v", err)
	}
	ctx.Data["DocsMaxFileSize"] = limits.File
	ctx.Data["DocsMaxSize"] = limits.Space
	ctx.Data["DocsAllowedNames"] = docsAllowedNames()
	ctx.Data["DocsArtifactsShown"] = !personal && anorak_service.CanReadAgents(ctx, ctx.Repo.Permission)
	if n, err := anorak_model.CountBinDocs(ctx, docsDrive(ctx).Scope()); err == nil {
		ctx.Data["DocsBinCount"] = n
	} else {
		log.Error("CountBinDocs: %v", err) // the switch shows no count
	}
}

// Docs answers every GET on the Docs tab: a path is a doc, a folder or nothing, and a doc's query picks what of it.
func Docs(ctx *context.Context) {
	raw := ctx.PathParam("*")
	if raw == "" {
		docsList(ctx, docs.Path{})
		return
	}
	p, err := docs.NormalizePath(raw)
	if err != nil {
		ctx.NotFound(nil)
		return
	}
	doc, err := anorak_service.GetDriveFile(ctx, docsDrive(ctx), p.String())
	_, isShareErr := errors.AsType[*anorak_service.ShareError](err)
	switch {
	case errors.Is(err, anorak_service.ErrDocNotExist), isShareErr && doc == nil:
		docsList(ctx, p)
		return
	case isShareErr: // the row as it last was; opening its bytes says the share can't be reached
		ctx.Data["DocsShareError"] = err.Error()
	case err != nil:
		ctx.ServerError("GetDriveFile", err)
		return
	}
	q := ctx.Req.URL.Query()
	switch {
	case q.Has("raw"), q.Has("inline"):
		docsServe(ctx, doc, q.Has("raw"))
	case q.Has("edit"):
		docsEdit(ctx, doc)
	case q.Has("history"):
		docsHistory(ctx, doc)
	default:
		docsView(ctx, doc)
	}
}

// docsMountData gives signed-in readers the WebDAV addresses of this Drive and the whole mount, from ROOT_URL, not the request.
func docsMountData(ctx *context.Context) {
	if !setting.AnorakDocs.WebDAV || ctx.Doer == nil {
		return
	}
	drive := drivedav.MyDrive
	if !docsPersonal(ctx) {
		drive = ctx.Repo.Repository.OwnerName + "/" + ctx.Repo.Repository.Name
	}
	ctx.Data["DocsMountURL"] = setting.AppURL + "-/drive/"
	ctx.Data["DocsDriveMountURL"] = setting.AppURL + "-/drive/" + util.PathEscapeSegments(drive) + "/"
}

func docsList(ctx *context.Context, folder docs.Path) {
	folderPath := folder.String()
	docsData(ctx, folderPath)
	docsMountData(ctx)
	listed, err := anorak_service.ListDriveFolder(ctx, docsDrive(ctx), folderPath)
	_, shareDown := errors.AsType[*anorak_service.ShareError](err)
	if err != nil && !shareDown {
		ctx.ServerError("ListDriveFolder", err)
		return
	}
	storage := docsStorageData(ctx)
	ctx.Data["DocsOnShare"] = listed.Share
	ctx.Data["DocsCopying"] = storage != nil && storage.Copy != nil
	if shareDown {
		docsShareDown(ctx, storage, err)
		listed.Docs, listed.Folders = nil, nil // nothing to show while the share doesn't answer
	} else if listed.Share {
		ctx.Data["DocsShareReached"] = time.Now() // listed on the share just now
		if _, free, err := anorak_service.DriveShareFree(ctx, docsDrive(ctx)); err == nil && free >= 0 {
			ctx.Data["DocsShareFree"] = free
		}
	}
	list := listed.Docs
	writers, err := docsWriters(ctx, list)
	if err != nil {
		ctx.ServerError("docsWriters", err)
		return
	}
	revisionIDs := make([]int64, len(list))
	for i, d := range list {
		revisionIDs[i] = d.LatestRevisionID
	}
	texts, err := anorak_model.GetDocTextsByRevisionIDs(ctx, revisionIDs)
	if err != nil {
		ctx.ServerError("GetDocTextsByRevisionIDs", err)
		return
	}
	depth := util.Iif(folderPath == "", 0, strings.Count(folderPath, "/")+1)
	folders := map[string]*DocsFolder{}
	for _, p := range listed.Folders { // the share's, empty ones too
		name := path.Base(p)
		f := &DocsFolder{Name: name, Path: path.Join(folderPath, name), onShare: true}
		f.Link = docsLink(ctx, f.Path)
		folders[strings.ToLower(name)] = f
	}
	var files []*DocsFile
	for _, d := range list {
		segments := strings.Split(d.Path().String(), "/")[depth:]
		if len(segments) == 1 {
			files = append(files, &DocsFile{Doc: d, Link: docsLink(ctx, d.Path().String()), By: writers[d.ID], Text: texts[d.LatestRevisionID]})
			continue
		}
		key := strings.ToLower(segments[0])
		f := folders[key]
		if f == nil {
			f = &DocsFolder{Name: segments[0], Path: path.Join(folderPath, segments[0]), onShare: listed.Share}
			f.Link = docsLink(ctx, f.Path)
			folders[key] = f
		}
		f.Files++
		if d.Outside == anorak_model.DocOutsideAdded {
			f.added++
		}
		if d.UpdatedUnix >= f.Updated {
			f.Updated, f.By = d.UpdatedUnix, writers[d.ID]
		}
	}
	folderRows := make([]*DocsFolder, 0, len(folders))
	for _, f := range folders {
		folderRows = append(folderRows, f)
	}
	slices.SortFunc(folderRows, func(a, b *DocsFolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	slices.SortFunc(files, func(a, b *DocsFile) int { return strings.Compare(a.LowerPath, b.LowerPath) })
	ctx.Data["DocsFolders"] = folderRows
	ctx.Data["DocsFiles"] = files
	ctx.Data["DocsFolderName"] = folder.Name
	ctx.Data["DocsParentLink"] = docsLink(ctx, folder.Folder)
	ctx.Data["DocsFolderFiles"] = len(list)
	if !docsUsedData(ctx) {
		return
	}
	docsJustDeleted(ctx)
	status := http.StatusOK
	if folderPath != "" && len(list) == 0 && !listed.Listed && !shareDown {
		status = http.StatusNotFound // nothing here yet: the page still offers writers to fill the path
		ctx.Data["DocsNothing"] = true
		ctx.Data["DocsNewName"] = util.Iif(path.Ext(folder.Name) != "", folderPath, "")
	}
	ctx.HTML(status, tplDocsList)
}

// docsWriters maps each doc to whoever wrote its latest revision.
func docsWriters(ctx *context.Context, list []*anorak_model.Doc) (map[int64]*user_model.User, error) {
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.LatestRevisionID
	}
	revisions, err := anorak_model.GetDocRevisionsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	doerIDs := make([]int64, 0, len(revisions))
	for _, r := range revisions {
		doerIDs = append(doerIDs, r.DoerID)
	}
	users, err := user_model.GetUsersMapByIDs(ctx, doerIDs)
	if err != nil {
		return nil, err
	}
	writers := make(map[int64]*user_model.User, len(list))
	for _, d := range list {
		writers[d.ID] = user_model.NewGhostUser()
		if r := revisions[d.LatestRevisionID]; r != nil && users[r.DoerID] != nil {
			writers[d.ID] = users[r.DoerID]
		} else if r != nil && r.DoerID == 0 && !r.Stored() {
			writers[d.ID] = docsShareUser(ctx)
		}
	}
	return writers, nil
}

func docsIsShareUser(u *user_model.User) bool {
	return u != nil && u.ID == user_model.GhostUserID && !strings.EqualFold(u.LowerName, user_model.GhostUserName)
}

// docsShareUser stands for whoever changed a file on its Drive's share, outside Anorak: "on the share".
func docsShareUser(ctx *context.Context) *user_model.User {
	u := user_model.NewGhostUser()
	u.Name = ctx.Locale.TrString("repo.docs.on_share")
	u.LowerName = strings.ToLower(u.Name)
	return u
}

// docsFolderOf is the folder of a doc path, "" at the top.
func docsFolderOf(p string) string {
	if folder, _, ok := strings.CutLast(p, "/"); ok {
		return folder
	}
	return ""
}

func docsUser(ctx *context.Context, id int64) *user_model.User {
	u, err := user_model.GetUserByID(ctx, id)
	if err != nil {
		return user_model.NewGhostUser()
	}
	return u
}

func isTextDoc(mediaType string) bool {
	return mediaType == "text/markdown" || mediaType == "text/plain"
}

// docsRevision is the revision a doc's page shows: ?rev= when it names a kept one, else the latest.
func docsRevision(ctx *context.Context, doc *anorak_model.Doc) *anorak_model.DocRevision {
	id := ctx.FormInt64("rev")
	if id == 0 {
		id = doc.LatestRevisionID
	}
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, id)
	if err != nil {
		ctx.ServerError("GetDocRevision", err)
		return nil
	} else if rev == nil {
		ctx.NotFound(nil)
		return nil
	}
	return rev
}

// docsDisplay is how a file of this kind and media type shows, the one rule for its page and its raw route: "" for a
// file that only downloads. People's HTML and SVG never show; an artifact's do, in their sandbox.
func docsDisplay(kind docs.Kind, mediaType string) string {
	switch mediaType {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return "image"
	case "application/pdf":
		return "pdf"
	case "text/markdown":
		return "markdown"
	case "text/plain":
		return "text"
	case "audio/mpeg", "audio/aac", "audio/mp4", "audio/ogg", "audio/flac", "audio/wave":
		return "audio"
	case "video/mp4", "video/webm", "video/ogg", "video/quicktime":
		return "video"
	case "text/html":
		return util.Iif(kind == docs.KindArtifact, "page", "")
	case typesniffer.MimeTypeImageSvg:
		return util.Iif(kind == docs.KindArtifact, "svg", "")
	}
	return ""
}

// docsDownloadCSP is sent with every download, so nothing in it runs even if a browser opened it.
const docsDownloadCSP = "sandbox; default-src 'none'"

// docsServe sends a revision's content with a type chosen here, never from the file name or a configured MIME map,
// so a doc is never served as a page: what docsDisplay shows as itself (text as plain text), anything else to download.
func docsServe(ctx *context.Context, doc *anorak_model.Doc, download bool) {
	rev := docsRevision(ctx, doc)
	if rev == nil {
		return
	}
	display := docsDisplay(doc.Kind, rev.MediaType)
	contentType, inline, csp := rev.MediaType, !download, ""
	switch {
	case display == "markdown", display == "text":
		contentType = "text/plain; charset=utf-8"
	case inline && display == "page": // a task's page, in its sandbox
		contentType, csp = "text/html; charset=utf-8", artifactPageCSP
	case inline && display == "svg":
		csp = artifactSVGCSP
	case display == "", display == "page", display == "svg":
		contentType, inline = typesniffer.MimeTypeApplicationOctetStream, false
	case inline && rev.MediaType == "video/quicktime":
		contentType = "video/mp4" // the same ISO media format; Firefox refuses to play video/quicktime
	}
	_, obj, err := anorak_service.OpenDocRevision(ctx, doc, rev.ID)
	if err != nil {
		docsContentError(ctx, err)
		return
	}
	defer obj.Close()
	modified := rev.CreatedUnix.AsTime()
	httplib.ServeSetHeaders(ctx.Resp, httplib.ServeHeaderOptions{
		ContentType:        contentType,
		Filename:           doc.Name,
		ContentDisposition: util.Iif(inline, httplib.ContentDispositionInline, httplib.ContentDispositionAttachment),
		LastModified:       modified,
	})
	h := ctx.Resp.Header()
	h.Set("Cache-Control", "private, no-cache") // a doc's path keeps its link across revisions
	switch {
	case csp != "":
		SetArtifactSandbox(h, csp == artifactPageCSP)
	case !inline:
		h.Set("Content-Security-Policy", docsDownloadCSP)
		h.Set("Referrer-Policy", "no-referrer")
	case display == "audio", display == "video":
		h.Set(gzhttp.HeaderNoCompression, "1") // seeking asks for byte ranges of the file as stored
	}
	http.ServeContent(ctx.Resp, ctx.Req, "", modified, obj)
}

// docsReadText reads a text revision for the page, up to [ui] MAX_DISPLAY_FILE_SIZE; false when it is larger.
func docsReadText(ctx *context.Context, doc *anorak_model.Doc, rev *anorak_model.DocRevision) ([]byte, bool) {
	if rev.Size > setting.UI.MaxDisplayFileSize {
		return nil, false
	}
	b, err := anorak_service.ReadDocRevision(ctx, doc, rev.ID, setting.UI.MaxDisplayFileSize)
	if err != nil {
		docsContentError(ctx, err)
		return nil, false
	}
	return b, true
}

// docsContentError answers a file's bytes that can't be read: a share that can't be reached, a share version Anorak
// didn't keep, or a file changing on the share right now.
func docsContentError(ctx *context.Context, err error) {
	_, isShareErr := errors.AsType[*anorak_service.ShareError](err)
	switch {
	case isShareErr:
		ctx.HTTPError(http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, anorak_service.ErrDocNoContent), errors.Is(err, anorak_service.ErrDocNotExist):
		ctx.NotFound(err)
	case errors.Is(err, anorak_service.ErrDocShareChanged):
		ctx.HTTPError(http.StatusConflict, err.Error())
	default:
		ctx.ServerError("OpenDocRevision", err)
	}
}

func docsFileData(ctx *context.Context, doc *anorak_model.Doc) bool {
	docsData(ctx, doc.Path().String())
	writers, err := docsWriters(ctx, []*anorak_model.Doc{doc})
	if err != nil {
		ctx.ServerError("docsWriters", err)
		return false
	}
	ctx.Data["Title"] = doc.Name
	ctx.Data["DocsFile"] = &DocsFile{Doc: doc, Link: docsLink(ctx, doc.Path().String()), By: writers[doc.ID]}
	ctx.Data["DocsIsText"] = isTextDoc(doc.MediaType)
	ctx.Data["DocsTypeName"] = docsTypeName(docsTypeNames, doc.MediaType)
	return true
}

func docsView(ctx *context.Context, doc *anorak_model.Doc) {
	if !docsFileData(ctx, doc) {
		return
	}
	rev := docsRevision(ctx, doc)
	if rev == nil {
		return
	}
	ctx.Data["DocsRevision"] = rev
	if rev.ID != doc.LatestRevisionID {
		ctx.Data["DocsRevisionBy"] = docsUser(ctx, rev.DoerID)
	} else if docs_text.Has(rev.MediaType) { // search notes are about the latest revision only
		t, err := anorak_model.GetDocText(ctx, rev.ID)
		if err != nil {
			ctx.ServerError("GetDocText", err)
			return
		}
		ctx.Data["DocsTextState"] = t
		ctx.Data["DocsTextReading"] = t == nil
		ctx.Data["DocsMaxTextSize"] = setting.AnorakDocs.MaxTextSize
	}
	ctx.Data["DocsRawLink"] = docsLink(ctx, doc.Path().String()) + util.Iif(rev.ID != doc.LatestRevisionID, "?rev="+strconv.FormatInt(rev.ID, 10)+"&", "?")
	switch docsDisplay(doc.Kind, rev.MediaType) {
	case "markdown":
		text, ok := docsReadText(ctx, doc, rev)
		if ctx.Written() {
			return
		} else if ok {
			var buf bytes.Buffer
			if err := markdown.Render(docsRenderContext(ctx, doc.Folder), bytes.NewReader(text), &buf); err != nil {
				log.Error("render doc %d: %v", doc.ID, err)
				ctx.Data["DocsTooLarge"] = true
			} else {
				ctx.Data["DocsMarkdown"] = template.HTML(buf.String())
			}
		} else {
			ctx.Data["DocsTooLarge"] = true
		}
	case "text":
		text, ok := docsReadText(ctx, doc, rev)
		if ctx.Written() {
			return
		}
		ctx.Data["DocsText"] = string(text)
		ctx.Data["DocsTooLarge"] = !ok
	case "pdf":
		ctx.Data["DocsPDF"] = true
	case "image":
		ctx.Data["DocsImage"] = true
	case "audio":
		ctx.Data["DocsAudio"] = true
	case "video":
		ctx.Data["DocsVideo"] = true
	default:
		ctx.Data["DocsDownloadOnly"] = true
	}
	ctx.HTML(http.StatusOK, tplDocsView)
}

// docsEditorContext sets the editor up for the doc at p: Markdown previews with its links, plain text doesn't.
func docsEditorContext(ctx *context.Context, p string, isMarkdown bool) *templates.MarkdownEditorContext {
	c := &templates.MarkdownEditorContext{
		PreviewMode:    util.Iif(isMarkdown, "docs", "none"),
		PreviewContext: p,
		PreviewLink:    docsBase(ctx) + "/-/preview",
	}
	if !docsPersonal(ctx) { // nobody else reads a person's own Drive, so nobody to mention
		c.MentionsLink = ctx.Repo.RepoLink + "/-/mentions-in-repo"
	}
	return c
}

func docsEdit(ctx *context.Context, doc *anorak_model.Doc) {
	if !canWriteDocs(ctx) || !isTextDoc(doc.MediaType) {
		ctx.NotFound(nil)
		return
	}
	if !docsFileData(ctx, doc) {
		return
	}
	rev, err := anorak_model.GetDocRevision(ctx, doc.ID, doc.LatestRevisionID)
	if err != nil {
		ctx.ServerError("GetDocRevision", err)
		return
	} else if rev == nil {
		ctx.NotFound(nil)
		return
	}
	text, ok := docsReadText(ctx, doc, rev)
	if ctx.Written() {
		return
	} else if !ok {
		ctx.NotFound(nil)
		return
	}
	ctx.Data["DocsContent"] = string(text)
	ctx.Data["DocsBase"] = rev.ID
	ctx.Data["DocsBaseNumber"] = rev.Number
	ctx.Data["DocsEditor"] = docsEditorContext(ctx, doc.Path().String(), doc.MediaType == "text/markdown")
	ctx.HTML(http.StatusOK, tplDocsEdit)
}

// DocsNew is the editor for a new Markdown doc, in the folder ?folder= names or at the path ?path= names.
func DocsNew(ctx *context.Context) {
	if !canWriteDocs(ctx) {
		ctx.NotFound(nil)
		return
	}
	p := strings.Trim(ctx.FormString("path"), "/")
	if p == "" {
		if folder := strings.Trim(ctx.FormString("folder"), "/"); folder != "" {
			p = folder + "/"
		}
	}
	docsData(ctx, strings.TrimSuffix(p, "/"))
	ctx.Data["Title"] = ctx.Locale.TrString("repo.docs.new_doc")
	ctx.Data["DocsNewPath"] = p
	ctx.Data["DocsEditor"] = docsEditorContext(ctx, p, true)
	ctx.HTML(http.StatusOK, tplDocsEdit)
}

// docsKeptNote is the line under a doc's history that says what this server keeps of it, and which revisions it no
// longer has.
func docsKeptNote(ctx *context.Context, doc *anorak_model.Doc, revisions []*anorak_model.DocRevision) template.HTML {
	if !anorak_service.DocKeepsHistory(doc.Kind, doc.MediaType) {
		if len(revisions) > 1 {
			return ctx.Locale.Tr("repo.docs.history_dropping")
		}
		return ctx.Locale.Tr("repo.docs.history_latest_only")
	}
	local := setting.AnorakDocs.Storage.Type == setting.LocalStorageType     // where only text revisions stay
	textKey := util.Iif(doc.Kind == docs.KindArtifact, "_artifact", "_text") // artifacts' pages keep theirs too
	var note template.HTML
	if limit := setting.AnorakDocs.MaxRevisions; limit == 0 {
		note = ctx.Locale.Tr(util.Iif(local, "repo.docs.history_all"+textKey, "repo.docs.history_all"))
	} else {
		note = ctx.Locale.Tr(util.Iif(local, "repo.docs.history_last_n"+textKey, "repo.docs.history_last_n"), limit)
	}
	newest, oldest := revisions[0].Number, revisions[len(revisions)-1].Number
	switch {
	case len(revisions) != newest-oldest+1:
		note += " " + ctx.Locale.Tr("repo.docs.history_gaps")
	case oldest > 1:
		note += " " + ctx.Locale.TrN(oldest-1, "repo.docs.history_gone_1", "repo.docs.history_gone_n", oldest-1)
	}
	if doc.Kind == docs.KindArtifact {
		return note
	}
	return note + " " + ctx.Locale.Tr("repo.docs.history_restore_hint")
}

// DocsRevisionRow is a row of a doc's history.
type DocsRevisionRow struct {
	*anorak_model.DocRevision
	By      *user_model.User
	OnShare bool // the share's version at the time, with no bytes kept
}

// ChangedOnShare reports whether the revision is a change found on the share, not one made through Anorak.
func (r DocsRevisionRow) ChangedOnShare() bool { return r.OnShare && r.DoerID == 0 }

func docsRevisionRows(ctx *context.Context, revisions []*anorak_model.DocRevision) ([]DocsRevisionRow, error) {
	ids := make([]int64, len(revisions))
	for i, r := range revisions {
		ids[i] = r.DoerID
	}
	users, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	rows := make([]DocsRevisionRow, len(revisions))
	for i, r := range revisions {
		rows[i] = DocsRevisionRow{DocRevision: r, By: users[r.DoerID], OnShare: !r.Stored()}
		switch {
		case rows[i].By == nil && rows[i].OnShare && r.DoerID == 0:
			rows[i].By = docsShareUser(ctx)
		case rows[i].By == nil:
			rows[i].By = user_model.NewGhostUser()
		}
	}
	return rows, nil
}

func docsHistory(ctx *context.Context, doc *anorak_model.Doc) {
	if !docsFileData(ctx, doc) {
		return
	}
	revisions, err := anorak_service.ListDocRevisions(ctx, doc)
	if err != nil {
		ctx.ServerError("ListDocRevisions", err)
		return
	} else if len(revisions) == 0 {
		ctx.NotFound(nil)
		return
	}
	rows, err := docsRevisionRows(ctx, revisions)
	if err != nil {
		ctx.ServerError("docsRevisionRows", err)
		return
	}
	ctx.Data["DocsCrumbSuffix"] = ctx.Locale.TrString("repo.docs.history")
	ctx.Data["DocsRevisions"] = rows
	ctx.Data["DocsKeptNote"] = docsKeptNote(ctx, doc, revisions)
	ctx.HTML(http.StatusOK, tplDocsHistory)
}

// docsErrorMessage is what a refused write tells the person, false for an error that isn't theirs to fix.
func docsErrorMessage(ctx *context.Context, err error) (string, bool) {
	if _, ok := errors.AsType[*anorak_service.ShareError](err); ok {
		return err.Error(), true // the reader's text, never the share's own
	} else if full, ok := errors.AsType[*anorak_service.ShareFullError](err); ok {
		if full.Free < 0 {
			return ctx.Locale.TrString("repo.docs.error_share_full"), true
		}
		return ctx.Locale.TrString("repo.docs.error_share_free", util.FormatByteSize(full.Free)), true
	}
	switch {
	case errors.Is(err, anorak_service.ErrDocShareConflict):
		return ctx.Locale.TrString("repo.docs.error_changed_on_share"), true
	case errors.Is(err, anorak_service.ErrDocShareNameTaken):
		return ctx.Locale.TrString("repo.docs.error_share_name_taken"), true
	case errors.Is(err, anorak_service.ErrDocShareChanged):
		return ctx.Locale.TrString("repo.docs.error_share_changing"), true
	case errors.Is(err, anorak_service.ErrDriveShareCopyingBack):
		return ctx.Locale.TrString("repo.docs.error_share_copying_back"), true
	case errors.Is(err, anorak_service.ErrDriveShareCopying):
		return ctx.Locale.TrString("repo.docs.error_share_copying"), true
	case errors.Is(err, anorak_service.ErrDriveStorageChanged):
		return ctx.Locale.TrString("repo.docs.error_storage_changed"), true
	case errors.Is(err, docs.ErrType):
		return ctx.Locale.TrString("repo.docs.error_type", docsAllowedNames()), true
	case errors.Is(err, anorak_service.ErrDocTooLarge), errors.Is(err, anorak_service.ErrDocQuota):
		var limit *anorak_service.DriveLimitError
		if !errors.As(err, &limit) {
			return err.Error(), true
		}
		return ctx.Locale.TrString(util.Iif(errors.Is(err, anorak_service.ErrDocQuota), "repo.docs.error_quota", "repo.docs.error_too_large"), util.FormatByteSize(limit.Limit)), true
	case errors.Is(err, docs.ErrPath):
		return ctx.Locale.TrString("repo.docs.error_path", err.Error()), true
	case errors.Is(err, anorak_service.ErrDocFolderClash):
		return ctx.Locale.TrString("repo.docs.error_folder_clash"), true
	case errors.Is(err, anorak_service.ErrDocExists):
		return ctx.Locale.TrString("repo.docs.error_exists"), true
	case errors.Is(err, anorak_service.ErrDocConflict):
		return ctx.Locale.TrString("repo.docs.error_changed"), true
	case errors.Is(err, anorak_service.ErrDocRepoArchived):
		return ctx.Locale.TrString("repo.docs.error_archived"), true
	case errors.Is(err, anorak_service.ErrDocNotExist):
		return ctx.Locale.TrString("repo.docs.error_gone"), true
	case errors.Is(err, anorak_service.ErrDocPermission):
		return ctx.Locale.TrString("repo.docs.error_permission"), true
	}
	return "", false
}

var docsTypeNames = map[string]string{
	"application/pdf": "PDF", "text/markdown": "Markdown", "text/plain": "text",
	"image/png": "PNG", "image/jpeg": "JPEG", "image/gif": "GIF", "image/webp": "WebP",
}

// driveTypeNames name the other types the Drive recognises, for docs and artifacts alike.
var driveTypeNames = map[string]string{
	docs.TypeWord: "Word document", docs.TypeExcel: "Excel spreadsheet", docs.TypePowerPoint: "PowerPoint presentation",
	"application/msword": "Word 97-2003 document", "application/vnd.ms-excel": "Excel 97-2003 spreadsheet",
	"application/vnd.ms-powerpoint":           "PowerPoint 97-2003 presentation",
	"application/vnd.oasis.opendocument.text": "OpenDocument text", "application/vnd.oasis.opendocument.spreadsheet": "OpenDocument spreadsheet",
	"application/vnd.oasis.opendocument.presentation": "OpenDocument presentation",
	"audio/mpeg": "MP3 audio", "audio/aac": "AAC audio", "audio/mp4": "M4A audio", "audio/ogg": "Ogg audio", "audio/flac": "FLAC audio",
	"audio/wave": "WAV audio", "video/mp4": "MP4 video", "video/webm": "WebM video", "video/ogg": "Ogg video",
	"video/quicktime": "QuickTime video",
	"application/zip": "ZIP archive", "application/x-gzip": "gzip archive", "application/x-tar": "tar archive",
	"application/x-7z-compressed": "7z archive", "application/x-xz": "xz archive", "application/x-bzip2": "bzip2 archive",
	"application/zstd": "Zstandard archive", "application/x-rar-compressed": "RAR archive",
	"text/html": "Web page", typesniffer.MimeTypeImageSvg: "SVG image", typesniffer.MimeTypeApplicationOctetStream: "File",
}

// docsTypeName names a media type from names, else from the Drive's other names, else gives it as it is.
func docsTypeName(names map[string]string, mediaType string) string {
	return util.IfZero(names[mediaType], util.IfZero(driveTypeNames[mediaType], mediaType))
}

// docsAllowedNames names the allowed types as people know them.
func docsAllowedNames() string {
	list := make([]string, 0, len(setting.AnorakDocs.AllowedTypes))
	for _, t := range setting.AnorakDocs.AllowedTypes {
		list = append(list, docsTypeName(docsTypeNames, t))
	}
	return strings.Join(list, ", ")
}

func docsJSONError(ctx *context.Context, err error) {
	if msg, ok := docsErrorMessage(ctx, err); ok {
		ctx.JSONError(msg)
		return
	}
	ctx.JSONErrorAuto(err)
}

// DocsWriter lets only people who may write the Drive's docs past.
func DocsWriter(ctx *context.Context) {
	if !canWriteDocs(ctx) {
		ctx.NotFound(nil)
	}
}

// docsFormDoc is the doc a write names by ?id=: one of this Drive's docs, never an artifact.
func docsFormDoc(ctx *context.Context) *anorak_model.Doc {
	doc, err := anorak_service.GetDoc(ctx, docsDrive(ctx), ctx.FormInt64("id"))
	if errors.Is(err, anorak_service.ErrDocNotExist) || (err == nil && doc.Kind != docs.KindDoc) {
		ctx.JSONErrorNotFound()
		return nil
	} else if err != nil {
		ctx.ServerError("GetDoc", err)
		return nil
	}
	return doc
}

func docsWriter(ctx *context.Context) anorak_service.DocWriter {
	return anorak_service.DocWriter{Doer: ctx.Doer}
}

// docsExisting describes the doc an upload found at its path, for the Replace offer.
func docsExisting(ctx *context.Context, p string) map[string]any {
	doc, err := anorak_service.GetDocByPath(ctx, docsDrive(ctx), docs.KindDoc, 0, p)
	if err != nil {
		return nil
	}
	writers, err := docsWriters(ctx, []*anorak_model.Doc{doc})
	if err != nil {
		return nil
	}
	return map[string]any{
		"base": doc.LatestRevisionID,
		"html": ctx.Locale.Tr("repo.docs.upload_exists", doc.Revisions, writers[doc.ID].GetDisplayName(), templates.TimeSince(doc.UpdatedUnix)),
	}
}

// DocsUpload stores one uploaded file in a folder: a new doc, or with replace_base a new revision of the doc there.
func DocsUpload(ctx *context.Context) {
	file, header, err := ctx.Req.FormFile("file")
	if err != nil {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.error_no_file"))
		return
	}
	defer file.Close()
	p := strings.Trim(ctx.FormString("folder"), "/")
	p = strings.TrimPrefix(p+"/"+header.Filename, "/")
	base := ctx.FormInt64("replace_base")
	doc, _, err := anorak_service.PutDoc(ctx, docsDrive(ctx), docsWriter(ctx), anorak_service.PutDocOptions{
		Path: p, Content: file, Size: header.Size, CreateOnly: base == 0, BaseRevisionID: base,
	})
	if errors.Is(err, anorak_service.ErrDocExists) || errors.Is(err, anorak_service.ErrDocConflict) {
		if existing := docsExisting(ctx, p); existing != nil {
			msg, _ := docsErrorMessage(ctx, err)
			ctx.JSON(http.StatusConflict, map[string]any{"errorMessage": msg, "exists": existing})
			return
		}
	}
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, map[string]any{"path": doc.Path().String(), "link": docsLink(ctx, doc.Path().String())})
}

// DocsSave saves the editor: a new doc, or a new revision of the doc it was opened on. A doc someone else saved since
// brings the editor back with the person's text and a warning, unless they chose to save theirs anyway.
func DocsSave(ctx *context.Context) {
	content := strings.ReplaceAll(ctx.FormString("content"), "\r\n", "\n")
	base := ctx.FormInt64("base_revision")
	if force := ctx.FormInt64("force_base"); force != 0 {
		base = force
	}
	var p string
	var docID int64
	if base == 0 {
		p = strings.Trim(ctx.FormString("path"), "/")
		if path.Ext(p) == "" {
			p += ".md"
		}
	} else {
		doc, err := anorak_service.GetDoc(ctx, docsDrive(ctx), ctx.FormInt64("id"))
		switch {
		case errors.Is(err, anorak_service.ErrDocNotExist) || (err == nil && doc.Kind != docs.KindDoc):
			docsRecoverEditor(ctx, content)
			return
		case err != nil:
			ctx.ServerError("GetDoc", err)
			return
		}
		p, docID = doc.Path().String(), doc.ID
	}
	doc, _, err := anorak_service.PutDoc(ctx, docsDrive(ctx), docsWriter(ctx), anorak_service.PutDocOptions{
		Path: p, Content: strings.NewReader(content), Size: int64(len(content)), CreateOnly: base == 0, BaseRevisionID: base, DocID: docID,
	})
	if docID != 0 && errors.Is(err, anorak_service.ErrDocNotExist) {
		docsRecoverEditor(ctx, content)
		return
	}
	if err == nil {
		ctx.Redirect(docsLink(ctx, doc.Path().String()))
		return
	}
	msg, ok := docsErrorMessage(ctx, err)
	if !ok {
		ctx.ServerError("PutDoc", err)
		return
	}
	if base == 0 {
		docsData(ctx, docsFolderOf(p))
		ctx.Data["Title"] = ctx.Locale.TrString("repo.docs.new_doc")
		ctx.Data["DocsNewPath"] = p
		ctx.Data["DocsEditor"] = docsEditorContext(ctx, p, true)
		if errors.Is(err, anorak_service.ErrDocExists) {
			ctx.Data["DocsExistingLink"] = docsLink(ctx, p)
		}
	} else {
		current, getErr := anorak_service.GetDoc(ctx, docsDrive(ctx), docID)
		if getErr != nil {
			docsRecoverEditor(ctx, content) // gone since: the text still mustn't be lost
			return
		} else if !docsFileData(ctx, current) {
			return
		}
		ctx.Data["DocsBase"] = ctx.FormInt64("base_revision")
		p = current.Path().String()
		ctx.Data["DocsEditor"] = docsEditorContext(ctx, p, current.MediaType == "text/markdown")
		if errors.Is(err, anorak_service.ErrDocConflict) {
			latest, _ := anorak_model.GetDocRevision(ctx, current.ID, current.LatestRevisionID)
			if latest != nil {
				ctx.Data["DocsTheirs"] = latest
				ctx.Data["DocsTheirsBy"] = docsUser(ctx, latest.DoerID)
				ctx.Data["DocsTheirsLink"] = docsLink(ctx, p) + "?rev=" + strconv.FormatInt(latest.ID, 10)
				if baseRev, _ := anorak_model.GetDocRevision(ctx, current.ID, ctx.FormInt64("base_revision")); baseRev != nil {
					ctx.Data["DocsBaseNumber"] = baseRev.Number
				}
				msg = ""
			}
		}
	}
	ctx.Data["DocsContent"] = content
	if msg != "" {
		ctx.Flash.ErrorMsg = msg
		ctx.Data["Flash"] = ctx.Flash
	}
	ctx.HTML(http.StatusOK, tplDocsEdit)
}

// docsRecoverEditor brings back the editor of a doc deleted while it was open, as a new doc's at its path, with the
// person's text.
func docsRecoverEditor(ctx *context.Context, content string) {
	p := strings.Trim(ctx.FormString("doc_path"), "/")
	docsData(ctx, docsFolderOf(p))
	ctx.Data["Title"] = ctx.Locale.TrString("repo.docs.new_doc")
	ctx.Data["DocsNewPath"] = p
	ctx.Data["DocsEditor"] = docsEditorContext(ctx, p, true)
	ctx.Data["DocsContent"] = content
	ctx.Flash.ErrorMsg = ctx.Locale.TrString("repo.docs.error_deleted_recover")
	ctx.Data["Flash"] = ctx.Flash
	ctx.HTML(http.StatusOK, tplDocsEdit)
}

// DocsPreview renders the editor's Markdown as the doc at ?context= will be, links and all.
func DocsPreview(ctx *context.Context) {
	folder := ""
	if p, err := docs.NormalizePath(ctx.FormString("context")); err == nil {
		folder = p.Folder
	}
	ctx.SetHeaderContentSecurityPolicyGeneral()
	if err := markdown.Render(docsRenderContext(ctx, folder), strings.NewReader(ctx.FormString("text")), ctx.Resp); err != nil {
		log.Error("DocsPreview: %v", err)
		ctx.HTTPError(http.StatusInternalServerError, "failed to render")
	}
}

// DocsMove renames or moves a doc to ?path=.
func DocsMove(ctx *context.Context) {
	doc := docsFormDoc(ctx)
	if doc == nil {
		return
	}
	moved, err := anorak_service.MoveDoc(ctx, docsDrive(ctx), docsWriter(ctx), doc.ID, ctx.FormString("path"))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.JSONRedirect(docsLink(ctx, moved.Path().String()))
}

// DocsDelete moves a doc to Deleted files.
func DocsDelete(ctx *context.Context) {
	doc := docsFormDoc(ctx)
	if doc == nil {
		return
	}
	if err := anorak_service.DeleteDoc(ctx, docsDrive(ctx), docsWriter(ctx), doc.ID); err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.JSONRedirect(fmt.Sprintf("%s?deleted=%d", docsLink(ctx, doc.Folder), doc.ID)) // the list offers to undo it
}

// DocsRestore adds a kept revision's content as the doc's new revision.
func DocsRestore(ctx *context.Context) {
	doc := docsFormDoc(ctx)
	if doc == nil {
		return
	}
	_, rev, err := anorak_service.RestoreDocRevision(ctx, docsDrive(ctx), docsWriter(ctx), doc.ID, ctx.FormInt64("revision"), ctx.FormInt64("base"))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	if rev.ID == doc.LatestRevisionID {
		ctx.Flash.Info(ctx.Locale.TrString("repo.docs.restore_same"))
	} else {
		ctx.Flash.Success(ctx.Locale.TrString("repo.docs.restored", rev.Number))
	}
	ctx.JSONRedirect(docsLink(ctx, doc.Path().String()) + "?history")
}

// DocsMoveFolder moves or renames ?folder= to ?to=.
func DocsMoveFolder(ctx *context.Context) {
	if _, err := anorak_service.MoveFolder(ctx, docsDrive(ctx), docsWriter(ctx), ctx.FormString("folder"), ctx.FormString("to")); err != nil {
		docsJSONError(ctx, err)
		return
	}
	to, _ := docs.NormalizePath(ctx.FormString("to"))
	ctx.JSONRedirect(docsLink(ctx, to.String()))
}

// DocsFolderFiles is what the Delete dialog says before ?folder= goes: how many files, read on the share first, and
// their print and the folders read, which the delete sends back so it takes no file or folder the dialog didn't count.
func DocsFolderFiles(ctx *context.Context) {
	folder, err := docs.NormalizePath(ctx.FormString("folder"))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	files, folderPrint, seen, capped, err := anorak_service.ReadDriveFolder(ctx, docsDrive(ctx), folder.String())
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	out := map[string]any{"files": files, "print": folderPrint, "folders": seen, "button": ctx.Locale.TrString("repo.docs.delete_files", files)}
	if capped {
		out["more"] = ctx.Locale.TrString("repo.docs.folder_more", setting.AnorakDocs.ShareMaxFiles)
	}
	ctx.JSON(http.StatusOK, out)
}

// DocsDeleteFolder moves ?folder= with everything under it to Deleted files: with ?print= and ?folders=, only the
// files and folders DocsFolderFiles counted.
func DocsDeleteFolder(ctx *context.Context) {
	folder, err := docs.NormalizePath(ctx.FormString("folder"))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	var seen []string
	if s := ctx.FormString("folders"); s != "" {
		if err := json.Unmarshal([]byte(s), &seen); err != nil {
			ctx.JSONError(ctx.Locale.TrString("repo.docs.error_folder_changed"))
			return
		}
	}
	gone, kept, err := anorak_service.DeleteDriveFolderAt(ctx, docsDrive(ctx), docsWriter(ctx), folder.String(), ctx.FormString("print"), seen)
	if errors.Is(err, anorak_service.ErrDocConflict) {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.error_folder_changed"))
		return
	} else if err != nil {
		docsJSONError(ctx, err)
		return
	}
	if kept {
		ctx.Flash.Info(ctx.Locale.TrString("repo.docs.share_folder_kept"))
	}
	group := int64(0)
	for _, d := range gone {
		if d.Kind == docs.KindBin { // on a share, a file Anorak kept no version of goes for good
			group = d.DeleteGroup
			break
		}
	}
	if group == 0 {
		ctx.JSONRedirect(docsLink(ctx, folder.Folder))
		return
	}
	ctx.JSONRedirect(fmt.Sprintf("%s?deleted=%d", docsLink(ctx, folder.Folder), group))
}

// DocsNewFolder makes ?name= in ?folder= and opens it.
func DocsNewFolder(ctx *context.Context) {
	name := strings.Trim(ctx.FormString("name"), "/")
	if name == "" {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.error_path", "a folder needs a name"))
		return
	}
	made, err := anorak_service.MakeDriveFolder(ctx, docsDrive(ctx), docsWriter(ctx), strings.TrimPrefix(strings.Trim(ctx.FormString("folder"), "/")+"/"+name, "/"))
	if err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.JSONRedirect(docsLink(ctx, made))
}
