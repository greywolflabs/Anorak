// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Where a repo's journals are, as bookkeeping: the code repo's
// activation record decides it, and a lost row is written again from that record.
const (
	AgentJournalInCode  = "code"
	AgentJournalCopying = "copying"
	AgentJournalInStore = "store"
)

// AgentJournalStore is a repo's journal location, with the store's incarnation and the digest of the manifest it
// was filled from once it is in the store.
type AgentJournalStore struct {
	RepoID         int64              `xorm:"pk"`
	State          string             `xorm:"VARCHAR(8) NOT NULL"`
	Incarnation    string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ManifestDigest string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	UpdatedUnix    timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentJournalStore) TableName() string { return "anorak_agent_journal_store" }

func init() {
	db.RegisterModel(new(AgentJournalStore))
}

func GetAgentJournalStore(ctx context.Context, repoID int64) (*AgentJournalStore, bool, error) {
	return db.Get[AgentJournalStore](ctx, builder.Eq{"repo_id": repoID})
}

// SetAgentJournalStore records the repo's journal location, replacing what was recorded.
func SetAgentJournalStore(ctx context.Context, row *AgentJournalStore) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := db.GetEngine(ctx).Where("repo_id = ?", row.RepoID).Exist(new(AgentJournalStore))
		if err != nil {
			return err
		}
		if has {
			_, err = db.GetEngine(ctx).Where("repo_id = ?", row.RepoID).AllCols().Update(row)
			return err
		}
		return db.Insert(ctx, row)
	})
}

// DeleteAgentJournalStore forgets the repo's journal location, for a migration that found nothing left to move.
func DeleteAgentJournalStore(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Where("repo_id = ?", repoID).Delete(new(AgentJournalStore))
	return err
}

// AgentTaskIndexesWithHistory gives the indexes of the repo's tasks with journal history that aren't marked damaged.
func AgentTaskIndexesWithHistory(ctx context.Context, repoID int64) ([]int64, error) {
	var indexes []int64
	err := db.GetEngine(ctx).Table(new(AgentTask)).Where("repo_id = ? AND head_seq > 0 AND damaged = ?", repoID, false).Cols("`index`").Find(&indexes)
	return indexes, err
}

// HasAgentTaskHistory reports whether the repo's projection holds a task with any journal history.
func HasAgentTaskHistory(ctx context.Context, repoID int64) (bool, error) {
	return db.GetEngine(ctx).Where("repo_id = ? AND head_seq > 0", repoID).Exist(new(AgentTask))
}
