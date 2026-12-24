// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/globallock"
	secret_module "gitea.dev/modules/secret"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/driveplace"
)

// Where a Drive keeps its files: this server, a Samba share,
// or a folder on the server; docs/anorak/design.md "Docs and artifacts".

const (
	driveStorageServer = "server"
	driveTestPassTTL   = 10 * time.Minute
	driveCheckInterval = 5 * time.Minute
)

var (
	errDriveOtherShare = util.NewAlreadyExistErrorf("To use another share, switch this Drive back to This server first.")
	errDriveNoTestPass = util.NewAlreadyExistErrorf("Test the connection first: connecting needs a test of the same settings that passed in the last 10 minutes.")
	errDriveFolderMgr  = util.NewPermissionDeniedErrorf("Set by a site admin: only site admins can change a Drive on a folder on the server.")
	errDriveSMBMgr     = util.NewPermissionDeniedErrorf("Only the repository's admins can change where its Drive's files live.")
	errDriveSMBOff     = util.NewPermissionDeniedErrorf("A site admin turned off Drives on Samba shares, so a new one can't be connected.")
	errDriveFolderOff  = util.NewPermissionDeniedErrorf("A site admin turned off Drives on a folder on the server, so a new one can't be connected.")

	driveTestPassNow    = time.Now // for tests of the pass expiring
	driveProtectedPaths = driveplace.ProtectedPaths
	openTestPlace       = driveplace.Open
)

// DriveStorageInput is the Storage form: a Samba share's address, folder and login, or a folder on the server.
type DriveStorageInput struct {
	Kind      string
	Address   string
	SubFolder string
	UserName  string
	Password  string // empty when editing keeps the saved one

	DeleteBackup bool // a Drive with files: delete its copies here once every file is on the share, rather than keep them
}

// DriveStorageView is where a Drive's files live, as the reader may see it.
type DriveStorageView struct {
	Kind      string // "server", "smb" or "folder"
	Address   string // a folder on the server's path for site admins only
	SubFolder string
	UserName  string // for those who can change the storage only
	State     string
	LastOK    time.Time
	LastCheck time.Time
	NextCheck time.Time
	Message   string // why the share can't be used: the detail for managers, the plain text for readers
	Reason    string // that, in a few words for every reader: a ShareReason
	CanManage bool

	Skipped       []ShareSkip // names on the share the Drive doesn't show
	Capped        int64       // SHARE_MAX_FILES when the last check stopped there: only that many files are searched
	TriggerPaused string      // for managers: why changes on the share start no pipelines
	EmptyFolders  int64       // empty folders on the share, as the last whole check saw them

	Copy   *DriveCopyView            // a copy onto the share or back, running or stopped
	Backup *anorak_model.DriveBackup // for managers: files kept here from before the switch
}

// DriveCopyView is a copy of the Drive's files onto its share or back, as the Drive tab shows it.
type DriveCopyView struct {
	Back      bool // back to this server
	Stopped   bool
	Total     int64
	Done      int64
	Failed    int64
	StartedBy *user_model.User
	Started   time.Time
	Reason    string // why the first file that failed did, in words any reader may see
}

// Percent is how far the copy is, for its bar.
func (c *DriveCopyView) Percent() int64 {
	if c.Total <= 0 {
		return 0
	}
	return c.Done * 100 / c.Total
}

// Where is the share's address with the folder in it, or the folder on the server; "" when the reader may not see it.
func (v *DriveStorageView) Where() string {
	if v.SubFolder != "" {
		return v.Address + "/" + v.SubFolder
	}
	return v.Address
}

// CheckedJustNow says the last check was under a minute ago, worded "just now".
func (v *DriveStorageView) CheckedJustNow() bool { return time.Since(v.LastCheck) < time.Minute }

