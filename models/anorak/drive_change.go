// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/docs"
	"gitea.dev/modules/timeutil"
)

// DriveChange is one change to a file in a repo's Drive that drive triggers haven't run for yet
//. A repo's changes run together once its Drive is quiet.
type DriveChange struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	DocID       int64              `xorm:"NOT NULL"`
	Kind        docs.Kind          `xorm:"VARCHAR(8) NOT NULL"`
	TaskID      int64              `xorm:"NOT NULL DEFAULT 0"` // an artifact's task
	Activity    string             `xorm:"VARCHAR(16) NOT NULL"`
	Path        string             `xorm:"VARCHAR(512) NOT NULL"`
	OldPath     string             `xorm:"VARCHAR(512) NOT NULL DEFAULT ''"` // where a moved file was
	MediaType   string             `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"`
	Size        int64              `xorm:"NOT NULL DEFAULT 0"`
	Revision    int                `xorm:"NOT NULL DEFAULT 0"`
	DoerID      int64              `xorm:"NOT NULL DEFAULT 0"`
	CauseRunID  int64              `xorm:"NOT NULL DEFAULT 0"`     // the run whose agent node wrote it, for the loop guard
	OnShare     bool               `xorm:"NOT NULL DEFAULT false"` // found on the Drive's share; DoerID is who connected it
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*DriveChange) TableName() string { return "anorak_drive_change" }

func init() {
	db.RegisterModel(new(DriveChange))
}

// ListDriveChanges lists a repo's changes in the order they were made.
func ListDriveChanges(ctx context.Context, repoID int64) ([]*DriveChange, error) {
	var changes []*DriveChange
	return changes, db.GetEngine(ctx).Where("repo_id = ?", repoID).Asc("id").Find(&changes)
}

// DeleteDriveChangesByID deletes changes, reporting how many were there.
func DeleteDriveChangesByID(ctx context.Context, ids []int64) (int64, error) {
	var deleted int64
	for chunk := range slices.Chunk(ids, 500) { // under every database's limit on query parameters
		n, err := db.GetEngine(ctx).In("id", chunk).Delete(&DriveChange{})
		if err != nil {
			return deleted, err
		}
		deleted += n
	}
	return deleted, nil
}

// DriveChangeRepos are the repos with changes waiting.
func DriveChangeRepos(ctx context.Context) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_drive_change").Distinct("repo_id").Find(&ids)
}
