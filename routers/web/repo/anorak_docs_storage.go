// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"html/template"
	"net/http"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/driveplace"
	"gitea.dev/services/context"
)

// The Storage form and the Drive tab on a share: where a
// Drive's files live, for its readers, and the form for those who may change it.

// DocsShareDown is the Drive tab's banner for a share that can't be read now.
type DocsShareDown struct {
	Reason string // an anorak_service.ShareReason
	Tried  time.Time
	LastOK time.Time // the last time the share answered: search finds files as they were then
}

func (d *DocsShareDown) TriedJustNow() bool { return time.Since(d.Tried) < time.Minute }

// docsStorageData puts where the Drive's files live on the page, and the Storage form for those who may change it.
func docsStorageData(ctx *context.Context) *anorak_service.DriveStorageView {
	d := docsDrive(ctx)
	v, err := anorak_service.GetDriveStorage(ctx, ctx.Doer, d)
	if err != nil {
		log.Error("GetDriveStorage: %v", err)
		return nil
	}
	ctx.Data["DocsStorage"] = v
	ctx.Data["DocsStorageSiteAdmin"] = ctx.Doer != nil && ctx.Doer.IsAdmin
	ctx.Data["DocsShareCheck"] = docsDurationWords(ctx, setting.AnorakDocs.ShareCheckInterval)
	if ctx.Doer == nil {
		return v
	}
	form, err := anorak_service.GetDriveStorageForm(ctx, ctx.Doer, d)
	if err != nil {
		log.Error("GetDriveStorageForm: %v", err)
		return v
	}
	ctx.Data["DocsStorageForm"] = form
	ctx.Data["DocsStorageShown"] = form.CanSMB || form.CanFolder
	if form.CanFolder {
		ctx.Data["DocsServerName"], ctx.Data["DocsRunUser"] = driveplace.ServerName(), setting.RunUser
	}
	return v
}

// docsShareDown fills the banner of a Drive whose share can't be read: err from this page's listing, else the state
// its last check left.
func docsShareDown(ctx *context.Context, v *anorak_service.DriveStorageView, err error) {
	down := &DocsShareDown{}
	if v != nil {
		down.LastOK = v.LastOK
	}
	switch shareErr, ok := errors.AsType[*anorak_service.ShareError](err); {
	case ok:
		down.Reason, down.Tried = anorak_service.ShareReason(shareErr), time.Now()
	case v != nil && v.Reason != "":
		down.Reason, down.Tried = v.Reason, v.LastCheck
	default:
		return
	}
	ctx.Data["DocsShareDown"] = down
}

// docsDurationWords says a duration in whole hours or minutes, as the footer's "within 5 minutes".
func docsDurationWords(ctx *context.Context, d time.Duration) template.HTML {
	if d >= time.Hour && d%time.Hour == 0 {
		h := int(d / time.Hour)
		return ctx.Locale.TrN(h, "repo.docs.storage.hours_1", "repo.docs.storage.hours_n", h)
	}
	m := max(int(d.Round(time.Minute)/time.Minute), 1)
	return ctx.Locale.TrN(m, "repo.docs.storage.minutes_1", "repo.docs.storage.minutes_n", m)
}

func docsStorageInput(ctx *context.Context) anorak_service.DriveStorageInput {
	return anorak_service.DriveStorageInput{
		Kind: ctx.FormString("kind"), Address: ctx.FormString("address"), SubFolder: ctx.FormString("sub_folder"),
		UserName: ctx.FormString("user_name"), Password: ctx.Req.FormValue("password"),
		DeleteBackup: ctx.FormString("after_copy") == "delete",
	}
}