// ShareReason is why a share can't be read, in a few plain words any reader may see: "timeout", "refused", "no_host",
// "not_allowed", "login", "error" or "down".
func ShareReason(err error) string {
	if shareErr, ok := errors.AsType[*ShareError](err); ok {
		err = shareErr.Err // its own text is only the plain message
	}
	kind, detail := driveplace.Kind(err), strings.ToLower(err.Error())
	switch {
	case kind == driveplace.ErrLoginRefused:
		return "login"
	case kind != driveplace.ErrUnreachable:
		return "error"
	}
	return unreachableReason(detail)
}

func unreachableReason(detail string) string {
	switch {
	case strings.Contains(detail, "isn't allowed"):
		return "not_allowed"
	case strings.Contains(detail, "in time"), strings.Contains(detail, "too long"), strings.Contains(detail, "timeout"), strings.Contains(detail, "timed out"):
		return "timeout"
	case strings.Contains(detail, "connection refused"):
		return "refused"
	case strings.Contains(detail, "no such host"):
		return "no_host"
	}
	return "down"
}

// CanManageDriveStorage reports whether doer may connect, edit or switch back the Drive's storage of this kind. A
// Samba share: the repo's admins (so org owners) and site admins, or the person and site admins for their own Drive.
// A folder on the server: site admins only.
func CanManageDriveStorage(ctx context.Context, doer *user_model.User, d Drive, kind string) (bool, error) {
	switch {
	case doer == nil || !doer.IsActive || doer.ProhibitLogin:
		return false, nil
	case doer.IsAdmin:
		return kind == anorak_model.DriveStorageSMB || kind == anorak_model.DriveStorageFolder, nil
	case kind != anorak_model.DriveStorageSMB:
		return false, nil
	case d.Person != nil:
		return d.Person.ID == doer.ID, nil
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, d.Repo, doer)
	if err != nil {
		return false, err
	}
	return perm.IsAdmin(), nil
}

// GetDriveStorage is where the Drive's files live, for anyone who can read the Drive.
func GetDriveStorage(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageView, error) {
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil {
		return nil, err
	}
	if row == nil {
		smb, err := CanManageDriveStorage(ctx, doer, d, anorak_model.DriveStorageSMB)
		if err != nil {
			return nil, err
		}
		folder, err := CanManageDriveStorage(ctx, doer, d, anorak_model.DriveStorageFolder)
		return &DriveStorageView{Kind: driveStorageServer, CanManage: smb || folder}, err
	}
	manage, err := CanManageDriveStorage(ctx, doer, d, row.Kind)
	if err != nil {
		return nil, err
	}
	v := &DriveStorageView{
		Kind: row.Kind, Address: row.Address, SubFolder: row.SubFolder, State: row.State, CanManage: manage,
		LastOK: unixTime(row.LastOKUnix), LastCheck: unixTime(row.LastCheckUnix), NextCheck: unixTime(row.NextCheckUnix),
		Skipped: DriveShareSkipped(row), Capped: row.Capped, EmptyFolders: row.EmptyFolders,
	}
	if row.Copying() {
		if v.Copy, err = driveCopyView(ctx, row); err != nil {
			return nil, err
		}
	}
	if manage && row.BackupRevID > 0 && row.KeepBackup {
		b, err := anorak_model.GetDriveBackup(ctx, d.Scope(), row.BackupRevID)
		if err != nil {
			return nil, err
		}
		if b.Files > 0 {
			v.Backup = &b
		}
	}
	if row.Kind == anorak_model.DriveStorageFolder && (doer == nil || !doer.IsAdmin) {
		v.Address = "" // a path on the server's disk is the site admins' business
	}
	if manage {
		v.UserName, v.TriggerPaused = row.UserName, row.TriggerPaused
	}
	switch row.State {
	case anorak_model.DriveStorageUnreachable:
		v.Message = util.Iif(manage, row.LastError, driveplace.Message(driveplace.ErrUnreachable))
		v.Reason = unreachableReason(strings.ToLower(row.LastError))
	case anorak_model.DriveStorageLoginRefused:
		v.Message = util.Iif(manage, row.LastError, driveplace.Message(driveplace.ErrLoginRefused))
		v.Reason = "login"
	}
	return v, nil
}

