// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"time"

	api "gitea.dev/modules/structs"
	"gitea.dev/modules/util"
	"gitea.dev/modules/web"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/driveplace"
	auth_service "gitea.dev/services/auth"
	"gitea.dev/services/context"
)

// Where a Drive's files live: /drive/storage of a repo's
// Drive and of the person's own.

// driveStorageByPerson refuses an agent's token: where a Drive lives and its login are a person's call.
func driveStorageByPerson(ctx *context.APIContext) bool {
	if attemptID, _ := ctx.Data[auth_service.AnorakPushAttemptKey].(string); attemptID != "" {
		ctx.APIError(http.StatusForbidden, "Agents can't change where a Drive's files live.")
		return false
	}
	return true
}

func apiDriveStorageError(ctx *context.APIContext, err error) {
	switch {
	case errors.Is(err, util.ErrInvalidArgument):
		ctx.APIError(http.StatusUnprocessableEntity, err.Error())
	case errors.Is(err, util.ErrPermissionDenied):
		ctx.APIError(http.StatusForbidden, err.Error())
	case errors.Is(err, util.ErrAlreadyExist):
		ctx.APIError(http.StatusConflict, err.Error())
	default:
		ctx.APIErrorInternal(err)
	}
}

func driveTimePtr(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func apiDriveStorage(v *anorak_service.DriveStorageView) *api.DriveStorage {
	out := &api.DriveStorage{
		Kind: v.Kind, Address: v.Address, SubFolder: v.SubFolder, UserName: v.UserName, State: v.State,
		LastOK: driveTimePtr(v.LastOK), LastCheck: driveTimePtr(v.LastCheck), Message: v.Message, CanManage: v.CanManage,
		NextCheck: driveTimePtr(v.NextCheck), Capped: v.Capped, TriggerPaused: v.TriggerPaused,
	}
	for _, s := range v.Skipped {
		out.Skipped = append(out.Skipped, &api.DriveSkipped{Path: s.Path, Reason: s.Reason})
	}
	out.EmptyFolders = v.EmptyFolders
	if c := v.Copy; c != nil {
		out.Copy = &api.DriveCopy{
			Direction: util.Iif(c.Back, "back", "to_share"), Stopped: c.Stopped, Total: c.Total, Done: c.Done, Failed: c.Failed,
			StartedBy: c.StartedBy.Name, StartedAt: driveTimePtr(c.Started), Reason: c.Reason,
		}
	}
	if b := v.Backup; b != nil {
		out.Backup = &api.DriveBackup{Files: b.Files, Size: b.Size}
	}
	return out
}

func driveStorageInput(form *api.DriveStorageOption) anorak_service.DriveStorageInput {
	return anorak_service.DriveStorageInput{
		Kind: form.Kind, Address: form.Address, SubFolder: form.SubFolder, UserName: form.UserName, Password: form.Password,
		DeleteBackup: form.KeepBackup != nil && !*form.KeepBackup,
	}
}

// GetDriveStorage says where a Drive's files live
func GetDriveStorage(ctx *context.APIContext) {
	// swagger:operation GET /repos/{owner}/{repo}/drive/storage repository repoGetDriveStorage
	// ---
	// summary: Get where the repository's Drive keeps its files
	// description: This server, a Samba share or a folder on the server, with the login's user name for those who can change it.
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
	//     "$ref": "#/responses/DriveStorage"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation GET /user/drive/storage user userGetDriveStorage
	// ---
	// summary: Get where your own Drive keeps its files
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "404":
	//     "$ref": "#/responses/notFound"
	v, err := anorak_service.GetDriveStorage(ctx, ctx.Doer, apiDrive(ctx))
	if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, apiDriveStorage(v))
}

