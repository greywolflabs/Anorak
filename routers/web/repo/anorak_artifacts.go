// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/renderhelper"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/markup/markdown"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/typesniffer"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The artifacts tasks publish, read by whom may read their task:
// a code reader while agents are on, and for a pipeline's node task one who reads Actions too. Anyone else gets 404, as
// if the task had none, on every route, before the artifact is looked at.

const (
	tplDocsArtifacts       templates.TplName = "repo/docs/artifacts"
	tplDocsArtifact        templates.TplName = "repo/docs/artifact"
	tplDocsArtifactHistory templates.TplName = "repo/docs/artifact_history"

	docsArtifactTasksPage = 20

	// an HTML artifact runs its own scripts in an opaque origin, with no network: it can't read the viewer's session,
	// call Anorak as them, or tell anyone they opened it
	artifactPageCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; connect-src 'none'; form-action 'none'; frame-ancestors 'self'; base-uri 'none'"
	artifactSVGCSP  = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:"
)

// SetArtifactSandbox sets the headers an artifact's HTML page, or else SVG drawing, is served inline with.
func SetArtifactSandbox(h http.Header, page bool) {
	h.Set("Content-Security-Policy", util.Iif(page, artifactPageCSP, artifactSVGCSP))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
}

var artifactTypeNames = map[string]string{
	"text/markdown": "Markdown", "text/plain": "Text", "text/html": "Web page", "application/pdf": "PDF",
	"image/png": "PNG image", "image/jpeg": "JPEG image", "image/gif": "GIF image", "image/webp": "WebP image",
	typesniffer.MimeTypeImageSvg: "SVG image", typesniffer.MimeTypeApplicationOctetStream: "File",
}

// DocsArtifactFile is an artifact as a row of the Artifacts view or its page.
type DocsArtifactFile struct {
	*anorak_model.Doc
	Link     string
	TypeName string
	Copyable bool // the person may copy it into the Drive, which takes its type
}

// DocsArtifactTask is a task with its artifacts, newest first.
type DocsArtifactTask struct {
	*anorak_model.AgentTask
	Link      string
	Driver    *user_model.User
	Updated   timeutil.TimeStamp
	Artifacts []*DocsArtifactFile
}

func docsArtifactsLink(ctx *context.Context) string {
	return ctx.Repo.RepoLink + "/drive/-/artifacts"
}

func docsArtifactRow(ctx *context.Context, index int64, doc *anorak_model.Doc) *DocsArtifactFile {
	return &DocsArtifactFile{
		Doc:      doc,
		Link:     docsArtifactsLink(ctx) + "/" + strconv.FormatInt(index, 10) + "/" + util.PathEscapeSegments(doc.Path().String()),
		TypeName: docsTypeName(artifactTypeNames, doc.MediaType),
		Copyable: docsArtifactCopyable(ctx, doc.MediaType),
	}
}

// docsArtifactCopyable reports whether the person may copy a revision of this type into the Drive, where pages and
// drawings only download.
func docsArtifactCopyable(ctx *context.Context, mediaType string) bool {
	return canWriteDocs(ctx) && docs.Allowed(docs.KindDoc, mediaType, setting.AnorakDocs.AllowedTypes)
}

func canReadArtifacts(ctx *context.Context) bool {
	return anorak_service.CanReadDocs(ctx.Repo.Permission) && anorak_service.CanReadAgents(ctx, ctx.Repo.Permission)
}

// readableArtifactTask is the repo's task with this index, false unless the viewer may read it and its artifacts.
func readableArtifactTask(ctx *context.Context, index int64) (*anorak_model.AgentTask, bool, error) {
	if !canReadArtifacts(ctx) {
		return nil, false, nil
	}
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, index)
	if err != nil || !has || anorak_service.NodeTaskHidden(ctx.Repo.Permission, task) {
		return nil, false, err
	}
	return task, true, nil
}