// DriveStorageForm is what the Storage form needs beyond the view: who may pick each kind, the site's switches and
// the Drive's files.
type DriveStorageForm struct {
	CanSMB, CanFolder bool  // doer may connect or change this kind
	SMBOn, FolderOn   bool  // the site lets new Drives connect to this kind
	Files, BinFiles   int64 // the Drive's files and Deleted files
	Size              int64 // what they take: their latest versions
	BackSize          int64 // what the Drive would keep on this server once switched back
	Limit             int64 // the Drive's limit on this server, -1 for none: switching back may go over it
}

// Copied is how many files a copy takes: the Drive's files and its Deleted files, which move with it.
func (f *DriveStorageForm) Copied() int64 { return f.Files + f.BinFiles }

// OverLimit reports whether the Drive, back on this server, would be over its limit there.
func (f *DriveStorageForm) OverLimit() bool { return f.Limit >= 0 && f.BackSize > f.Limit }

// GetDriveStorageForm fills the Storage form for doer.
func GetDriveStorageForm(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageForm, error) {
	f := &DriveStorageForm{
		SMBOn:    setting.Config().AnorakDrive.SharesSMB.Value(ctx),
		FolderOn: setting.Config().AnorakDrive.SharesFolder.Value(ctx),
	}
	var err error
	if f.CanSMB, err = CanManageDriveStorage(ctx, doer, d, anorak_model.DriveStorageSMB); err != nil {
		return nil, err
	}
	if f.CanFolder, err = CanManageDriveStorage(ctx, doer, d, anorak_model.DriveStorageFolder); err != nil {
		return nil, err
	}
	if !f.CanSMB && !f.CanFolder {
		return f, nil
	}
	if f.Files, f.BinFiles, err = anorak_model.CountDriveFiles(ctx, d.Scope()); err != nil {
		return nil, err
	}
	if f.Size, err = anorak_model.SumDriveFileSizes(ctx, d.Scope()); err != nil {
		return nil, err
	}
	kept, err := anorak_model.SumDocRevisionSizes(ctx, d.Scope(), docs.KindDoc)
	if err != nil {
		return nil, err
	}
	shareOnly, err := anorak_model.SumDriveShareOnlySizes(ctx, d.Scope())
	if err != nil {
		return nil, err
	}
	f.BackSize = kept + shareOnly
	site := siteDriveLimits(ctx, d, docs.KindDoc)
	limits, err := driveOverride(ctx, d, docs.KindDoc, site)
	f.Limit = limits.Space
	return f, err
}

func driveCopyView(ctx context.Context, row *anorak_model.DriveStorage) (*DriveCopyView, error) {
	c := &DriveCopyView{
		Back: row.CopyDirection == anorak_model.DriveCopyBack, Stopped: row.State == anorak_model.DriveStorageCopyStopped,
		Total: row.CopyTotal, Done: row.CopyDone, Failed: row.CopyFailed, Started: unixTime(row.CopyStartedUnix),
	}
	u, err := user_model.GetUserByID(ctx, row.CopyStartedBy)
	if user_model.IsErrUserNotExist(err) {
		u = user_model.NewGhostUser()
	} else if err != nil {
		return nil, err
	}
	c.StartedBy = u
	if c.Stopped {
		if c.Reason, err = anorak_model.FirstDriveCopyError(ctx, row.ID); err != nil {
			return nil, err
		}
		c.Reason = cmp.Or(c.Reason, row.LastError)
	}
	return c, nil
}

func unixTime(t timeutil.TimeStamp) time.Time {
	if t == 0 {
		return time.Time{}
	}
	return t.AsTime()
}

// driveTarget is a Storage form's settings, checked and normalized.
type driveTarget struct {
	kind, address, subFolder, user, password string
	smb                                      driveplace.SMBAddress
}

