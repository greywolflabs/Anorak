// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Where a Drive on a share keeps its files.
const (
	DriveStorageSMB    = "smb"
	DriveStorageFolder = "folder"
)

// Drive storage states.
const (
	DriveStorageOK           = "ok"
	DriveStorageUnreachable  = "unreachable"
	DriveStorageLoginRefused = "login_refused"
	DriveStorageCopyingTo    = "copying_to"
	DriveStorageCopyingBack  = "copying_back"
	DriveStorageCopyStopped  = "copy_stopped"
)

// DriveStorage is a Drive whose files live on a share, a repo's or with RepoID 0 a person's own; a Drive without one
// is on this server. Its password is encrypted with SECRET_KEY and never leaves the server.
type DriveStorage struct {
	ID                int64              `xorm:"pk autoincr"`
	OwnerID           int64              `xorm:"UNIQUE(scope) NOT NULL"` // the repo's, which a transfer moves; the person's for their own
	RepoID            int64              `xorm:"UNIQUE(scope) NOT NULL DEFAULT 0"`
	Kind              string             `xorm:"VARCHAR(8) NOT NULL"`
	Address           string             `xorm:"VARCHAR(1024) NOT NULL"` // smb://host[:port]/share, or the folder's absolute path
	SubFolder         string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"`
	UserName          string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	PasswordEncrypted string             `xorm:"TEXT"`
	ConnectedByID     int64              `xorm:"NOT NULL DEFAULT 0"`
	ConnectedUnix     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	Version           int64              `xorm:"NOT NULL DEFAULT 1"` // bumped on every change; keys the share's sessions
	State             string             `xorm:"VARCHAR(16) NOT NULL DEFAULT 'ok'"`
	LastOKUnix        timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	LastCheckUnix     timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	NextCheckUnix     timeutil.TimeStamp `xorm:"INDEX NOT NULL DEFAULT 0"`
	LastError         string             `xorm:"TEXT"`                              // the detail, for the Drive's storage managers only
	Skipped           string             `xorm:"TEXT"`                              // JSON list of {path, reason}, at most 1000
	TriggerPaused     string             `xorm:"TEXT"`                              // why the share's Drive triggers are paused, "" when they aren't
	WalkNext          string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"` // the folder the background walk resumes at, "" from the top
	WalkFiles         int64              `xorm:"NOT NULL DEFAULT 0"`                // files the walk under way has seen
	CheckFailures     int                `xorm:"NOT NULL DEFAULT 0"`                // checks in a row that couldn't reach the share
	Capped            int64              `xorm:"NOT NULL DEFAULT 0"`                // SHARE_MAX_FILES when the last walk stopped there, else 0
	WalkEmpty         int64              `xorm:"NOT NULL DEFAULT 0"`                // empty folders the walk under way has seen
	EmptyFolders      int64              `xorm:"NOT NULL DEFAULT 0"`                // empty folders the last whole walk saw
	CopyDirection     string             `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"`    // DriveCopy*: which way a copy under way goes
	CopyTotal         int64              `xorm:"NOT NULL DEFAULT 0"`
	CopyDone          int64              `xorm:"NOT NULL DEFAULT 0"`
	CopyFailed        int64              `xorm:"NOT NULL DEFAULT 0"`
	CopyStartedBy     int64              `xorm:"NOT NULL DEFAULT 0"`
	CopyStartedUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	KeepBackup        bool               `xorm:"NOT NULL DEFAULT true"`
	BackupRevID       int64              `xorm:"NOT NULL DEFAULT 0"` // the Drive's highest revision ID when it moved onto the share keeping a backup
	UpdatedUnix       timeutil.TimeStamp `xorm:"updated"`
}

func (*DriveStorage) TableName() string { return "anorak_drive_storage" }

func init() {
	db.RegisterModel(new(DriveStorage))
}

// FilesOnShare reports whether the Drive's files are on its share now: not while they are still being copied there.
func (s *DriveStorage) FilesOnShare() bool { return s != nil && s.CopyDirection != DriveCopyToShare }

// Copying reports whether a copy onto the share or back owns the Drive, running or stopped.
func (s *DriveStorage) Copying() bool {
	return s != nil && (s.State == DriveStorageCopyingTo || s.State == DriveStorageCopyingBack || s.State == DriveStorageCopyStopped)
}

// Scope is the Drive it belongs to.
func (s *DriveStorage) Scope() DocScope { return DocScope{OwnerID: s.OwnerID, RepoID: s.RepoID} }

