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

// Which way a Drive's files are copied.
const (
	DriveCopyToShare = "to_share"
	DriveCopyBack    = "back"
)

// Drive copy file states.
const (
	DriveCopyPending  = "pending"
	DriveCopyCopied   = "copied"
	DriveCopyVerified = "verified"
	DriveCopyFailed   = "failed"
)

// DriveCopy is one file of a Drive being copied onto its share or back to this server. Nothing in the Drive's rows
// changes until every file is verified and the copy cuts over.
type DriveCopy struct {
	ID          int64              `xorm:"pk autoincr"`
	StorageID   int64              `xorm:"UNIQUE(file) NOT NULL"`
	Direction   string             `xorm:"VARCHAR(8) NOT NULL"`
	DocID       int64              `xorm:"UNIQUE(file) NOT NULL"`
	RevisionID  int64              `xorm:"NOT NULL DEFAULT 0"`                // the revision copied
	SourcePath  string             `xorm:"VARCHAR(1024) NOT NULL"`            // the file's path in the Drive
	TargetPath  string             `xorm:"VARCHAR(1024) NOT NULL DEFAULT ''"` // onto the share: its name there; back: the staged blob
	SHA256      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Token       string             `xorm:"TEXT"` // the share file's version written or read
	State       string             `xorm:"VARCHAR(8) NOT NULL DEFAULT 'pending'"`
	Tries       int                `xorm:"NOT NULL DEFAULT 0"`
	Error       string             `xorm:"TEXT"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*DriveCopy) TableName() string { return "anorak_drive_copy" }

func init() {
	db.RegisterModel(new(DriveCopy))
}

// ListDriveCopies lists a copy's files in path order.
func ListDriveCopies(ctx context.Context, storageID int64) ([]*DriveCopy, error) {
	var list []*DriveCopy
	return list, db.GetEngine(ctx).Where("storage_id = ?", storageID).Asc("source_path", "id").Find(&list)
}

// InsertDriveCopies adds files to a copy.
func InsertDriveCopies(ctx context.Context, list []*DriveCopy) error {
	for start := 0; start < len(list); start += 500 {
		if _, err := db.GetEngine(ctx).Insert(list[start:min(start+500, len(list))]); err != nil {
			return err
		}
	}
	return nil
}

// UpdateDriveCopy saves a copy file's columns while the file is still in the copy, reporting whether it was.
func UpdateDriveCopy(ctx context.Context, c *DriveCopy, cols ...string) (bool, error) {
	n, err := db.GetEngine(ctx).ID(c.ID).Cols(cols...).Update(c)
	return n > 0, err
}

// DeleteDriveCopies ends a copy, answering the blobs its files staged back to this server, which the caller removes
// once the transaction commits.
func DeleteDriveCopies(ctx context.Context, storageID int64) ([]string, error) {
	var blobs []string
	if err := db.GetEngine(ctx).Table("anorak_drive_copy").Where(builder.Eq{"storage_id": storageID, "direction": DriveCopyBack}.And(builder.Neq{"target_path": ""})).
		Cols("target_path").Find(&blobs); err != nil {
		return nil, err
	}
	_, err := db.GetEngine(ctx).Where("storage_id = ?", storageID).Delete(new(DriveCopy))
	return blobs, err
}

// CountDriveCopies counts a copy's files in each state.
func CountDriveCopies(ctx context.Context, storageID int64) (map[string]int64, error) {
	var rows []struct {
		State string
		N     int64
	}
	if err := db.GetEngine(ctx).Table("anorak_drive_copy").Select("state, COUNT(*) AS n").Where("storage_id = ?", storageID).GroupBy("state").Find(&rows); err != nil {
		return nil, err
	}
	out := make(map[string]int64, len(rows))
	for _, r := range rows {
		out[r.State] = r.N
	}
	return out, nil
}

// RetryDriveCopies puts a stopped copy's failed files back in line.
func RetryDriveCopies(ctx context.Context, storageID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "state": DriveCopyFailed}).Cols("state", "tries", "error").
		Update(&DriveCopy{State: DriveCopyPending})
	return err
}

// DocBlobRecorded reports whether a revision keeps the blob at path, a copy back to this server staged it, or a write
// to a share waits to record it.
func DocBlobRecorded(ctx context.Context, path string) (bool, error) {
	if has, err := DocRevisionAt(ctx, path); err != nil || has {
		return has, err
	}
	if has, err := DriveShareChangeHoldsBlob(ctx, path); err != nil || has {
		return has, err
	}
	return db.GetEngine(ctx).Where(builder.Eq{"direction": DriveCopyBack, "target_path": path}).Exist(new(DriveCopy))
}

// deleteDriveCopiesOf removes the copies of a Drive's storage rows, with the Drive.
func deleteDriveCopiesOf(ctx context.Context, scope DocScope) error {
	_, err := db.GetEngine(ctx).Where(builder.In("storage_id", builder.Select("id").From("anorak_drive_storage").Where(scope.Cond("")))).Delete(new(DriveCopy))
	return err
}

// DriveBackup is what a Drive moved onto a share keeps of its files from before: their revisions stored on this server.
type DriveBackup struct {
	Files int64
	Size  int64
}

// GetDriveBackup counts the Drive's files with revisions stored here from before it moved onto its share (upTo, the
// highest revision ID then), Deleted files left out.
func GetDriveBackup(ctx context.Context, scope DocScope, upTo int64) (DriveBackup, error) {
	var out DriveBackup
	if upTo <= 0 {
		return out, nil
	}
	cond := scope.Cond("anorak_doc").And(builder.Eq{"anorak_doc.kind": docs.KindDoc}, builder.Lte{"anorak_doc_revision.id": upTo},
		builder.Neq{"anorak_doc_revision.content": DocContentOnShare})
	_, err := db.GetEngine(ctx).Table("anorak_doc_revision").Join("INNER", "anorak_doc", "anorak_doc.id = anorak_doc_revision.doc_id").
		Where(cond).Select("COUNT(DISTINCT anorak_doc.id) AS files, COALESCE(SUM(anorak_doc_revision.size), 0) AS size").Get(&out)
	return out, err
}

// ListDriveBackupRevisions lists those revisions.
func ListDriveBackupRevisions(ctx context.Context, scope DocScope, upTo int64) ([]*DocRevision, error) {
	var list []*DocRevision
	if upTo <= 0 {
		return list, nil
	}
	return list, db.GetEngine(ctx).Table("anorak_doc_revision").Join("INNER", "anorak_doc", "anorak_doc.id = anorak_doc_revision.doc_id").
		Where(scope.Cond("anorak_doc").And(builder.Eq{"anorak_doc.kind": docs.KindDoc}, builder.Lte{"anorak_doc_revision.id": upTo},
			builder.Neq{"anorak_doc_revision.content": DocContentOnShare})).
		Select("anorak_doc_revision.*").Find(&list)
}

// MaxDriveRevisionID is the highest revision ID of the Drive's files and Deleted files.
func MaxDriveRevisionID(ctx context.Context, scope DocScope) (int64, error) {
	var id int64
	_, err := db.GetEngine(ctx).Table("anorak_doc_revision").Join("INNER", "anorak_doc", "anorak_doc.id = anorak_doc_revision.doc_id").
		Where(scope.Cond("anorak_doc").And(builder.In("anorak_doc.kind", docs.KindDoc, docs.KindBin))).
		Select("COALESCE(MAX(anorak_doc_revision.id), 0)").Get(&id)
	return id, err
}

// FirstDriveCopyError is why the copy's first failed file failed, "" when none did.
func FirstDriveCopyError(ctx context.Context, storageID int64) (string, error) {
	c := &DriveCopy{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "state": DriveCopyFailed}).Asc("id").Get(c)
	if err != nil || !has {
		return "", err
	}
	return c.Error, nil
}

// CountDriveCopiesWritten counts the files a copy onto the share wrote there.
func CountDriveCopiesWritten(ctx context.Context, storageID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"storage_id": storageID, "direction": DriveCopyToShare}.
		And(builder.In("state", DriveCopyCopied, DriveCopyVerified), builder.Neq{"target_path": ""})).Count(new(DriveCopy))
}

// SumDriveFileSizes is what the Drive's files and Deleted files take, at their latest versions.
func SumDriveFileSizes(ctx context.Context, scope DocScope) (int64, error) {
	return db.GetEngine(ctx).Where(scope.Cond("").And(builder.In("kind", docs.KindDoc, docs.KindBin))).SumInt(new(Doc), "size")
}

// SumDriveShareOnlySizes is what the Drive's files whose latest version is only on the share take: what copying them
// back adds on this server.
func SumDriveShareOnlySizes(ctx context.Context, scope DocScope) (int64, error) {
	return db.GetEngine(ctx).Table("anorak_doc").Join("INNER", "anorak_doc_revision", "anorak_doc_revision.id = anorak_doc.latest_revision_id").
		Where(scope.Cond("anorak_doc").And(builder.Eq{"anorak_doc.kind": docs.KindDoc, "anorak_doc_revision.content": DocContentOnShare})).
		SumInt(new(struct{ Size int64 }), "anorak_doc.size")
}