// TestDriveStorage tests a share without saving it
func TestDriveStorage(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/storage/test repository repoTestDriveStorage
	// ---
	// summary: Test a share for the repository's Drive
	// description: Logs in, lists the top folder, reads the free space and makes and removes a .anorak-test- file. It never touches a file that was there. A test that reached the share and could write is remembered for 10 minutes, for you and these exact settings, so PUT can connect. A failed test still answers 200, with error and message.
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
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/DriveStorageOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorageTest"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"

	// swagger:operation POST /user/drive/storage/test user userTestDriveStorage
	// ---
	// summary: Test a share for your own Drive
	// description: As the repository Drive's.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/DriveStorageOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorageTest"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	if !driveStorageByPerson(ctx) {
		return
	}
	r, err := anorak_service.TestDriveStorage(ctx, ctx.Doer, apiDrive(ctx), driveStorageInput(web.GetForm[*api.DriveStorageOption](ctx)))
	if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	out := &api.DriveStorageTest{Reached: r.Reached, Files: r.Files, Folders: r.Folders, Free: r.Free, CanWrite: r.CanWrite}
	if r.Err != nil {
		out.Error, out.Message = driveplace.KindName(r.Err), r.Err.Error()
	}
	for _, c := range r.Clashes {
		out.Clashes = append(out.Clashes, &api.DriveClash{Name: c.Name, As: c.As})
	}
	out.ClashCount = r.ClashCount
	ctx.JSON(http.StatusOK, out)
}

// ConnectDriveStorage connects a Drive to a share, or saves a new login
func ConnectDriveStorage(ctx *context.APIContext) {
	// swagger:operation PUT /repos/{owner}/{repo}/drive/storage repository repoConnectDriveStorage
	// ---
	// summary: Connect the repository's Drive to a share, or save a new login
	// description: Needs a test of the same settings that passed in the last 10 minutes. Only the login of a connected share can change. To use another share, switch the Drive back to this server first. A Drive with files answers at once with state copying_to while its files are copied onto the share in the background, the Drive read-only meanwhile; GET shows the copy's progress until the state is ok (done) or copy_stopped (retry or cancel). Nothing on the share is replaced; a name it has already gets Anorak's copy as "name (from Anorak).ext". keep_backup false deletes the copies on this server, and their earlier versions, once every file is checked on the share. Refused while a copy runs or is stopped.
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
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/DriveStorageOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"

	// swagger:operation PUT /user/drive/storage user userConnectDriveStorage
	// ---
	// summary: Connect your own Drive to a share, or save a new login
	// description: As the repository Drive's.
	// consumes:
	// - application/json
	// produces:
	// - application/json
	// parameters:
	// - name: body
	//   in: body
	//   schema:
	//     "$ref": "#/definitions/DriveStorageOption"
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	//   "422":
	//     "$ref": "#/responses/validationError"
	if !driveStorageByPerson(ctx) {
		return
	}
	v, err := anorak_service.ConnectDriveStorage(ctx, ctx.Doer, apiDrive(ctx), driveStorageInput(web.GetForm[*api.DriveStorageOption](ctx)))
	if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, apiDriveStorage(v))
}

// DisconnectDriveStorage switches a Drive back to this server
func DisconnectDriveStorage(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/storage repository repoDisconnectDriveStorage
	// ---
	// summary: Switch the repository's Drive back to this server
	// description: Answers at once with state copying_back while the share's files are copied into Anorak in the background, the Drive read-only meanwhile; GET answers 200 with kind "server" once it is done, or state copy_stopped (retry or cancel). The share is left as it is; its empty folders aren't copied. Refused while a copy runs or is stopped.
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
	//   "202":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"

	// swagger:operation DELETE /user/drive/storage user userDisconnectDriveStorage
	// ---
	// summary: Switch your own Drive back to this server
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "202":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	if !driveStorageByPerson(ctx) {
		return
	}
	v, err := anorak_service.DisconnectDriveStorage(ctx, ctx.Doer, apiDrive(ctx))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.APIErrorNotFound("This Drive is on this server.")
		return
	} else if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusAccepted, apiDriveStorage(v))
}