func normalizeDriveTarget(in DriveStorageInput) (driveTarget, error) {
	switch in.Kind {
	case anorak_model.DriveStorageSMB:
		a, err := driveplace.ParseSMBAddress(in.Address, in.SubFolder)
		if err != nil {
			return driveTarget{}, err
		}
		user := strings.TrimSpace(in.UserName)
		if len(user) > 255 || len(in.Password) > 1024 {
			return driveTarget{}, util.NewInvalidArgumentErrorf("The user name or password is too long.")
		}
		return driveTarget{kind: in.Kind, address: a.String(), subFolder: a.Folder, user: user, password: in.Password, smb: a}, nil
	case anorak_model.DriveStorageFolder:
		dir := strings.TrimSpace(in.Address)
		if sub := strings.Trim(strings.TrimSpace(in.SubFolder), "/"); sub != "" {
			dir += "/" + sub
		}
		for seg := range strings.SplitSeq(filepath.ToSlash(dir), "/") {
			if seg == ".." {
				return driveTarget{}, util.NewInvalidArgumentErrorf(`A folder can't contain "..".`)
			}
		}
		if !filepath.IsAbs(dir) {
			return driveTarget{}, util.NewInvalidArgumentErrorf("The folder must be an absolute path, such as /mnt/nas/team-docs.")
		}
		if len(dir) > 1024 {
			return driveTarget{}, util.NewInvalidArgumentErrorf("The folder's path is too long.")
		}
		return driveTarget{kind: in.Kind, address: filepath.Clean(dir)}, nil
	}
	return driveTarget{}, util.NewInvalidArgumentErrorf(`Pick where the files live: "smb" for a Samba share or "folder" for a folder on the server.`)
}

func (t driveTarget) sameShare(row *anorak_model.DriveStorage) bool {
	return row != nil && row.Kind == t.kind && row.Address == t.address && row.SubFolder == t.subFolder
}

func (t driveTarget) config() driveplace.Config {
	return driveplace.Config{
		Kind:      t.kind,
		SMB:       driveplace.SMBConfig{Address: t.smb, User: t.user, Password: t.password},
		Folder:    t.address,
		Protected: driveProtectedPaths(),
	}
}

// prepareDriveTarget checks the settings and who may use them, and takes the saved password when editing the login
// of the share the Drive is on leaves it empty. A new share needs its kind's site switch on; editing the login of the
// connected one doesn't, so a connected Drive can be kept working.
func prepareDriveTarget(ctx context.Context, doer *user_model.User, d Drive, in DriveStorageInput) (driveTarget, *anorak_model.DriveStorage, error) {
	t, err := normalizeDriveTarget(in)
	if err != nil {
		return t, nil, err
	}
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil {
		return t, nil, err
	}
	kind := t.kind
	if row != nil {
		kind = row.Kind
	}
	if ok, err := CanManageDriveStorage(ctx, doer, d, kind); err != nil {
		return t, nil, err
	} else if !ok {
		return t, nil, util.Iif(kind == anorak_model.DriveStorageFolder, errDriveFolderMgr, errDriveSMBMgr)
	}
	switch {
	case row != nil && !t.sameShare(row):
		return t, nil, errDriveOtherShare
	case row == nil && t.kind == anorak_model.DriveStorageSMB && !setting.Config().AnorakDrive.SharesSMB.Value(ctx):
		return t, nil, errDriveSMBOff
	case row == nil && t.kind == anorak_model.DriveStorageFolder && !setting.Config().AnorakDrive.SharesFolder.Value(ctx):
		return t, nil, errDriveFolderOff
	}
	if t.kind == anorak_model.DriveStorageFolder {
		if _, err := driveplace.CheckFolder(t.address, driveProtectedPaths()); err != nil {
			return t, nil, err
		}
	}
	if row != nil && t.kind == anorak_model.DriveStorageSMB && t.password == "" && row.PasswordEncrypted != "" {
		if t.password, err = secret_module.DecryptSecret(setting.SecretKey, row.PasswordEncrypted); err != nil {
			return t, nil, err
		}
	}
	return t, row, nil
}