// DocsArtifacts is the Drive's Artifacts view: the tasks the viewer may read that have artifacts, the newest change
// first, twenty a page, or with ?task= only that task.
func DocsArtifacts(ctx *context.Context) {
	if !canReadArtifacts(ctx) {
		ctx.NotFound(nil)
		return
	}
	docsData(ctx, "")
	ctx.Data["DocsArtifactsOn"] = true
	list, err := anorak_model.ListArtifactTasks(ctx, ctx.Repo.Repository.ID, ctx.Repo.Permission.CanRead(unit.TypeActions))
	if err != nil {
		ctx.ServerError("ListArtifactTasks", err)
		return
	}
	if index := ctx.FormInt64("task"); index != 0 {
		task, ok, err := readableArtifactTask(ctx, index)
		if err != nil {
			ctx.ServerError("GetAgentTask", err)
			return
		}
		list = slices.DeleteFunc(list, func(t *anorak_model.ArtifactTask) bool { return !ok || t.TaskID != task.ID })
	}
	total := len(list)
	page := min(max(ctx.FormInt("page"), 1), max((total+docsArtifactTasksPage-1)/docsArtifactTasksPage, 1))
	list = list[min((page-1)*docsArtifactTasksPage, total):min(page*docsArtifactTasksPage, total)]
	ids := make([]int64, len(list))
	for i, t := range list {
		ids[i] = t.TaskID
	}
	tasks, err := anorak_model.GetAgentTasksByIDs(ctx, ctx.Repo.Repository.ID, ids)
	if err != nil {
		ctx.ServerError("GetAgentTasksByIDs", err)
		return
	}
	artifacts, err := anorak_model.ListTasksArtifacts(ctx, ctx.Repo.Repository.ID, ids)
	if err != nil {
		ctx.ServerError("ListTasksArtifacts", err)
		return
	}
	driverIDs := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		driverIDs = append(driverIDs, t.DriverID)
	}
	drivers, err := user_model.GetUsersMapByIDs(ctx, driverIDs)
	if err != nil {
		ctx.ServerError("GetUsersMapByIDs", err)
		return
	}
	rows := make([]*DocsArtifactTask, 0, len(list))
	byID := map[int64]*DocsArtifactTask{}
	for _, t := range list {
		task := tasks[t.TaskID]
		if task == nil {
			continue
		}
		row := &DocsArtifactTask{AgentTask: task, Link: docsTaskLink(ctx, task), Driver: drivers[task.DriverID], Updated: t.Updated}
		if row.Driver == nil {
			row.Driver = user_model.NewGhostUser()
		}
		rows, byID[task.ID] = append(rows, row), row
	}
	for _, d := range artifacts {
		if row := byID[d.TaskID]; row != nil {
			row.Artifacts = append(row.Artifacts, docsArtifactRow(ctx, row.Index, d))
		}
	}
	used, err := anorak_model.SumDocRevisionSizes(ctx, anorak_model.RepoDocScope(ctx.Repo.Repository.ID), docs.KindArtifact)
	if err != nil {
		ctx.ServerError("SumDocRevisionSizes", err)
		return
	}
	ctx.Data["Title"] = ctx.Locale.TrString("repo.docs.artifacts")
	ctx.Data["DocsArtifactTasks"] = rows
	ctx.Data["DocsArtifactsUsed"] = used
	ctx.Data["DocsArtifactsMaxSize"] = setting.AnorakDocs.MaxArtifactsSize
	ctx.Data["Page"] = context.NewPagerBuilder(ctx).TotalCount(int64(total)).PerPageLimit(docsArtifactTasksPage).CurPage(page).Build()
	ctx.HTML(http.StatusOK, tplDocsArtifacts)
}

// DocsArtifact answers GET /drive/-/artifacts/{index}/{path}: the artifact's page, or with ?history its revisions; ?raw
// downloads the latest revision, or ?rev=, always as an attachment, and ?inline serves it for the page to show.
func DocsArtifact(ctx *context.Context) {
	task, ok, err := readableArtifactTask(ctx, ctx.PathParamInt64("index"))
	if err != nil {
		ctx.ServerError("GetAgentTask", err)
		return
	} else if !ok {
		ctx.NotFound(nil)
		return
	}
	p, err := docs.NormalizePath(ctx.PathParam("*"))
	if err != nil {
		ctx.NotFound(nil)
		return
	}
	doc, err := anorak_service.GetDocByPath(ctx, anorak_service.RepoDrive(ctx.Repo.Repository), docs.KindArtifact, task.ID, p.String())
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetDocByPath", err)
		return
	}
	q := ctx.Req.URL.Query()
	switch {
	case q.Has("raw"), q.Has("inline"):
		docsServe(ctx, doc, q.Has("raw"))
	case q.Has("history"):
		docsArtifactHistory(ctx, task, doc)
	default:
		docsArtifactView(ctx, task, doc)
	}
}

func docsArtifactPageData(ctx *context.Context, task *anorak_model.AgentTask, doc *anorak_model.Doc) *DocsArtifactFile {
	docsData(ctx, "")
	artifact := docsArtifactRow(ctx, task.Index, doc)
	ctx.Data["Title"] = doc.Name
	ctx.Data["DocsArtifact"] = artifact
	ctx.Data["DocsArtifactTask"] = &DocsArtifactTask{AgentTask: task, Link: docsTaskLink(ctx, task), Driver: docsUser(ctx, task.DriverID)}
	return artifact
}

