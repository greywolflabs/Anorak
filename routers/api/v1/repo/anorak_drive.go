// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	stdctx "context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/httplib"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	"gitea.dev/routers/api/v1/utils"
	anorak_service "gitea.dev/services/anorak"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// The Drive API: a repo's Drive under /repos/{owner}/{repo}/drive
// and the signed-in person's own under /user/drive, with the Drive tab's checks, which the store makes itself.

// driveDownloadCSP is sent with every download, as the Drive tab's and the WebDAV mount's.
const driveDownloadCSP = "sandbox; default-src 'none'"

func apiDrive(ctx *context.APIContext) anorak_service.Drive {
	if ctx.Repo != nil && ctx.Repo.Repository != nil {
		return anorak_service.RepoDrive(ctx.Repo.Repository)
	}
	return anorak_service.PersonalDrive(ctx.Doer)
}

// PersonalDriveAPI lets only a person who has a Drive of their own, or their agent where its turn reads that Drive, past.
func PersonalDriveAPI(ctx *context.APIContext) {
	if !anorak_service.PersonalDriveOn(ctx.Doer) {
		ctx.APIErrorNotFound()
		return
	}
	if _, err := apiDriveWriter(ctx); err != nil {
		apiDriveError(ctx, err)
	}
}

// apiDriveWriter is who writes: the signed-in person, or the agent task whose push token signed in.
func apiDriveWriter(ctx *context.APIContext) (anorak_service.DocWriter, error) {
	attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string)
	return anorak_service.DriveAPIWriter(ctx, apiDrive(ctx), anorak_service.DocWriter{Doer: ctx.Doer}, attemptID)
}

func apiDriveError(ctx *context.APIContext, err error) {
	if shareErr, ok := errors.AsType[*anorak_service.ShareError](err); ok {
		ctx.APIError(http.StatusServiceUnavailable, shareErr.Error())
		return
	} else if full, ok := errors.AsType[*anorak_service.ShareFullError](err); ok {
		ctx.APIError(http.StatusInsufficientStorage, full.Error())
		return
	}
	switch {
	case errors.Is(err, anorak_service.ErrDocNotExist), errors.Is(err, anorak_service.ErrDocNoContent):
		ctx.APIErrorNotFound(err.Error())
	case errors.Is(err, anorak_service.ErrDocShareChanged):
		ctx.APIError(http.StatusConflict, err.Error())
	case errors.Is(err, anorak_service.ErrDriveShareCopying):
		ctx.APIError(http.StatusForbidden, err.Error())
	case errors.Is(err, anorak_service.ErrDriveStorageChanged):
		ctx.APIError(http.StatusConflict, err.Error())
	case errors.Is(err, docs.ErrType):
		ctx.APIError(http.StatusUnsupportedMediaType, err.Error())
	case errors.Is(err, docs.ErrPath):
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, anorak_service.ErrDocExists), errors.Is(err, anorak_service.ErrDocFolderClash), errors.Is(err, anorak_service.ErrDocConflict):
		ctx.APIError(http.StatusConflict, err.Error())
	case errors.Is(err, anorak_service.ErrDocTooLarge), errors.Is(err, anorak_service.ErrDocQuota):
		ctx.APIError(http.StatusRequestEntityTooLarge, err.Error())
	case errors.Is(err, anorak_service.ErrDocRepoArchived), errors.Is(err, anorak_service.ErrDocPermission):
		ctx.APIError(http.StatusForbidden, err.Error())
	default:
		ctx.APIErrorInternal(err)
	}
}

// drivePathParam is the Drive path the route's catch-all names, "" for none.
func drivePathParam(ctx *context.APIContext) string {
	return strings.Trim(ctx.PathParam("*"), "/")
}

