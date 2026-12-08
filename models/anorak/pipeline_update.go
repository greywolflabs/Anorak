// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// PipelineUpdate offers a use set to Ask me its pipeline repo's newer production: one row per use, moved to the newest
// version as production moves, gone once the use is updated, changed or deleted.
type PipelineUpdate struct {
	ID          int64              `xorm:"pk autoincr"`
	TriggerID   int64              `xorm:"UNIQUE NOT NULL"`
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	CIRepoID    int64              `xorm:"INDEX NOT NULL"`
	ToCommit    string             `xorm:"VARCHAR(64) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*PipelineUpdate) TableName() string {
	return "anorak_pipeline_update"
}

func init() {
	db.RegisterModel(new(PipelineUpdate))
}

// GetPipelineUpdate is the use's offer, nil for none.
func GetPipelineUpdate(ctx context.Context, triggerID int64) (*PipelineUpdate, error) {
	u := &PipelineUpdate{}
	has, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Get(u)
	if err != nil || !has {
		return nil, err
	}
	return u, nil
}

// SetPipelineUpdate offers u.ToCommit to its use, in place of an older offer.
func SetPipelineUpdate(ctx context.Context, u *PipelineUpdate) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		n, err := db.GetEngine(ctx).Where("trigger_id = ?", u.TriggerID).Cols("to_commit", "updated_unix").Update(u)
		if err != nil || n > 0 {
			return err
		}
		return db.Insert(ctx, u)
	})
}

// DeletePipelineUpdate withdraws the use's offer, if any.
func DeletePipelineUpdate(ctx context.Context, triggerID int64) error {
	_, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Delete(new(PipelineUpdate))
	return err
}

// ListPipelineUpdates lists the offers to the uses of the given code repos, newest first.
func ListPipelineUpdates(ctx context.Context, repoIDs []int64) ([]*PipelineUpdate, error) {
	var out []*PipelineUpdate
	if len(repoIDs) == 0 {
		return out, nil
	}
	return out, db.GetEngine(ctx).Where(builder.In("repo_id", repoIDs)).OrderBy("updated_unix DESC, id DESC").Find(&out)
}