// driveTestPassKey and driveTestPassMAC bind a passed test to the person, the Drive, its storage row as it was (ID
// and version, 0 for a new connection) and the exact settings and password, without keeping the password.
func driveTestPassKey(doer *user_model.User, d Drive) string {
	s := d.Scope()
	return "anorak_drive_test_pass:" + strconv.FormatInt(doer.ID, 10) + ":" + strconv.FormatInt(s.RepoID, 10) + ":" + strconv.FormatInt(s.OwnerID, 10)
}

func driveTestPassMAC(doer *user_model.User, d Drive, row *anorak_model.DriveStorage, t driveTarget) string {
	var rowID, version int64
	if row != nil {
		rowID, version = row.ID, row.Version
	}
	m := hmac.New(sha256.New, []byte(setting.SecretKey))
	for _, part := range []string{driveTestPassKey(doer, d), strconv.FormatInt(rowID, 10), strconv.FormatInt(version, 10), t.kind, t.address, t.subFolder, t.user, t.password} {
		m.Write([]byte(strconv.Itoa(len(part)) + ":" + part)) // length-prefixed, so no two inputs read the same
	}
	return hex.EncodeToString(m.Sum(nil))
}

// DriveStorageTest is how a test of the Storage form's settings went, and where it looked.
type DriveStorageTest struct {
	driveplace.TestResult
	Kind  string
	Where string // the share's address with its folder, or the folder on the server

	Clashes    []DriveClash // for a Drive with files, the first names the share has already
	ClashCount int          // all of them
}

// DriveClash is a file whose name the share has already: Anorak's copy is saved under As.
type DriveClash struct {
	Name string `json:"name"`
	As   string `json:"as"`
}

const driveClashesShown = 5

// TestDriveStorage tries the settings without saving them; a full pass (reached and can write) is remembered for 10
// minutes for this person, this Drive and these exact settings.
func TestDriveStorage(ctx context.Context, doer *user_model.User, d Drive, in DriveStorageInput) (*DriveStorageTest, error) {
	t, row, err := prepareDriveTarget(ctx, doer, d, in)
	if err != nil {
		return nil, err
	}
	out := &DriveStorageTest{Kind: t.kind, Where: t.address}
	if t.subFolder != "" {
		out.Where += "/" + t.subFolder
	}
	p, err := openTestPlace(ctx, driveplace.Key{}, t.config())
	if err != nil {
		out.TestResult = driveplace.TestResult{Free: -1, Err: err}
		return out, nil
	}
	defer p.Close()
	out.TestResult = driveplace.Test(ctx, p)
	if out.Reached && out.CanWrite && row == nil {
		if out.Clashes, out.ClashCount, err = dryRunClashes(ctx, d, p); err != nil {
			out.TestResult = driveplace.TestResult{Free: -1, Err: err}
			return out, nil
		}
	}
	if out.Reached && out.CanWrite {
		// one entry per tested settings, so a slow older test can't replace a newer pass
		if err := cache.GetCache().Put(driveTestPassSlot(doer, d, row, t), strconv.FormatInt(driveTestPassNow().Unix(), 10), int64(driveTestPassTTL.Seconds())); err != nil {
			return out, err
		}
	}
	return out, nil
}

// hasDriveTestPass reports whether doer passed a test of exactly these settings on this Drive in the last 10 minutes.
func hasDriveTestPass(doer *user_model.User, d Drive, row *anorak_model.DriveStorage, t driveTarget) bool {
	got, ok := cache.GetCache().Get(driveTestPassSlot(doer, d, row, t))
	if !ok {
		return false
	}
	unix, err := strconv.ParseInt(got, 10, 64)
	return err == nil && driveTestPassNow().Sub(time.Unix(unix, 0)) <= driveTestPassTTL
}

func driveTestPassSlot(doer *user_model.User, d Drive, row *anorak_model.DriveStorage, t driveTarget) string {
	return driveTestPassKey(doer, d) + ":" + driveTestPassMAC(doer, d, row, t)
}