// apiDriveDocAt is the Drive file, or the task's artifact, at the route's path.
func apiDriveDocAt(ctx *context.APIContext, kind docs.Kind, taskID int64) *anorak_model.Doc {
	var doc *anorak_model.Doc
	var err error
	if kind == docs.KindDoc {
		doc, err = anorak_service.GetDriveFile(ctx, apiDrive(ctx), drivePathParam(ctx))
	} else {
		doc, err = anorak_service.GetDocByPath(ctx, apiDrive(ctx), kind, taskID, drivePathParam(ctx))
	}
	if err != nil {
		apiDriveError(ctx, err)
		return nil
	}
	return doc
}

// apiDriveFiles turns docs into the API's files, each with whoever wrote its latest revision.
func apiDriveFiles(ctx *context.APIContext, list []*anorak_model.Doc, taskIndex map[int64]int64) ([]*api.DriveFile, error) {
	ids := make([]int64, len(list))
	for i, d := range list {
		ids[i] = d.LatestRevisionID
	}
	revs, err := anorak_model.GetDocRevisionsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	doers := make([]int64, 0, len(revs))
	for _, r := range revs {
		doers = append(doers, r.DoerID)
	}
	users, err := user_model.GetUsersMapByIDs(ctx, doers)
	if err != nil {
		return nil, err
	}
	place := ""
	if slices.ContainsFunc(list, (*anorak_model.Doc).OnShare) {
		row, err := anorak_model.GetDriveStorage(ctx, apiDrive(ctx).Scope())
		if err != nil {
			return nil, err
		} else if row != nil {
			place = row.Kind
		}
	}
	files := make([]*api.DriveFile, len(list))
	for i, d := range list {
		f := &api.DriveFile{
			ID: d.ID, Path: d.Path().String(), Folder: d.Folder, Name: d.Name, Task: taskIndex[d.TaskID], Title: d.Title,
			MediaType: d.MediaType, Size: d.Size, Revision: d.Revisions, RevisionID: d.LatestRevisionID, Updated: d.UpdatedUnix.AsTime(),
			OnShare: d.OnShare(), Outside: driveOutside(d.Outside),
		}
		if d.OnShare() {
			f.Place = place
		}
		if r := revs[d.LatestRevisionID]; r != nil && users[r.DoerID] != nil {
			f.Writer = convert.ToUser(ctx, users[r.DoerID], ctx.Doer)
		}
		files[i] = f
	}
	return files, nil
}

// driveOutside is what happened to a file on its Drive's share since anyone opened it, nil for nothing.
func driveOutside(outside int) *string {
	var s string
	switch outside {
	case anorak_model.DocOutsideAdded:
		s = "added"
	case anorak_model.DocOutsideChanged:
		s = "changed"
	default:
		return nil
	}
	return &s
}

// apiDriveFileWithRevisions is one file with its kept revisions.
func apiDriveFileWithRevisions(ctx *context.APIContext, doc *anorak_model.Doc, taskIndex int64) {
	files, err := apiDriveFiles(ctx, []*anorak_model.Doc{doc}, map[int64]int64{doc.TaskID: taskIndex})
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	revisions, err := anorak_service.ListDocRevisions(ctx, doc)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	doerIDs, taskIDs := make([]int64, len(revisions)), map[int64]int64{}
	for i, r := range revisions {
		doerIDs[i] = r.DoerID
		if r.TaskID != 0 {
			taskIDs[r.TaskID] = 0
		}
	}
	users, err := user_model.GetUsersMapByIDs(ctx, doerIDs)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if err := apiDriveTaskIndexes(ctx, doc.RepoID, taskIDs); err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	f := files[0]
	for _, r := range revisions {
		rev := &api.DriveRevision{ID: r.ID, Number: r.Number, Size: r.Size, MediaType: r.MediaType, SHA256: r.SHA256, Created: r.CreatedUnix.AsTime(), Task: taskIDs[r.TaskID], OnShare: !r.Stored()}
		if u := users[r.DoerID]; u != nil {
			rev.Doer = convert.ToUser(ctx, u, ctx.Doer)
		}
		f.Revisions = append(f.Revisions, rev)
	}
	ctx.JSON(http.StatusOK, f)
}

