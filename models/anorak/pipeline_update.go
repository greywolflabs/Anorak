// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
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

// PipelineUpdateDismiss is one person's "not now" for an offer's version: a newer offer shows again.
type PipelineUpdateDismiss struct {
	ID        int64  `xorm:"pk autoincr"`
	TriggerID int64  `xorm:"UNIQUE(dismiss) NOT NULL"`
	UserID    int64  `xorm:"UNIQUE(dismiss) NOT NULL"`
	ToCommit  string `xorm:"VARCHAR(64) NOT NULL"`
}

func (*PipelineUpdateDismiss) TableName() string {
	return "anorak_pipeline_update_dismiss"
}

func init() {
	db.RegisterModel(new(PipelineUpdate))
	db.RegisterModel(new(PipelineUpdateDismiss))
}

// DismissPipelineUpdate puts the use's offer of toCommit off for the user.
func DismissPipelineUpdate(ctx context.Context, triggerID, userID int64, toCommit string) error {
	d := &PipelineUpdateDismiss{TriggerID: triggerID, UserID: userID, ToCommit: toCommit}
	return upsertByTrigger(ctx, d, new(PipelineUpdateDismiss), "trigger_id = ? AND user_id = ?", []any{triggerID, userID}, "to_commit")
}

// maxVisibleUpdates bounds the offers a person is shown, and maxScannedUpdates those read to find them.
const (
	maxVisibleUpdates = 20
	maxScannedUpdates = 200
)

// VisiblePipelineUpdates are the offers doer is asked about, newest first: of a use in a code repo doer administers
// and that isn't archived, whose pipeline repo doer reads (its versions and notes are that repo's), and that doer
// hasn't put off for its version; only repoID's when it isn't 0.
func VisiblePipelineUpdates(ctx context.Context, doer *user_model.User, repoID int64) ([]*PipelineUpdate, error) {
	if doer == nil {
		return []*PipelineUpdate{}, nil
	}
	cond := builder.Expr("NOT EXISTS (SELECT 1 FROM anorak_pipeline_update_dismiss d WHERE d.trigger_id = anorak_pipeline_update.trigger_id AND d.user_id = ? AND d.to_commit = anorak_pipeline_update.to_commit)", doer.ID)
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	var offers []*PipelineUpdate
	if err := db.GetEngine(ctx).Where(cond).OrderBy("updated_unix DESC, id DESC").Limit(maxScannedUpdates).Find(&offers); err != nil {
		return nil, err
	}
	ids := make([]int64, 0, 2*len(offers))
	for _, o := range offers {
		ids = append(ids, o.RepoID, o.CIRepoID)
	}
	repos, err := repo_model.GetRepositoriesMapByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	perms := map[int64]access_model.Permission{}
	perm := func(id int64) (access_model.Permission, error) {
		if p, ok := perms[id]; ok {
			return p, nil
		}
		p, err := access_model.GetDoerRepoPermission(ctx, repos[id], doer)
		perms[id] = p
		return p, err
	}
	out := make([]*PipelineUpdate, 0, len(offers))
	for _, o := range offers {
		code, ci := repos[o.RepoID], repos[o.CIRepoID]
		if code == nil || ci == nil || code.IsArchived {
			continue
		}
		codePerm, err := perm(code.ID)
		if err != nil {
			return nil, err
		}
		ciPerm, err := perm(ci.ID)
		if err != nil {
			return nil, err
		}
		if codePerm.IsAdmin() && ciPerm.CanRead(unit.TypeCode) {
			out = append(out, o)
		}
		if len(out) == maxVisibleUpdates {
			break
		}
	}
	return out, nil
}

// CountVisiblePipelineUpdates counts the offers doer is asked about in a code repo, as VisiblePipelineUpdates finds them.
func CountVisiblePipelineUpdates(ctx context.Context, doer *user_model.User, repoID int64) (int64, error) {
	offers, err := VisiblePipelineUpdates(ctx, doer, repoID)
	return int64(len(offers)), err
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
	return upsertByTrigger(ctx, u, new(PipelineUpdate), "trigger_id = ?", []any{u.TriggerID}, "to_commit", "updated_unix")
}

// upsertByTrigger updates the row of table where cond holds, or inserts bean; a row a racing insert just added is
// updated instead, and an update that writes the same values counts as done, as MySQL reports no affected rows for it.
func upsertByTrigger(ctx context.Context, bean, table any, cond string, args []any, cols ...string) error {
	write := func() (bool, error) {
		has, err := db.GetEngine(ctx).Where(cond, args...).Exist(table)
		if err != nil || !has {
			return has, err
		}
		_, err = db.GetEngine(ctx).Where(cond, args...).Cols(cols...).Update(bean)
		return true, err
	}
	if done, err := write(); err != nil || done {
		return err
	}
	if err := db.Insert(ctx, bean); err != nil {
		if done, err2 := write(); err2 == nil && done {
			return nil
		}
		return err
	}
	return nil
}

// DeletePipelineUpdate withdraws the use's offer, if any, and the "not now"s it had.
func DeletePipelineUpdate(ctx context.Context, triggerID int64) error {
	if _, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Delete(new(PipelineUpdate)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where("trigger_id = ?", triggerID).Delete(new(PipelineUpdateDismiss))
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

// CountNeedsYou is a code repo's Needs you count for doer, as the AI tab shows it: its tasks that ask doer something
// and the shared pipeline updates doer is asked about.
func CountNeedsYou(ctx context.Context, repoID int64, doer *user_model.User) (int64, error) {
	tasks, err := CountAgentTasksNeedingDriver(ctx, repoID, doer.ID)
	if err != nil {
		return 0, err
	}
	updates, err := CountVisiblePipelineUpdates(ctx, doer, repoID)
	return tasks + updates, err
}