// ConnectDriveStorage puts the Drive on a share, or saves a new login for the share it is on, after a matching test
// passed. A Drive with files is copied there in the background, read-only meanwhile.
func ConnectDriveStorage(ctx context.Context, doer *user_model.User, d Drive, in DriveStorageInput) (*DriveStorageView, error) {
	var copyID int64
	err := globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		t, row, err := prepareDriveTarget(ctx, doer, d, in)
		if err != nil {
			return err
		} else if row.Copying() {
			return errDriveCopyBusy
		}
		if !hasDriveTestPass(doer, d, row, t) { // row re-read under the lock: a login saved since the test voids it
			return errDriveNoTestPass
		}
		slot := driveTestPassSlot(doer, d, row, t)
		encrypted := ""
		if t.password != "" {
			if encrypted, err = secret_module.EncryptSecret(setting.SecretKey, t.password); err != nil {
				return err
			}
		}
		now := timeutil.TimeStampNow()
		if row != nil {
			row.UserName, row.PasswordEncrypted, row.ConnectedByID, row.TriggerPaused = t.user, encrypted, doer.ID, ""
			row.State, row.LastOKUnix, row.LastCheckUnix, row.LastError = anorak_model.DriveStorageOK, now, now, ""
			err = anorak_model.UpdateDriveStorageLogin(ctx, row)
		} else {
			err = db.WithTx(ctx, func(ctx context.Context) error {
				row := &anorak_model.DriveStorage{
					OwnerID: d.ownerID(), RepoID: d.repoID(), Kind: t.kind, Address: t.address, SubFolder: t.subFolder,
					UserName: t.user, PasswordEncrypted: encrypted, ConnectedByID: doer.ID, ConnectedUnix: now, Version: 1,
					State: anorak_model.DriveStorageOK, LastOKUnix: now, LastCheckUnix: now, NextCheckUnix: now.AddDuration(driveCheckInterval),
					KeepBackup: !in.DeleteBackup,
				}
				files, err := driveCopiesToShare(ctx, d.Scope())
				if err != nil {
					return err
				}
				if len(files) > 0 { // read-only until every file is on the share
					row.State, row.CopyDirection, row.CopyTotal = anorak_model.DriveStorageCopyingTo, anorak_model.DriveCopyToShare, int64(len(files))
					row.CopyStartedBy, row.CopyStartedUnix = doer.ID, now
				}
				if err := anorak_model.InsertDriveStorage(ctx, row); err != nil {
					return err
				}
				for _, c := range files {
					c.StorageID = row.ID
				}
				if len(files) > 0 {
					copyID = row.ID
				}
				return anorak_model.InsertDriveCopies(ctx, files)
			})
		}
		if err == nil {
			_ = cache.GetCache().Delete(slot) // one connect per test
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if copyID != 0 {
		pushDriveCopy(copyID)
	}
	return GetDriveStorage(ctx, doer, d)
}

// driveCopiesToShare lists the copy of a Drive's files onto its share: each file from its latest revision, and each
// Deleted file as copied already, since it moves as a row with its kept versions.
func driveCopiesToShare(ctx context.Context, scope anorak_model.DocScope) ([]*anorak_model.DriveCopy, error) {
	list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: scope, Kind: docs.KindDoc})
	if err != nil {
		return nil, err
	}
	bin, err := anorak_model.ListBinDocs(ctx, scope)
	if err != nil {
		return nil, err
	}
	out := make([]*anorak_model.DriveCopy, 0, len(list)+len(bin))
	for _, doc := range append(list, bin...) {
		c := &anorak_model.DriveCopy{
			Direction: anorak_model.DriveCopyToShare, DocID: doc.ID, RevisionID: doc.LatestRevisionID,
			SourcePath: doc.Path().String(), State: anorak_model.DriveCopyPending,
		}
		if doc.Kind == docs.KindBin {
			c.State = anorak_model.DriveCopyVerified
		}
		out = append(out, c)
	}
	return out, nil
}

