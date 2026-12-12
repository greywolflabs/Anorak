// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// DriveLimit is a site admin's override of one Drive's limits: a repo's (RepoID) or a person's own (UserID), never
// both. A zero value takes the site's; no row is all zero.
type DriveLimit struct {
	ID           int64              `xorm:"pk autoincr"`
	RepoID       int64              `xorm:"UNIQUE(scope) NOT NULL DEFAULT 0"`
	UserID       int64              `xorm:"UNIQUE(scope) NOT NULL DEFAULT 0"`
	MaxFileSize  int64              `xorm:"NOT NULL DEFAULT 0"`
	MaxDriveSize int64              `xorm:"NOT NULL DEFAULT 0"` // -1 for no limit
	UpdatedBy    int64              `xorm:"NOT NULL DEFAULT 0"`
	UpdatedUnix  timeutil.TimeStamp `xorm:"updated"`
}

func (*DriveLimit) TableName() string {
	return "anorak_drive_limit"
}

func init() {
	db.RegisterModel(new(DriveLimit))
}

var errDriveLimitScope = errors.New("a Drive limit needs exactly one of a repo or a person")

func driveLimitScope(repoID, userID int64) error {
	if (repoID > 0) == (userID > 0) || repoID < 0 || userID < 0 {
		return errDriveLimitScope
	}
	return nil
}

// GetDriveLimit is the Drive's override, all zero when it has none.
func GetDriveLimit(ctx context.Context, repoID, userID int64) (*DriveLimit, error) {
	if err := driveLimitScope(repoID, userID); err != nil {
		return nil, err
	}
	l := &DriveLimit{}
	if _, err := db.GetEngine(ctx).Where("repo_id = ? AND user_id = ?", repoID, userID).Get(l); err != nil {
		return nil, err
	}
	l.RepoID, l.UserID = repoID, userID
	return l, nil
}

// SetDriveLimit saves the Drive's override, removing it when both values are zero.
func SetDriveLimit(ctx context.Context, repoID, userID, maxFileSize, maxDriveSize, doerID int64) error {
	if err := driveLimitScope(repoID, userID); err != nil {
		return err
	}
	if maxFileSize < 0 || maxDriveSize < -1 {
		return errors.New("a Drive limit is a positive size, or -1 for no space limit")
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		e := db.GetEngine(ctx)
		if maxFileSize == 0 && maxDriveSize == 0 {
			_, err := e.Where("repo_id = ? AND user_id = ?", repoID, userID).Delete(&DriveLimit{})
			return err
		}
		l := &DriveLimit{RepoID: repoID, UserID: userID, MaxFileSize: maxFileSize, MaxDriveSize: maxDriveSize, UpdatedBy: doerID}
		existing, err := GetDriveLimit(ctx, repoID, userID)
		if err != nil {
			return err
		}
		if existing.ID == 0 {
			return db.Insert(ctx, l)
		}
		_, err = e.ID(existing.ID).Cols("max_file_size", "max_drive_size", "updated_by", "updated_unix").Update(l) // by ID: MySQL counts an unchanged row as none
		return err
	})
}