// docsStorageError answers a refused storage change with the service's own sentence; anything else is a failure.
func docsStorageError(ctx *context.Context, err error) {
	switch {
	case errors.Is(err, util.ErrInvalidArgument), errors.Is(err, util.ErrPermissionDenied), errors.Is(err, util.ErrAlreadyExist):
		ctx.JSONError(err.Error())
	case errors.Is(err, anorak_service.ErrDocNotExist):
		ctx.JSONError(ctx.Locale.TrString("repo.docs.storage.not_on_share"))
	default:
		log.Error("drive storage: %v", err)
		ctx.JSONError(ctx.Locale.TrString("repo.docs.storage.failed"))
	}
}

// docsTestLine is a test's result line: what was reached, or why not.
func docsTestLine(ctx *context.Context, r *anorak_service.DriveStorageTest) template.HTML {
	where := r.Where
	if r.Err != nil || !r.Reached || !r.CanWrite {
		return template.HTML(template.HTMLEscapeString(driveplace.Message(r.Err)))
	}
	files := ctx.Locale.TrN(r.Files, "repo.docs.storage.files_1", "repo.docs.storage.files_n", r.Files)
	if r.Kind == anorak_model.DriveStorageFolder {
		key := "repo.docs.storage.tested_folder"
		switch r.FileSystem {
		case driveplace.FileSystemNFS:
			key = "repo.docs.storage.tested_nfs"
		case driveplace.FileSystemSMB:
			key = "repo.docs.storage.tested_smbfs"
		}
		return ctx.Locale.Tr(key, where, files)
	}
	folders := ctx.Locale.TrN(r.Folders, "repo.docs.storage.folders_1", "repo.docs.storage.folders_n", r.Folders)
	if r.Free < 0 {
		return ctx.Locale.Tr("repo.docs.storage.tested_smb", where, files, folders)
	}
	return ctx.Locale.Tr("repo.docs.storage.tested_smb_free", where, files, folders, util.FormatByteSize(r.Free))
}

// docsClashLine is the small line under "This Drive already has N files": which names the share has already, and what
// Anorak's copies are saved as (mockup screen 2).
func docsClashLine(ctx *context.Context, r *anorak_service.DriveStorageTest) template.HTML {
	if r.ClashCount == 0 {
		return ctx.Locale.Tr("repo.docs.storage.clash_none")
	}
	names, as := make([]string, len(r.Clashes)), make([]string, len(r.Clashes))
	for i, c := range r.Clashes {
		names[i] = c.Name
		as[i] = `<span class="tw-font-mono">` + template.HTMLEscapeString(c.As) + `</span>`
	}
	list := template.HTMLEscapeString(strings.Join(names, ", "))
	if more := r.ClashCount - len(r.Clashes); more > 0 {
		list += string(ctx.Locale.Tr("repo.docs.storage.clash_more", more))
	}
	joined := strings.Join(as, ", ")
	if len(as) > 1 {
		joined = strings.Join(as[:len(as)-1], ", ") + string(ctx.Locale.Tr("repo.docs.storage.clash_and")) + as[len(as)-1]
	}
	return ctx.Locale.TrN(r.ClashCount, "repo.docs.storage.clash_1", "repo.docs.storage.clash_n", r.ClashCount, template.HTML(list), template.HTML(joined)) //nolint:gosec // escaped above
}

// DocsStorageTest tests the Storage form's settings without saving them.
func DocsStorageTest(ctx *context.Context) {
	r, err := anorak_service.TestDriveStorage(ctx, ctx.Doer, docsDrive(ctx), docsStorageInput(ctx))
	if err != nil {
		docsStorageError(ctx, err)
		return
	}
	out := map[string]any{"ok": r.Reached && r.CanWrite && r.Err == nil, "text": docsTestLine(ctx, r), "clashes": docsClashLine(ctx, r)}
	if r.Err != nil { // the tester may change the storage, so the detail is theirs to see
		out["detail"] = r.Err.Error()
	}
	ctx.JSON(http.StatusOK, out)
}