// apiDriveTaskIndexes fills in the numbers of the tasks of a repo's Drive the reader may see, leaving the others 0.
func apiDriveTaskIndexes(ctx *context.APIContext, repoID int64, taskIDs map[int64]int64) error {
	if repoID == 0 || !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		return nil
	}
	for id := range taskIDs {
		if t, has, err := db.GetByID[anorak_model.AgentTask](ctx, id); err != nil {
			return err
		} else if has && t.RepoID == repoID && !anorak_service.NodeTaskHidden(ctx.Repo.Permission, t) {
			taskIDs[id] = t.Index
		}
	}
	return nil
}

// serveDriveRevision sends a revision's content, ?rev= or the latest, always to download, as the WebDAV mount does.
func serveDriveRevision(ctx *context.APIContext, doc *anorak_model.Doc) {
	rev, obj, err := anorak_service.OpenDocRevision(ctx, doc, util.IfZero(ctx.FormInt64("rev"), doc.LatestRevisionID))
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	defer obj.Close()
	modified := rev.CreatedUnix.AsTime()
	httplib.ServeSetHeaders(ctx.Resp, httplib.ServeHeaderOptions{
		ContentType: rev.MediaType, Filename: doc.Name, ContentDisposition: httplib.ContentDispositionAttachment, LastModified: modified,
	})
	h := ctx.Resp.Header()
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Content-Security-Policy", driveDownloadCSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	http.ServeContent(ctx.Resp, ctx.Req, "", modified, obj)
}