// GetDriveStorage is the Drive's share, nil when the Drive is on this server.
func GetDriveStorage(ctx context.Context, scope DocScope) (*DriveStorage, error) {
	s := &DriveStorage{}
	has, err := db.GetEngine(ctx).Where(scope.Cond("")).Get(s)
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// InsertDriveStorage connects a Drive to a share.
func InsertDriveStorage(ctx context.Context, s *DriveStorage) error {
	return db.Insert(ctx, s)
}

// UpdateDriveStorageLogin saves a new login and who saved it (the share's pipelines now start as them), bumping the
// version so the share's sessions log in again.
func UpdateDriveStorageLogin(ctx context.Context, s *DriveStorage) error {
	s.Version++
	_, err := db.GetEngine(ctx).ID(s.ID).Cols("user_name", "password_encrypted", "connected_by_id", "trigger_paused", "version", "state", "last_ok_unix", "last_check_unix", "last_error", "updated_unix").Update(s)
	return err
}

// DeleteDriveStorage puts a Drive back on this server; nothing on the share changes.
func DeleteDriveStorage(ctx context.Context, id int64) error {
	if _, err := db.GetEngine(ctx).Where("storage_id = ?", id).Delete(new(DriveShareChange)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).ID(id).Delete(new(DriveStorage))
	return err
}

// HasDriveFiles reports whether the Drive has any file, also in Deleted files; artifacts don't count.
func HasDriveFiles(ctx context.Context, scope DocScope) (bool, error) {
	return db.GetEngine(ctx).Where(scope.Cond("")).In("kind", docs.KindDoc, docs.KindBin).Exist(new(Doc))
}

// CountDriveFiles counts the Drive's files and its Deleted files; artifacts don't count.
func CountDriveFiles(ctx context.Context, scope DocScope) (files, bin int64, err error) {
	if files, err = db.GetEngine(ctx).Where(scope.Cond("").And(builder.Eq{"kind": docs.KindDoc})).Count(new(Doc)); err != nil {
		return 0, 0, err
	}
	bin, err = db.GetEngine(ctx).Where(scope.Cond("").And(builder.Eq{"kind": docs.KindBin})).Count(new(Doc))
	return files, bin, err
}

// UpdateDriveStorageCols saves some of a Drive storage row's columns, unless its login changed since it was read.
func UpdateDriveStorageCols(ctx context.Context, s *DriveStorage, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).ID(s.ID).Where("version = ?", s.Version).Cols(cols...).NoAutoTime().Update(s)
	return n > 0, err
}

// ListDriveStoragesDue lists the Drives on shares whose background check is due, the longest waiting first.
func ListDriveStoragesDue(ctx context.Context, now timeutil.TimeStamp, limit int) ([]*DriveStorage, error) {
	var list []*DriveStorage
	return list, db.GetEngine(ctx).Where("next_check_unix <= ?", now).
		In("state", DriveStorageOK, DriveStorageUnreachable, DriveStorageLoginRefused).
		Asc("next_check_unix", "id").Limit(limit).Find(&list)
}

// SetDriveStorageTriggerPaused says why the Drive's share starts no pipelines, "" when it does again.
func SetDriveStorageTriggerPaused(ctx context.Context, scope DocScope, why string) error {
	_, err := db.GetEngine(ctx).Where(scope.Cond("")).Cols("trigger_paused").NoAutoTime().Update(&DriveStorage{TriggerPaused: why})
	return err
}

// HasKeptDriveFiles reports whether the Drive keeps any file's bytes on this server, also in Deleted files: a Drive on
// a share keeps none until Anorak writes there, its rows being only a mirror of the share.
func HasKeptDriveFiles(ctx context.Context, scope DocScope) (bool, error) {
	return db.GetEngine(ctx).Table("anorak_doc_revision").Join("INNER", "anorak_doc", "anorak_doc.id = anorak_doc_revision.doc_id").
		Where(scope.Cond("anorak_doc").And(builder.In("anorak_doc.kind", docs.KindDoc, docs.KindBin), builder.Neq{"anorak_doc_revision.content": DocContentOnShare})).
		Exist()
}

// DeleteDriveFileRows deletes the rows of a Drive's files and Deleted files, not its artifacts, with their revisions and
// texts, and marks their search rows deleted: a share's mirror when the Drive switches back. Callers check first that
// no revision keeps a blob (HasKeptDriveFiles).
func DeleteDriveFileRows(ctx context.Context, scope DocScope) error {
	ids := builder.Select("id").From("anorak_doc").Where(scope.Cond("").And(builder.In("kind", docs.KindDoc, docs.KindBin)))
	if err := deleteDocTexts(ctx, builder.In("revision_id", builder.Select("id").From("anorak_doc_revision").Where(builder.In("doc_id", ids)))); err != nil {
		return err
	}
	if err := markDocSearchDeleted(ctx, builder.In("doc_id", ids)); err != nil {
		return err
	}
	if _, err := db.GetEngine(ctx).Where(builder.In("doc_id", ids)).Delete(new(DocRevision)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(scope.Cond("").And(builder.In("kind", docs.KindDoc, docs.KindBin))).Delete(new(Doc))
	return err
}

// GetDriveStorageByID is a Drive's share by its row, nil when it is gone.
func GetDriveStorageByID(ctx context.Context, id int64) (*DriveStorage, error) {
	s := &DriveStorage{}
	has, err := db.GetEngine(ctx).ID(id).Get(s)
	if err != nil || !has {
		return nil, err
	}
	return s, nil
}

// ListDriveStoragesToResume lists the Drives a copy job has work for: a copy under way, or a backup to delete.
func ListDriveStoragesToResume(ctx context.Context) ([]*DriveStorage, error) {
	var list []*DriveStorage
	return list, db.GetEngine(ctx).Where(builder.In("state", DriveStorageCopyingTo, DriveStorageCopyingBack).
		Or(builder.Eq{"keep_backup": false}.And(builder.Gt{"backup_rev_id": 0}))).Asc("id").Find(&list)
}
