// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/anorak/ownstore"
	"gitea.dev/models/db"
)

// PipelineSetting is a code repo's choices for its own pipeline store; no row is every default.
type PipelineSetting struct {
	ID             int64 `xorm:"pk autoincr"`
	OwnerID        int64 `xorm:"INDEX NOT NULL"`
	RepoID         int64 `xorm:"UNIQUE NOT NULL"`
	WritersPromote bool  `xorm:"NOT NULL DEFAULT false"` // everyone who can change the code may promote, not only admins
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
	return db.WithTx(ctx, func(ctx context.Context) error {
		s, err := GetPipelineSetting(ctx, repoID)
		if err != nil {
			return err
		}
		if s.ID == 0 {
			return db.Insert(ctx, &PipelineSetting{OwnerID: ownerID, RepoID: repoID, WritersPromote: on})
		}
		_, err = db.GetEngine(ctx).ID(s.ID).Cols("writers_promote").Update(&PipelineSetting{WritersPromote: on})
		return err
	})
}