// apiDriveFolder lists a folder: the folders in it with how many files each holds, then the files right in it.
func apiDriveFolder(ctx *context.APIContext, folder string) (*api.DriveFolder, int, error) {
	if folder != "" {
		p, err := docs.NormalizePath(folder)
		if err != nil {
			return nil, 0, err
		}
		folder = p.String()
	}
	listed, err := anorak_service.ListDriveFolder(ctx, apiDrive(ctx), folder)
	if err != nil {
		return nil, 0, err
	}
	list := listed.Docs
	if folder != "" && len(list) == 0 && !listed.Listed {
		return nil, 0, anorak_service.ErrDocNotExist
	}
	depth := util.Iif(folder == "", 0, strings.Count(folder, "/")+1)
	out := &api.DriveFolder{Path: folder, Folders: []*api.DriveFolderEntry{}, Files: []*api.DriveFile{}}
	for _, s := range listed.Skipped {
		out.Skipped = append(out.Skipped, &api.DriveSkipped{Path: s.Path, Reason: s.Reason})
	}
	byKey := map[string]*api.DriveFolderEntry{}
	for _, p := range listed.Folders { // the share's, empty ones too
		name := path.Base(p)
		byKey[strings.ToLower(name)] = &api.DriveFolderEntry{Name: name, Path: path.Join(folder, name)}
		out.Folders = append(out.Folders, byKey[strings.ToLower(name)])
	}
	var here []*anorak_model.Doc
	for _, d := range list {
		segments := strings.Split(d.Path().String(), "/")[depth:]
		if len(segments) == 1 {
			here = append(here, d)
			continue
		}
		key := strings.ToLower(segments[0])
		if byKey[key] == nil {
			byKey[key] = &api.DriveFolderEntry{Name: segments[0], Path: path.Join(folder, segments[0])}
			out.Folders = append(out.Folders, byKey[key])
		}
		byKey[key].Files++
	}
	slices.SortFunc(out.Folders, func(a, b *api.DriveFolderEntry) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	slices.SortFunc(here, func(a, b *anorak_model.Doc) int { return strings.Compare(a.LowerPath, b.LowerPath) })
	total := len(out.Folders) + len(here)
	opts := utils.GetListOptions(ctx)
	from, to := min((opts.Page-1)*opts.PageSize, total), min(opts.Page*opts.PageSize, total)
	out.Folders = out.Folders[min(from, len(out.Folders)):min(to, len(out.Folders))]
	here = here[min(max(from-len(byKey), 0), len(here)):min(max(to-len(byKey), 0), len(here))]
	if out.Files, err = apiDriveFiles(ctx, here, nil); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

// ListDriveFolder lists a Drive folder
func ListDriveFolder(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/folders/{folder} repository repoListDriveFolder
	// ---
	// summary: List a folder of the repository's Drive
	// description: The folders in it, each with how many files it holds, then the files right in it, folders first
	//   across pages. Leave the folder out (GET .../drive/folders) for the Drive's top.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: folder
	//   in: path
	//   description: the folder's path, each segment escaped
	//   type: string
	//   required: true
	// - name: page
	//   in: query
	//   type: integer
	// - name: limit
	//   in: query
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFolder"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"

	// swagger:operation GET /user/drive/folders/{folder} user userListDriveFolder
	// ---
	// summary: List a folder of your own Drive
	// description: As the repository Drive's. Leave the folder out (GET /user/drive/folders) for the Drive's top.
	// produces:
	// - application/json
	// parameters:
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// - name: page
	//   in: query
	//   type: integer
	// - name: limit
	//   in: query
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFolder"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "422":
	//     "$ref": "#/responses/validationError"
	folder, total, err := apiDriveFolder(ctx, drivePathParam(ctx))
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.SetLinkHeader(int64(total), utils.GetListOptions(ctx).PageSize)
	ctx.SetTotalCountHeader(int64(total))
	ctx.JSON(http.StatusOK, folder)
}

// GetDriveFile gets a Drive file with its kept revisions
func GetDriveFile(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/files/{file} repository repoGetDriveFile
	// ---
	// summary: Get a file of the repository's Drive with its kept revisions
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   description: the file's path, each segment escaped
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation GET /user/drive/files/{file} user userGetDriveFile
	// ---
	// summary: Get a file of your own Drive with its kept revisions
	// produces:
	// - application/json
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if doc := apiDriveDocAt(ctx, docs.KindDoc, 0); doc != nil {
		apiDriveFileWithRevisions(ctx, doc, 0)
	}
}

// GetDriveFileRaw downloads a Drive file
func GetDriveFileRaw(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/raw/{file} repository repoGetDriveFileRaw
	// ---
	// summary: Download a file of the repository's Drive
	// description: Always as an attachment, with the type read from its content.
	// produces:
	// - application/octet-stream
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: rev
	//   in: query
	//   description: a kept revision's ID, the latest when left out
	//   type: integer
	// responses:
	//   "200":
	//     description: the file's content
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation GET /user/drive/raw/{file} user userGetDriveFileRaw
	// ---
	// summary: Download a file of your own Drive
	// produces:
	// - application/octet-stream
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: rev
	//   in: query
	//   type: integer
	// responses:
	//   "200":
	//     description: the file's content
	//   "404":
	//     "$ref": "#/responses/notFound"
	if doc := apiDriveDocAt(ctx, docs.KindDoc, 0); doc != nil {
		serveDriveRevision(ctx, doc)
	}
}

// WriteDriveFile writes a Drive file
func WriteDriveFile(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/drive/files/{file} repository repoWriteDriveFile
	// ---
	// summary: Write a file of the repository's Drive
	// description: The body, as it is, becomes the file's new revision, or a new file. Its type is read from its
	//   content. Writing the latest revision's content again adds nothing.
	// consumes:
	// - application/octet-stream
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: base_revision
	//   in: query
	//   description: refuse (409) unless this is still the file's latest revision
	//   type: integer
	// - name: new
	//   in: query
	//   description: refuse (409) when the path has a file
	//   type: boolean
	// - name: body
	//   in: body
	//   schema:
	//     type: string
	//     format: binary
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "201":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "413":
	//     "$ref": "#/responses/error"
	//   "415":
	//     "$ref": "#/responses/error"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	//   "507":
	//     "$ref": "#/responses/error"

	// swagger:operation PUT /user/drive/files/{file} user userWriteDriveFile
	// ---
	// summary: Write a file of your own Drive
	// description: As the repository Drive's.
	// consumes:
	// - application/octet-stream
	// produces:
	// - application/json
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: base_revision
	//   in: query
	//   type: integer
	// - name: new
	//   in: query
	//   type: boolean
	// - name: body
	//   in: body
	//   schema:
	//     type: string
	//     format: binary
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "201":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "413":
	//     "$ref": "#/responses/error"
	//   "415":
	//     "$ref": "#/responses/error"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	//   "507":
	//     "$ref": "#/responses/error"
	w, err := apiDriveWriter(ctx)
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	unchanged := false
	doc, rev, err := anorak_service.PutDoc(ctx, apiDrive(ctx), w, anorak_service.PutDocOptions{
		Path: drivePathParam(ctx), Content: ctx.Req.Body, Size: ctx.Req.ContentLength,
		BaseRevisionID: ctx.FormInt64("base_revision"), CreateOnly: ctx.FormBool("new"),
		Then: func(_ stdctx.Context, _ *anorak_model.Doc, _ *anorak_model.DocRevision, same bool) { unchanged = same },
	})
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	files, err := apiDriveFiles(ctx, []*anorak_model.Doc{doc}, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	files[0].Unchanged = unchanged
	ctx.JSON(util.Iif(rev.Number == 1 && !unchanged, http.StatusCreated, http.StatusOK), files[0])
}

// MoveDriveFile moves or renames a Drive file
func MoveDriveFile(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/drive/files/{file} repository repoMoveDriveFile
	// ---
	// summary: Move or rename a file of the repository's Drive
	// description: Its revisions go with it. A path that has a file, whatever its case, is refused.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/MoveDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"

	// swagger:operation PATCH /user/drive/files/{file} user userMoveDriveFile
	// ---
	// summary: Move or rename a file of your own Drive
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/MoveDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	opt := web.GetForm[*api.MoveDriveOption](ctx)
	doc := apiDriveDocAt(ctx, docs.KindDoc, 0)
	if doc == nil {
		return
	}
	w, err := apiDriveWriter(ctx)
	if err == nil {
		doc, err = anorak_service.MoveDoc(ctx, apiDrive(ctx), w, doc.ID, opt.To)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	files, err := apiDriveFiles(ctx, []*anorak_model.Doc{doc}, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, files[0])
}

// DeleteDriveFile deletes a Drive file
func DeleteDriveFile(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/files/{file} repository repoDeleteDriveFile
	// ---
	// summary: Move a file of the repository's Drive to its Deleted files
	// description: It can be restored from there with its revisions until it expires; then it is deleted for good.
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"

	// swagger:operation DELETE /user/drive/files/{file} user userDeleteDriveFile
	// ---
	// summary: Move a file of your own Drive to its Deleted files
	// description: It can be restored from there with its revisions until it expires; then it is deleted for good.
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"
	doc := apiDriveDocAt(ctx, docs.KindDoc, 0)
	if doc == nil {
		return
	}
	w, err := apiDriveWriter(ctx)
	if err == nil {
		err = anorak_service.DeleteDoc(ctx, apiDrive(ctx), w, doc.ID)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// RestoreDriveFile writes a kept revision of a Drive file as its new revision
func RestoreDriveFile(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/restore/{file} repository repoRestoreDriveFile
	// ---
	// summary: Restore a kept revision of a file of the repository's Drive
	// description: The revision's content becomes the file's new revision; later revisions stay. Restoring the latest
	//   revision's content adds nothing.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/RestoreDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"
	//   "507":
	//     "$ref": "#/responses/error"

	// swagger:operation POST /user/drive/restore/{file} user userRestoreDriveFile
	// ---
	// summary: Restore a kept revision of a file of your own Drive
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/RestoreDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"
	//   "507":
	//     "$ref": "#/responses/error"
	opt := web.GetForm[*api.RestoreDriveOption](ctx)
	doc := apiDriveDocAt(ctx, docs.KindDoc, 0)
	if doc == nil {
		return
	}
	w, err := apiDriveWriter(ctx)
	if err == nil {
		doc, _, err = anorak_service.RestoreDocRevision(ctx, apiDrive(ctx), w, doc.ID, opt.Revision, opt.BaseRevision)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	files, err := apiDriveFiles(ctx, []*anorak_model.Doc{doc}, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, files[0])
}

// MoveDriveFolder moves or renames a Drive folder with everything in it
func MoveDriveFolder(ctx *context.APIContext) {
	// swagger:operation PATCH /repos/{owner}/{repo}/drive/folders/{folder} repository repoMoveDriveFolder
	// ---
	// summary: Move or rename a folder of the repository's Drive with everything in it
	// description: A path any of its files would take that has a file, or that clashes with a folder, refuses the
	//   whole move. Answers the folder at its new path.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/MoveDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFolder"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"

	// swagger:operation PATCH /user/drive/folders/{folder} user userMoveDriveFolder
	// ---
	// summary: Move or rename a folder of your own Drive with everything in it
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/MoveDriveOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFolder"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	opt := web.GetForm[*api.MoveDriveOption](ctx)
	w, err := apiDriveWriter(ctx)
	if err == nil {
		_, err = anorak_service.MoveFolder(ctx, apiDrive(ctx), w, drivePathParam(ctx), opt.To)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	folder, total, err := apiDriveFolder(ctx, opt.To)
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.SetTotalCountHeader(int64(total))
	ctx.JSON(http.StatusOK, folder)
}

// CreateDriveFolder makes a Drive folder
func CreateDriveFolder(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/folders/{folder} repository repoCreateDriveFolder
	// ---
	// summary: Make a folder in the repository's Drive
	// description: On a share the folder is made there and lists while empty. On this server a folder is made by the
	//   files put in it, so nothing is kept until one is. A folder that exists answers as made.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/DriveFolder"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"

	// swagger:operation POST /user/drive/folders/{folder} user userCreateDriveFolder
	// ---
	// summary: Make a folder in your own Drive
	// description: On a share the folder is made there and lists while empty. On this server a folder is made by the
	//   files put in it, so nothing is kept until one is. A folder that exists answers as made.
	// produces:
	// - application/json
	// parameters:
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "201":
	//     "$ref": "#/responses/DriveFolder"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	w, err := apiDriveWriter(ctx)
	var made string
	if err == nil {
		made, err = anorak_service.MakeDriveFolder(ctx, apiDrive(ctx), w, drivePathParam(ctx))
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	folder, total, err := apiDriveFolder(ctx, made)
	if errors.Is(err, anorak_service.ErrDocNotExist) { // on this server, until a file is put in it
		folder, err = &api.DriveFolder{Path: made, Folders: []*api.DriveFolderEntry{}, Files: []*api.DriveFile{}}, nil
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.SetTotalCountHeader(int64(total))
	ctx.JSON(http.StatusCreated, folder)
}

// DeleteDriveFolder deletes a Drive folder with everything in it
func DeleteDriveFolder(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/folders/{folder} repository repoDeleteDriveFolder
	// ---
	// summary: Move a folder of the repository's Drive with every file in it to its Deleted files
	// description: The files can be restored from there, together or one by one, until they expire; then they are deleted for good.
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"

	// swagger:operation DELETE /user/drive/folders/{folder} user userDeleteDriveFolder
	// ---
	// summary: Move a folder of your own Drive with every file in it to its Deleted files
	// description: The files can be restored from there, together or one by one, until they expire; then they are deleted for good.
	// parameters:
	// - name: folder
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "503":
	//     "$ref": "#/responses/error"
	w, err := apiDriveWriter(ctx)
	if err == nil {
		_, err = anorak_service.DeleteFolder(ctx, apiDrive(ctx), w, drivePathParam(ctx))
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// DriveArtifactsReadable lets only those who read the code and the repo's agent tasks past, as the Artifacts view.
func DriveArtifactsReadable(ctx *context.APIContext) {
	if !anorak_service.CanReadDocs(ctx.Repo.Permission) || !anorak_service.CanReadAgents(ctx, ctx.Repo.Permission) {
		ctx.APIErrorNotFound()
	}
}

// apiArtifactTask is the task the route's {task} names, nil (answered 404) unless the caller may read its artifacts.
func apiArtifactTask(ctx *context.APIContext) *anorak_model.AgentTask {
	task, has, err := anorak_model.GetAgentTask(ctx, ctx.Repo.Repository.ID, ctx.PathParamInt64("task"))
	if err != nil {
		ctx.APIErrorInternal(err)
		return nil
	} else if !has || anorak_service.NodeTaskHidden(ctx.Repo.Permission, task) {
		ctx.APIErrorNotFound()
		return nil
	}
	return task
}

func apiArtifactTasks(ctx *context.APIContext, tasks []*anorak_model.AgentTask) ([]*api.DriveArtifactTask, error) {
	ids, index := make([]int64, len(tasks)), map[int64]int64{}
	for i, t := range tasks {
		ids[i], index[t.ID] = t.ID, t.Index
	}
	artifacts, err := anorak_model.ListTasksArtifacts(ctx, ctx.Repo.Repository.ID, ids)
	if err != nil {
		return nil, err
	}
	files, err := apiDriveFiles(ctx, artifacts, index)
	if err != nil {
		return nil, err
	}
	out := make([]*api.DriveArtifactTask, len(tasks))
	byTask := map[int64]*api.DriveArtifactTask{}
	for i, t := range tasks {
		out[i] = &api.DriveArtifactTask{Task: t.Index, Title: t.Title, Artifacts: []*api.DriveFile{}}
		byTask[t.ID] = out[i]
	}
	for i, d := range artifacts {
		a := byTask[d.TaskID]
		a.Artifacts = append(a.Artifacts, files[i])
		if a.Updated.Before(files[i].Updated) {
			a.Updated = files[i].Updated
		}
	}
	return out, nil
}

// ListDriveArtifacts lists the repository's agent tasks that have artifacts
func ListDriveArtifacts(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/artifacts repository repoListDriveArtifacts
	// ---
	// summary: List the repository's agent tasks with their artifacts, the newest change first
	// description: A pipeline's agent node tasks only to those who also read Actions.
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: page
	//   in: query
	//   type: integer
	// - name: limit
	//   in: query
	//   type: integer
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveArtifactTaskList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	list, err := anorak_model.ListArtifactTasks(ctx, ctx.Repo.Repository.ID, ctx.Repo.Permission.CanRead(unit.TypeActions))
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	opts := utils.GetListOptions(ctx)
	total := len(list)
	list = list[min((opts.Page-1)*opts.PageSize, total):min(opts.Page*opts.PageSize, total)]
	tasks := make([]*anorak_model.AgentTask, 0, len(list))
	for _, a := range list {
		t, has, err := db.GetByID[anorak_model.AgentTask](ctx, a.TaskID)
		if err != nil {
			ctx.APIErrorInternal(err)
			return
		} else if has {
			tasks = append(tasks, t)
		}
	}
	out, err := apiArtifactTasks(ctx, tasks)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.SetLinkHeader(int64(total), opts.PageSize)
	ctx.SetTotalCountHeader(int64(total))
	ctx.JSON(http.StatusOK, out)
}

// GetDriveArtifactTask lists one agent task's artifacts
func GetDriveArtifactTask(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/artifacts/{task} repository repoGetDriveArtifactTask
	// ---
	// summary: List one agent task's artifacts, the newest change first
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: task
	//   in: path
	//   description: the task's number
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveArtifactTask"
	//   "404":
	//     "$ref": "#/responses/notFound"
	task := apiArtifactTask(ctx)
	if task == nil {
		return
	}
	out, err := apiArtifactTasks(ctx, []*anorak_model.AgentTask{task})
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, out[0])
}

// apiArtifactAt is the task's artifact at the route's path.
func apiArtifactAt(ctx *context.APIContext) (*anorak_model.AgentTask, *anorak_model.Doc) {
	task := apiArtifactTask(ctx)
	if task == nil {
		return nil, nil
	}
	doc := apiDriveDocAt(ctx, docs.KindArtifact, task.ID)
	return task, doc
}

// GetDriveArtifact gets an artifact with its kept revisions
func GetDriveArtifact(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/artifacts/{task}/files/{file} repository repoGetDriveArtifact
	// ---
	// summary: Get an agent task's artifact with its kept revisions
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: task
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: file
	//   in: path
	//   description: the artifact's path among the task's, each segment escaped
	//   type: string
	//   required: true
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFile"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if task, doc := apiArtifactAt(ctx); doc != nil {
		apiDriveFileWithRevisions(ctx, doc, task.Index)
	}
}

// GetDriveArtifactRaw downloads an artifact
func GetDriveArtifactRaw(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/artifacts/{task}/raw/{file} repository repoGetDriveArtifactRaw
	// ---
	// summary: Download an agent task's artifact
	// description: Always as an attachment, with the type read from its content.
	// produces:
	// - application/octet-stream
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: task
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: rev
	//   in: query
	//   description: a kept revision's ID, the latest when left out
	//   type: integer
	// responses:
	//   "200":
	//     description: the artifact's content
	//   "404":
	//     "$ref": "#/responses/notFound"
	if _, doc := apiArtifactAt(ctx); doc != nil {
		serveDriveRevision(ctx, doc)
	}
}

// CopyDriveArtifact copies a revision of an artifact into the repository's Drive
func CopyDriveArtifact(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/artifacts/{task}/copy/{file} repository repoCopyDriveArtifact
	// ---
	// summary: Copy a revision of an agent task's artifact into the repository's Drive as a new file
	// description: A path that has a file is refused, and so is a type the Drive doesn't take ([anorak.docs]
	//   ALLOWED_TYPES).
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: task
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// - name: body
	//   in: body
	//   required: true
	//   schema:
	//     "$ref": "#/definitions/CopyDriveArtifactOption"
	// responses:
	//   "201":
	//     "$ref": "#/responses/DriveFile"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "413":
	//     "$ref": "#/responses/error"
	//   "415":
	//     "$ref": "#/responses/error"
	//   "422":
	//     "$ref": "#/responses/validationError"
	//   "503":
	//     "$ref": "#/responses/error"
	//   "507":
	//     "$ref": "#/responses/error"
	opt := web.GetForm[*api.CopyDriveArtifactOption](ctx)
	_, doc := apiArtifactAt(ctx)
	if doc == nil {
		return
	}
	w, err := apiDriveWriter(ctx)
	var copied *anorak_model.Doc
	if err == nil {
		copied, err = anorak_service.CopyArtifact(ctx, ctx.Repo.Repository, w, doc, opt.Revision, opt.To)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	files, err := apiDriveFiles(ctx, []*anorak_model.Doc{copied}, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusCreated, files[0])
}

// DeleteDriveArtifact deletes an artifact
func DeleteDriveArtifact(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/artifacts/{task}/files/{file} repository repoDeleteDriveArtifact
	// ---
	// summary: Delete an agent task's artifact with its revisions
	// description: This can't be undone. The task notes who deleted it.
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: task
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: file
	//   in: path
	//   type: string
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	_, doc := apiArtifactAt(ctx)
	if doc == nil {
		return
	}
	w, err := apiDriveWriter(ctx)
	if err == nil {
		err = anorak_service.DeleteDoc(ctx, apiDrive(ctx), w, doc.ID)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
