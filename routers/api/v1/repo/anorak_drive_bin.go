// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	user_model "gitea.dev/models/user"
	api "gitea.dev/modules/structs"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
	"gitea.dev/services/convert"
)

// apiDriveBinDoc is the file in the Drive's Deleted files the route's {id} names.
func apiDriveBinDoc(ctx *context.APIContext) *anorak_model.Doc {
	doc, err := anorak_service.GetBinDoc(ctx, apiDrive(ctx), ctx.PathParamInt64("id"))
	if err != nil {
		apiDriveError(ctx, err)
		return nil
	}
	return doc
}

// ListDriveBin lists a Drive's Deleted files
func ListDriveBin(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/bin repository repoListDriveBin
	// ---
	// summary: List the Deleted files of the repository's Drive
	// description: Newest delete first. Each file can be restored until it expires; then it is deleted for good.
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
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveDeletedFileList"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation GET /user/drive/bin user userListDriveBin
	// ---
	// summary: List the Deleted files of your own Drive
	// description: Newest delete first. Each file can be restored until it expires; then it is deleted for good.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveDeletedFileList"
	//   "404":
	//     "$ref": "#/responses/notFound"
	d := apiDrive(ctx)
	list, err := anorak_service.ListBin(ctx, d)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	files, err := apiDriveFiles(ctx, list, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	deleterIDs, taskIDs := make([]int64, len(list)), map[int64]int64{}
	for i, doc := range list {
		deleterIDs[i] = doc.DeleterID
		if doc.DeleterTaskID != 0 {
			taskIDs[doc.DeleterTaskID] = 0
		}
	}
	users, err := user_model.GetUsersMapByIDs(ctx, deleterIDs)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	if d.Repo != nil {
		if err := apiDriveTaskIndexes(ctx, d.Repo.ID, taskIDs); err != nil {
			ctx.APIErrorInternal(err)
			return
		}
	}
	out := make([]*api.DriveDeletedFile, len(list))
	for i, doc := range list {
		f := &api.DriveDeletedFile{
			DriveFile: *files[i], Deleted: doc.DeletedUnix.AsTime(), DeleterTask: taskIDs[doc.DeleterTaskID],
			Group: doc.DeleteGroup, DeletedFolder: doc.DeletedFolder, Expires: anorak_service.BinExpires(doc),
		}
		if u := users[doc.DeleterID]; u != nil {
			f.Deleter = convert.ToUser(ctx, u, ctx.Doer)
		}
		out[i] = f
	}
	ctx.JSON(http.StatusOK, out)
}

// GetDriveBinRaw downloads a file in a Drive's Deleted files
func GetDriveBinRaw(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/bin/{id}/raw repository repoGetDriveBinRaw
	// ---
	// summary: Download a file in the Deleted files of the repository's Drive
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
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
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

	// swagger:operation GET /user/drive/bin/{id}/raw user userGetDriveBinRaw
	// ---
	// summary: Download a file in the Deleted files of your own Drive
	// produces:
	// - application/octet-stream
	// parameters:
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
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
	if doc := apiDriveBinDoc(ctx); doc != nil {
		serveDriveRevision(ctx, doc)
	}
}

// RestoreDriveBin puts a file in a Drive's Deleted files back
func RestoreDriveBin(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/bin/{id}/restore repository repoRestoreDriveBin
	// ---
	// summary: Put a file in the Deleted files of the repository's Drive back
	// description: Where it was, with its revisions, or at another path. With group, every file of the same delete
	//   comes back. A path another file has is refused, and nothing is replaced.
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
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/RestoreDriveDeletedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFileList"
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
	//   "507":
	//     "$ref": "#/responses/error"

	// swagger:operation POST /user/drive/bin/{id}/restore user userRestoreDriveBin
	// ---
	// summary: Put a file in the Deleted files of your own Drive back
	// description: Where it was, with its revisions, or at another path. With group, every file of the same delete
	//   comes back. A path another file has is refused, and nothing is replaced.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/RestoreDriveDeletedOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveFileList"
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
	//   "507":
	//     "$ref": "#/responses/error"
	opt := web.GetForm[*api.RestoreDriveDeletedOption](ctx)
	w, err := apiDriveWriter(ctx)
	var restored []*anorak_model.Doc
	if err == nil {
		restored, err = anorak_service.RestoreFromBin(ctx, apiDrive(ctx), w, ctx.PathParamInt64("id"), opt.To, opt.Group)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	files, err := apiDriveFiles(ctx, restored, nil)
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, files)
}

// DeleteDriveBinFile deletes a file in a Drive's Deleted files for good
func DeleteDriveBinFile(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/bin/{id} repository repoDeleteDriveBinFile
	// ---
	// summary: Delete a file in the Deleted files of the repository's Drive for good
	// description: With all its revisions. This can't be undone.
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
	//   in: path
	//   type: string
	//   required: true
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation DELETE /user/drive/bin/{id} user userDeleteDriveBinFile
	// ---
	// summary: Delete a file in the Deleted files of your own Drive for good
	// description: With all its revisions. This can't be undone.
	// parameters:
	// - name: id
	//   in: path
	//   type: integer
	//   format: int64
	//   required: true
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	w, err := apiDriveWriter(ctx)
	if err == nil {
		err = anorak_service.PurgeFromBin(ctx, apiDrive(ctx), w, ctx.PathParamInt64("id"))
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}

// EmptyDriveBin deletes everything in a Drive's Deleted files for good
func EmptyDriveBin(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/bin repository repoEmptyDriveBin
	// ---
	// summary: Empty the Deleted files of the repository's Drive
	// description: Every file in it is deleted for good, with all its revisions. This can't be undone.
	// parameters:
	// - name: owner
	//   in: path
	//   type: string
	//   required: true
	// - name: repo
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

	// swagger:operation DELETE /user/drive/bin user userEmptyDriveBin
	// ---
	// summary: Empty the Deleted files of your own Drive
	// description: Every file in it is deleted for good, with all its revisions. This can't be undone.
	// responses:
	//   "204":
	//     "$ref": "#/responses/empty"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	w, err := apiDriveWriter(ctx)
	if err == nil {
		_, err = anorak_service.EmptyBin(ctx, apiDrive(ctx), w)
	}
	if err != nil {
		apiDriveError(ctx, err)
		return
	}
	ctx.Status(http.StatusNoContent)
}