// RetryDriveCopy goes on with a stopped copy
func RetryDriveCopy(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/storage/copy/retry repository repoRetryDriveCopy
	// ---
	// summary: Try a stopped copy of the repository's Drive again
	// description: Tries the files that failed again and goes on; GET follows it as before.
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
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"

	// swagger:operation POST /user/drive/storage/copy/retry user userRetryDriveCopy
	// ---
	// summary: Try a stopped copy of your own Drive again
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	if !driveStorageByPerson(ctx) {
		return
	}
	v, err := anorak_service.RetryDriveCopy(ctx, ctx.Doer, apiDrive(ctx))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.APIErrorNotFound("This Drive is on this server.")
		return
	} else if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, apiDriveStorage(v))
}

// CancelDriveCopy stops a copy, leaving the Drive where it was
func CancelDriveCopy(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/storage/copy/cancel repository repoCancelDriveCopy
	// ---
	// summary: Cancel a copy of the repository's Drive
	// description: Leaves the Drive where it was. Cancelling a copy onto the share puts it back on this server as before; the files already copied onto the share stay there, counted in left_on_share. Cancelling a copy back leaves it on the share, and the bytes copied so far go.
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
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"

	// swagger:operation POST /user/drive/storage/copy/cancel user userCancelDriveCopy
	// ---
	// summary: Cancel a copy of your own Drive
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	//   "409":
	//     "$ref": "#/responses/conflict"
	if !driveStorageByPerson(ctx) {
		return
	}
	left, err := anorak_service.CancelDriveCopy(ctx, ctx.Doer, apiDrive(ctx))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.APIErrorNotFound("This Drive is on this server.")
		return
	} else if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	v, err := anorak_service.GetDriveStorage(ctx, ctx.Doer, apiDrive(ctx))
	if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	out := apiDriveStorage(v)
	out.LeftOnShare = left
	ctx.JSON(http.StatusOK, out)
}

// DeleteDriveBackup deletes the files kept on this server from before the switch
func DeleteDriveBackup(ctx *context.APIContext) {
	// swagger:operation DELETE /repos/{owner}/{repo}/drive/storage/backup repository repoDeleteDriveBackup
	// ---
	// summary: Delete the repository Drive's files kept from before it moved onto its share
	// description: Deletes them and their earlier versions on this server; their history stays, without its content. Deleted files keep theirs.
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
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation DELETE /user/drive/storage/backup user userDeleteDriveBackup
	// ---
	// summary: Delete your own Drive's files kept from before it moved onto its share
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if !driveStorageByPerson(ctx) {
		return
	}
	v, err := anorak_service.DeleteDriveBackup(ctx, ctx.Doer, apiDrive(ctx))
	if errors.Is(err, anorak_service.ErrDocNotExist) || errors.Is(err, util.ErrNotExist) {
		ctx.APIErrorNotFound(err.Error())
		return
	} else if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, apiDriveStorage(v))
}

// CheckDriveStorage asks a Drive's share again now
func CheckDriveStorage(ctx *context.APIContext) {
	// swagger:operation POST /repos/{owner}/{repo}/drive/storage/check repository repoCheckDriveStorage
	// ---
	// summary: Ask the repository Drive's share again now
	// description: Reads the share's top folder at once, so the answer says whether it can be reached, then checks
	//   the rest of it in the background. Anyone who can read the Drive may ask.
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
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"

	// swagger:operation POST /user/drive/storage/check user userCheckDriveStorage
	// ---
	// summary: Ask your own Drive's share again now
	// description: As the repository Drive's.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/DriveStorage"
	//   "403":
	//     "$ref": "#/responses/forbidden"
	//   "404":
	//     "$ref": "#/responses/notFound"
	if !driveStorageByPerson(ctx) {
		return
	}
	v, err := anorak_service.CheckDriveStorage(ctx, ctx.Doer, apiDrive(ctx))
	if errors.Is(err, anorak_service.ErrDocNotExist) {
		ctx.APIErrorNotFound("This Drive is on this server.")
		return
	} else if err != nil {
		apiDriveStorageError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, apiDriveStorage(v))
}
