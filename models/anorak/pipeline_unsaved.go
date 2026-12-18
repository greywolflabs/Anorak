// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"sync/atomic"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PipelineUnsaved is one person's unsaved changes to one pipeline (or node or MCP server file) of a pipeline
// repository, kept on the server and seen by nobody else.
type PipelineUnsaved struct {
	ID       int64              `xorm:"pk autoincr"`
	RepoID   int64              `xorm:"UNIQUE(s) NOT NULL"`
	UserID   int64              `xorm:"UNIQUE(s) INDEX NOT NULL"`
	Path     string             `xorm:"UNIQUE(s) VARCHAR(255) NOT NULL"` // the page's file
	Files    string             `xorm:"LONGTEXT NOT NULL"`               // JSON: the changeset, which may touch other files too
	Base     string             `xorm:"VARCHAR(64) NOT NULL"`            // the commit the files' blobs are from
	Version  int64              `xorm:"NOT NULL DEFAULT 1"`              // new on every write, never repeated, so a write from an older copy is refused
	Size     int64              `xorm:"NOT NULL DEFAULT 0"`
	ImportID int64              `xorm:"INDEX NOT NULL DEFAULT 0"` // the old draft it came from
	Created  timeutil.TimeStamp `xorm:"created"`
	Updated  timeutil.TimeStamp `xorm:"INDEX"`
}

func (*PipelineUnsaved) TableName() string { return "anorak_pipeline_unsaved" }

// PipelineUnsavedImport is a person's branch taken in as unsaved changes (their old draft, or a Save and ask they took
// back), kept until the rows it made are all saved or discarded, when its branch is removed.
type PipelineUnsavedImport struct {
	ID      int64              `xorm:"pk autoincr"`
	RepoID  int64              `xorm:"UNIQUE(s) NOT NULL"`
	UserID  int64              `xorm:"UNIQUE(s) INDEX NOT NULL"`
	Branch  string             `xorm:"UNIQUE(s) VARCHAR(255) NOT NULL"`
	Head    string             `xorm:"VARCHAR(64) NOT NULL"`
	Created timeutil.TimeStamp `xorm:"created"`
}

func (*PipelineUnsavedImport) TableName() string { return "anorak_pipeline_unsaved_import" }

func init() {
	db.RegisterModel(new(PipelineUnsaved))
	db.RegisterModel(new(PipelineUnsavedImport))
}

func GetPipelineUnsaved(ctx context.Context, repoID, userID int64, path string) (*PipelineUnsaved, bool, error) {
	row := &PipelineUnsaved{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "user_id": userID, "path": path}).Get(row)
	return row, has, err
}

// ListPipelineUnsaved are a person's rows in a repository, by path.
func ListPipelineUnsaved(ctx context.Context, repoID, userID int64) ([]*PipelineUnsaved, error) {
	var rows []*PipelineUnsaved
	return rows, db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "user_id": userID}).Asc("path").Find(&rows)
}

func CountPipelineUnsaved(ctx context.Context, repoID, userID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "user_id": userID}).Count(new(PipelineUnsaved))
}

var lastVersion atomic.Int64

// nextVersion is the time in microseconds, above at least and every version handed out before, so a row made again
// after a discard never repeats a version an older tab read, even with the clock set back; JavaScript holds it exactly.
func nextVersion(atLeast int64) int64 {
	for {
		last := lastVersion.Load()
		v := max(time.Now().UnixMicro(), last+1, atLeast)
		if lastVersion.CompareAndSwap(last, v) {
			return v
		}
	}
}

// InsertPipelineUnsaved stores a new row.
func InsertPipelineUnsaved(ctx context.Context, row *PipelineUnsaved) error {
	row.Version, row.Updated = nextVersion(0), timeutil.TimeStampNow()
	return db.Insert(ctx, row)
}

// UpdatePipelineUnsaved writes a row's files over the version it had, which must still be the stored one; false when
// another write came first.
func UpdatePipelineUnsaved(ctx context.Context, row *PipelineUnsaved) (bool, error) {
	now, next := timeutil.TimeStampNow(), nextVersion(row.Version+1)
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": row.ID, "version": row.Version}).Cols("files", "base", "size", "version", "updated").
		Update(&PipelineUnsaved{Files: row.Files, Base: row.Base, Size: row.Size, Version: next, Updated: now})
	if err != nil || n == 0 {
		return false, err
	}
	row.Version, row.Updated = next, now
	return true, nil
}

// DeletePipelineUnsaved deletes a row at the version read; false when it changed or went meanwhile.
func DeletePipelineUnsaved(ctx context.Context, id, version int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where(builder.Eq{"id": id, "version": version}).Delete(new(PipelineUnsaved))
	return n > 0, err
}

// DeletePipelineUnsavedOlder deletes the rows untouched since before.
func DeletePipelineUnsavedOlder(ctx context.Context, before timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).Where(builder.Lt{"updated": before}).Delete(new(PipelineUnsaved))
	return err
}

func GetPipelineUnsavedImport(ctx context.Context, repoID, userID int64, branch string) (*PipelineUnsavedImport, bool, error) {
	imp := &PipelineUnsavedImport{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "user_id": userID, "branch": branch}).Get(imp)
	return imp, has, err
}

func GetPipelineUnsavedImportByID(ctx context.Context, id int64) (*PipelineUnsavedImport, bool, error) {
	return db.GetByID[PipelineUnsavedImport](ctx, id)
}

// ListPipelineUnsavedImports are every import, for the daily sweep.
func ListPipelineUnsavedImports(ctx context.Context) ([]*PipelineUnsavedImport, error) {
	var imps []*PipelineUnsavedImport
	return imps, db.GetEngine(ctx).Find(&imps)
}

// PipelineUnsavedImportRows counts the rows an import still has.
func PipelineUnsavedImportRows(ctx context.Context, importID int64) (int64, error) {
	return db.GetEngine(ctx).Where(builder.Eq{"import_id": importID}).Count(new(PipelineUnsaved))
}

func DeletePipelineUnsavedImport(ctx context.Context, id int64) error {
	_, err := db.GetEngine(ctx).ID(id).Delete(new(PipelineUnsavedImport))
	return err
}