func docsArtifactView(ctx *context.Context, task *anorak_model.AgentTask, doc *anorak_model.Doc) {
	artifact := docsArtifactPageData(ctx, task, doc)
	rev := docsRevision(ctx, doc)
	if rev == nil {
		return
	}
	latest := rev.ID == doc.LatestRevisionID
	artifact.Copyable = docsArtifactCopyable(ctx, rev.MediaType) // the revision shown is the one copied
	ctx.Data["DocsRevision"] = rev
	if !latest {
		ctx.Data["DocsRevisionBy"] = docsUser(ctx, rev.DoerID)
	}
	ctx.Data["DocsTypeName"] = docsTypeName(artifactTypeNames, rev.MediaType)
	ctx.Data["DocsRawLink"] = artifact.Link + util.Iif(latest, "?", "?rev="+strconv.FormatInt(rev.ID, 10)+"&")
	switch docsDisplay(doc.Kind, rev.MediaType) {
	case "markdown":
		text, ok := docsReadText(ctx, doc, rev)
		if ctx.Written() {
			return
		} else if ok {
			var buf bytes.Buffer
			if err := markdown.Render(renderhelper.NewRenderContextRepoArtifact(ctx, ctx.Repo.Repository, task.Index, doc.Folder), bytes.NewReader(text), &buf); err != nil {
				log.Error("render artifact %d: %v", doc.ID, err)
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
	case "page":
		ctx.Data["DocsHTML"] = true
	case "pdf":
		ctx.Data["DocsPDF"] = true
	case "image", "svg":
		ctx.Data["DocsImage"] = true
	case "audio":
		ctx.Data["DocsAudio"] = true
	case "video":
		ctx.Data["DocsVideo"] = true
	default:
		ctx.Data["DocsDownloadOnly"] = true
	}
	ctx.HTML(http.StatusOK, tplDocsArtifact)
}

func docsArtifactHistory(ctx *context.Context, task *anorak_model.AgentTask, doc *anorak_model.Doc) {
	docsArtifactPageData(ctx, task, doc)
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
	ctx.HTML(http.StatusOK, tplDocsArtifactHistory)
}

// docsFormArtifact is the artifact a write names by ?index= and ?id=, when the person may read its task.
func docsFormArtifact(ctx *context.Context) *anorak_model.Doc {
	task, ok, err := readableArtifactTask(ctx, ctx.FormInt64("index"))
	if err != nil {
		ctx.ServerError("GetAgentTask", err)
		return nil
	} else if !ok {
		ctx.JSONErrorNotFound()
		return nil
	}
	doc, err := anorak_service.GetDoc(ctx, anorak_service.RepoDrive(ctx.Repo.Repository), ctx.FormInt64("id"))
	if errors.Is(err, anorak_service.ErrDocNotExist) || (err == nil && (doc.Kind != docs.KindArtifact || doc.TaskID != task.ID)) {
		ctx.JSONErrorNotFound()
		return nil
	} else if err != nil {
		ctx.ServerError("GetDoc", err)
		return nil
	}
	return doc
}

// DocsArtifactCopy copies a kept revision of an artifact, ?rev=, into the Drive at ?folder= and ?name=, as a new doc
// the person writes: a doc already at that path stays as it is.
func DocsArtifactCopy(ctx *context.Context) {
	doc := docsFormArtifact(ctx)
	if doc == nil {
		return
	}
	rev, obj, err := anorak_service.OpenDocRevision(ctx, doc, ctx.FormInt64("rev"))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.error_gone"))
		return
	} else if err != nil {
		ctx.ServerError("OpenDocRevision", err)
		return
	}
	defer obj.Close()
	if !docsArtifactCopyable(ctx, rev.MediaType) {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.error_type", docsAllowedNames()))
		return
	}
	p := strings.Trim(path.Join(strings.Trim(ctx.FormString("folder"), "/"), strings.Trim(ctx.FormString("name"), "/")), "/")
	copied, _, err := anorak_service.PutDoc(ctx, anorak_service.RepoDrive(ctx.Repo.Repository), docsWriter(ctx), anorak_service.PutDocOptions{
		Path: p, Content: obj, Size: rev.Size, CreateOnly: true,
	})
	if errors.Is(err, anorak_service.ErrDocExists) {
		ctx.JSONError(ctx.Locale.TrString("repo.docs.artifact_copy_exists", p))
		return
	} else if err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrString("repo.docs.artifact_copied", rev.Number, copied.Path().String()))
	ctx.JSONRedirect(docsLink(ctx, copied.Path().String()))
}

// DocsArtifactDelete deletes an artifact with its revisions, as the person.
func DocsArtifactDelete(ctx *context.Context) {
	doc := docsFormArtifact(ctx)
	if doc == nil {
		return
	}
	if err := anorak_service.DeleteDoc(ctx, anorak_service.RepoDrive(ctx.Repo.Repository), docsWriter(ctx), doc.ID); err != nil {
		docsJSONError(ctx, err)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrString("repo.docs.deleted", doc.Name))
	ctx.JSONRedirect(docsArtifactsLink(ctx))
}

// StatusKey names the task's state on the Artifacts view when it is closed, else "".
func (t *DocsArtifactTask) StatusKey() string {
	switch {
	case t.Archived:
		return "agents.status.archived"
	case t.Status == agent.StatusDone:
		return "agents.status.done"
	}
	return ""
}

func docsTaskLink(ctx *context.Context, task *anorak_model.AgentTask) string {
	return ctx.Repo.RepoLink + "/agents/" + strconv.FormatInt(task.Index, 10)
}