// manageDriveStorage reads the Drive's share under its lock and checks doer may change it.
func manageDriveStorage(ctx context.Context, doer *user_model.User, d Drive) (*anorak_model.DriveStorage, error) {
	row, err := anorak_model.GetDriveStorage(ctx, d.Scope())
	if err != nil {
		return nil, err
	} else if row == nil {
		return nil, ErrDocNotExist
	}
	if ok, err := CanManageDriveStorage(ctx, doer, d, row.Kind); err != nil {
		return nil, err
	} else if !ok {
		return nil, util.Iif(row.Kind == anorak_model.DriveStorageFolder, errDriveFolderMgr, errDriveSMBMgr)
	}
	return row, nil
}

// DisconnectDriveStorage switches the Drive back to this server: its files are copied back in the background, the Drive
// read-only meanwhile, and the share is left as it is.
func DisconnectDriveStorage(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageView, error) {
	var id int64
	err := globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		row, err := manageDriveStorage(ctx, doer, d)
		if err != nil {
			return err
		} else if row.Copying() {
			return errDriveCopyBusy
		}
		if err := settleDriveShare(ctx, d, row); err != nil {
			return err
		}
		files, bin, err := anorak_model.CountDriveFiles(ctx, d.Scope())
		if err != nil {
			return err
		}
		row.State, row.CopyDirection, row.CopyTotal, row.CopyDone, row.CopyFailed = anorak_model.DriveStorageCopyingBack, anorak_model.DriveCopyBack, files+bin, 0, 0
		row.CopyStartedBy, row.CopyStartedUnix, row.LastError = doer.ID, timeutil.TimeStampNow(), ""
		if ok, err := anorak_model.UpdateDriveStorageCols(ctx, row, "state", "copy_direction", "copy_total", "copy_done", "copy_failed",
			"copy_started_by", "copy_started_unix", "last_error"); err != nil {
			return err
		} else if !ok {
			return ErrDriveStorageChanged
		}
		id = row.ID
		return nil
	})
	if err != nil {
		return nil, err
	}
	pushDriveCopy(id)
	return GetDriveStorage(ctx, doer, d)
}