// DocsStorageConnect puts the Drive on a share, or saves a new login for the share it is on.
func DocsStorageConnect(ctx *context.Context) {
	in := docsStorageInput(ctx)
	before, err := anorak_model.GetDriveStorage(ctx, docsDrive(ctx).Scope())
	if err != nil {
		ctx.ServerError("GetDriveStorage", err)
		return
	}
	v, err := anorak_service.ConnectDriveStorage(ctx, ctx.Doer, docsDrive(ctx), in)
	if err != nil {
		docsStorageError(ctx, err)
		return
	}
	if v.Copy == nil { // a copy says so in its own banner
		ctx.Flash.Success(ctx.Locale.TrString(util.Iif(before == nil, "repo.docs.storage.connected", "repo.docs.storage.login_saved")))
	}
	ctx.JSONRedirect(docsLink(ctx, ""))
}

// DocsStorageDisconnect switches the Drive back to this server: its files are copied back, the share left as it is.
func DocsStorageDisconnect(ctx *context.Context) {
	if _, err := anorak_service.DisconnectDriveStorage(ctx, ctx.Doer, docsDrive(ctx)); err != nil {
		docsStorageError(ctx, err)
		return
	}
	ctx.JSONRedirect(docsLink(ctx, ""))
}

// DocsStorageRetry goes on with a stopped copy.
func DocsStorageRetry(ctx *context.Context) {
	if _, err := anorak_service.RetryDriveCopy(ctx, ctx.Doer, docsDrive(ctx)); err != nil {
		docsStorageError(ctx, err)
		return
	}
	ctx.JSONRedirect(docsLink(ctx, ""))
}

// DocsStorageCancel stops a copy, leaving the Drive where it was.
func DocsStorageCancel(ctx *context.Context) {
	left, err := anorak_service.CancelDriveCopy(ctx, ctx.Doer, docsDrive(ctx))
	if err != nil {
		docsStorageError(ctx, err)
		return
	}
	if left > 0 { // said once, here
		ctx.Flash.Info(ctx.Locale.TrN(left, "repo.docs.storage.left_on_share_1", "repo.docs.storage.left_on_share_n", left))
	}
	ctx.JSONRedirect(docsLink(ctx, ""))
}

// DocsStorageBackupDelete deletes the files kept here from before the Drive moved onto its share.
func DocsStorageBackupDelete(ctx *context.Context) {
	if _, err := anorak_service.DeleteDriveBackup(ctx, ctx.Doer, docsDrive(ctx)); err != nil {
		docsStorageError(ctx, err)
		return
	}
	ctx.Flash.Success(ctx.Locale.TrString("repo.docs.storage.backup_deleted"))
	ctx.JSONRedirect(docsLink(ctx, ""))
}

// DocsStorageProgress is a copy's progress, which the Drive tab's banner asks every 5 seconds.
func DocsStorageProgress(ctx *context.Context) {
	v, err := anorak_service.GetDriveStorage(ctx, ctx.Doer, docsDrive(ctx))
	if err != nil {
		ctx.ServerError("GetDriveStorage", err)
		return
	}
	out := map[string]any{"copying": false}
	if c := v.Copy; c != nil {
		out = map[string]any{
			"copying": !c.Stopped, "stopped": c.Stopped, "done": c.Done, "total": c.Total, "percent": c.Percent(),
			"text": ctx.Locale.TrString("repo.docs.storage.copy_count", c.Done, c.Total),
		}
	}
	ctx.JSON(http.StatusOK, out)
}

// DocsStorageCheck reads the share now: Try again on the banner, Check now in the form.
func DocsStorageCheck(ctx *context.Context) {
	if _, err := anorak_service.CheckDriveStorage(ctx, ctx.Doer, docsDrive(ctx)); err != nil {
		docsStorageError(ctx, err)
		return
	}
	folder := ""
	if p, err := docs.NormalizePath(ctx.FormString("folder")); err == nil {
		folder = p.String()
	}
	ctx.JSONRedirect(docsLink(ctx, folder))
}
