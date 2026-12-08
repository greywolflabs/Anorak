// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/anorak/ownstore"
	"gitea.dev/models/db"
)

// PipelineSetting is a repo's pipeline choices: a code repo's for its own pipeline store, a pipeline repo's for who may
// use it. No row is every default.
type PipelineSetting struct {
	ID              int64 `xorm:"pk autoincr"`
	OwnerID         int64 `xorm:"INDEX NOT NULL"`
	RepoID          int64 `xorm:"UNIQUE NOT NULL"`
	WritersPromote  bool  `xorm:"NOT NULL DEFAULT false"` // everyone who can change the code may promote, not only admins
	MembersOwnRepos bool  `xorm:"NOT NULL DEFAULT false"` // an org's pipeline repo: its members' own repos may use it through team read
}

func (*PipelineSetting) TableName() string {
	return "anorak_pipeline_setting"
}

func init() {
	db.RegisterModel(new(PipelineSetting))
	ownstore.Use()
}

func GetPipelineSetting(ctx context.Context, repoID int64) (*PipelineSetting, error) {
	s := &PipelineSetting{RepoID: repoID}
	if _, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Get(s); err != nil {
		return nil, err
	}
	return s, nil
}

func SetWritersPromote(ctx context.Context, ownerID, repoID int64, on bool) error {
	return setPipelineSetting(ctx, ownerID, repoID, "writers_promote", &PipelineSetting{WritersPromote: on})
}

// SetMembersOwnRepos reports whether the setting changed.
func SetMembersOwnRepos(ctx context.Context, ownerID, repoID int64, on bool) (changed bool, err error) {
	err = db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetPipelineSetting(ctx, repoID)
		if err != nil || s.MembersOwnRepos == on {
			return err
		}
		changed = true
		return setPipelineSetting(ctx, ownerID, repoID, "members_own_repos", &PipelineSetting{MembersOwnRepos: on})
	})
	return changed, err
}

func setPipelineSetting(ctx context.Context, ownerID, repoID int64, col string, value *PipelineSetting) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetPipelineSetting(ctx, repoID)
		if err != nil {
			return err
		}
		if s.ID == 0 {
			value.OwnerID, value.RepoID = ownerID, repoID
			return db.Insert(ctx, value)
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols(col).Update(value)
		return err
	})
}