// RetryDriveCopy goes on with a stopped copy, trying its failed files again.
func RetryDriveCopy(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageView, error) {
	var id int64
	err := globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		row, err := manageDriveStorage(ctx, doer, d)
		if err != nil {
			return err
		} else if row.State != anorak_model.DriveStorageCopyStopped {
			return errDriveCopyNone
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			if err := anorak_model.RetryDriveCopies(ctx, row.ID); err != nil {
				return err
			}
			row.State = util.Iif(row.CopyDirection == anorak_model.DriveCopyBack, anorak_model.DriveStorageCopyingBack, anorak_model.DriveStorageCopyingTo)
			row.CopyFailed, row.LastError = 0, ""
			if ok, err := anorak_model.UpdateDriveStorageCols(ctx, row, "state", "copy_failed", "last_error"); err != nil {
				return err
			} else if !ok {
				return ErrDriveStorageChanged
			}
			id = row.ID
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	pushDriveCopy(id)
	return GetDriveStorage(ctx, doer, d)
}

// CancelDriveCopy stops a copy and leaves the Drive where it was: on this server when it was being copied onto the
// share, whose files already copied stay there (it answers how many), or on the share when it was coming back, whose
// bytes copied so far go.
func CancelDriveCopy(ctx context.Context, doer *user_model.User, d Drive) (leftOnShare int64, err error) {
	var blobs []string
	var forget int64
	err = globallock.LockAndDo(ctx, d.Scope().LockKey(), func(ctx context.Context) error {
		row, err := manageDriveStorage(ctx, doer, d)
		if err != nil {
			return err
		} else if !row.Copying() {
			return errDriveCopyNone
		}
		return db.WithTx(ctx, func(ctx context.Context) error {
			if row.CopyDirection == anorak_model.DriveCopyToShare {
				if leftOnShare, err = anorak_model.CountDriveCopiesWritten(ctx, row.ID); err != nil {
					return err
				}
			}
			if blobs, err = anorak_model.DeleteDriveCopies(ctx, row.ID); err != nil {
				return err
			}
			if row.CopyDirection == anorak_model.DriveCopyToShare {
				forget = row.ID
				return anorak_model.DeleteDriveStorage(ctx, row.ID)
			}
			row.State, row.CopyDirection, row.CopyTotal, row.CopyDone, row.CopyFailed = anorak_model.DriveStorageOK, "", 0, 0, 0
			row.NextCheckUnix, row.LastError = timeutil.TimeStampNow(), ""
			if ok, err := anorak_model.UpdateDriveStorageCols(ctx, row, "state", "copy_direction", "copy_total", "copy_done", "copy_failed",
				"next_check_unix", "last_error"); err != nil {
				return err
			} else if !ok {
				return ErrDriveStorageChanged
			}
			return nil
		})
	})
	if err != nil {
		return 0, err
	}
	removeDocBlobsWithNotice(ctx, blobs)
	if forget != 0 {
		driveplace.Forget(forget)
	}
	return leftOnShare, nil
}

// DeleteDriveBackup deletes the files kept on this server from before the Drive moved onto its share, with their
// earlier versions; their History stays, without View or Restore.
func DeleteDriveBackup(ctx context.Context, doer *user_model.User, d Drive) (*DriveStorageView, error) {
	row, err := manageDriveStorage(ctx, doer, d)
	if err != nil {
		return nil, err
	} else if row.Copying() || row.BackupRevID == 0 {
		return nil, errDriveNoBackup
	}
	if err := removeDriveBackup(ctx, d, row.ID); err != nil {
		return nil, err
	}
	return GetDriveStorage(ctx, doer, d)
}

// dryRunClashes is what copying the Drive's files onto the place would rename: every folder of the Drive is listed on
// it once, as the copy will, so the count is the whole Drive's.
func dryRunClashes(ctx context.Context, d Drive, p driveplace.Place) ([]DriveClash, int, error) {
	list, err := anorak_model.ListDocs(ctx, anorak_model.ListDocsOptions{Scope: d.Scope(), Kind: docs.KindDoc})
	if err != nil || len(list) == 0 {
		return nil, 0, err
	}
	j := &copyJob{place: p, taken: driveTaken(list)}
	spelled := map[string]string{"": ""} // a Drive folder's lower path -> the share's spelling, "\x00" when it has none
	var resolve func(folder string) (string, error)
	resolve = func(folder string) (string, error) {
		lower := strings.ToLower(folder)
		if s, ok := spelled[lower]; ok {
			return s, nil
		}
		parent, err := resolve(docsParent(folder))
		if err != nil {
			return "", err
		}
		out := "\x00"
		if parent != "\x00" {
			entries, err := p.List(ctx, parent)
			if err != nil && driveplace.Kind(err) != driveplace.ErrNotFound {
				return "", err
			}
			base := folder[strings.LastIndex(folder, "/")+1:]
			for _, e := range entries {
				if e.Dir && strings.EqualFold(e.Name, base) {
					out = path.Join(parent, e.Name)
					break
				}
			}
		}
		spelled[lower] = out
		return out, nil
	}
	var clashes []DriveClash
	count := 0
	for _, doc := range list {
		folder, err := resolve(doc.Folder)
		if err != nil {
			return nil, 0, err
		} else if folder == "\x00" {
			continue // a folder the share hasn't: nothing in it to meet
		}
		target, err := j.target(ctx, doc, folder)
		if err != nil {
			return nil, 0, err
		}
		if name := path.Base(target); name != doc.Name {
			count++
			if len(clashes) < driveClashesShown {
				clashes = append(clashes, DriveClash{Name: doc.Name, As: name})
			}
		}
	}
	return clashes, count, nil
}
