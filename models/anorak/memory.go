// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// MemoryOp is a memory save already applied, by its idempotency key, so a retry gets the first answer and saves
// nothing twice (docs/anorak/agents.md, "Memory").
type MemoryOp struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"UNIQUE(owner_key) NOT NULL"`
	Key         string             `xorm:"VARCHAR(128) UNIQUE(owner_key) NOT NULL"`
	Request     string             `xorm:"VARCHAR(64) NOT NULL"`            // the save's digest, so a key reused for another save is refused
	Commit      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"` // empty when it changed nothing
	Result      string             `xorm:"TEXT NOT NULL"`                   // the answer, as JSON
	CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
}

func (*MemoryOp) TableName() string { return "anorak_memory_op" }

// MemoryReview is the background review the server granted an attempt when its turn completed: the agent host may
// read and change the user's memory for it until it expires or the host says it's done, once per attempt.
type MemoryReview struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"` // the repo's
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	TaskID      int64              `xorm:"INDEX NOT NULL"`
	AttemptID   string             `xorm:"VARCHAR(36) UNIQUE NOT NULL"`
	RunnerID    int64              `xorm:"INDEX NOT NULL"`
	UserID      int64              `xorm:"NOT NULL"` // whose memory: the turn's credential owner, the instance owner
	Engine      string             `xorm:"VARCHAR(32) NOT NULL"`
	Model       string             `xorm:"VARCHAR(255) NOT NULL"`
	Effort      string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	ExpiresAt   int64              `xorm:"NOT NULL"` // unix milliseconds
	Done        bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*MemoryReview) TableName() string { return "anorak_memory_review" }

func init() {
	db.RegisterModel(new(MemoryOp))
	db.RegisterModel(new(MemoryReview))
}

// GetMemoryReview is the review granted to an attempt, if any.
func GetMemoryReview(ctx context.Context, attemptID string) (*MemoryReview, bool, error) {
	return db.Get[MemoryReview](ctx, builder.Eq{"attempt_id": attemptID})
}

// InsertMemoryReview grants a review, or keeps the one the attempt already has: a retried ack answers the same.
func InsertMemoryReview(ctx context.Context, r *MemoryReview) (*MemoryReview, error) {
	got, err := db.WithTx2(ctx, func(ctx context.Context) (*MemoryReview, error) {
		if had, has, err := GetMemoryReview(ctx, r.AttemptID); err != nil || has {
			return had, err
		}
		return r, db.Insert(ctx, r)
	})
	if err != nil {
		if had, has, getErr := GetMemoryReview(ctx, r.AttemptID); getErr == nil && has {
			return had, nil // another ack inserted it first
		}
	}
	return got, err
}

// EndMemoryReview marks an attempt's review done, so it takes no more calls.
func EndMemoryReview(ctx context.Context, attemptID string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"attempt_id": attemptID}).Cols("done").Update(&MemoryReview{Done: true})
	return err
}

// GetMemoryOp is the owner's save under key, if one was applied.
func GetMemoryOp(ctx context.Context, ownerID int64, key string) (*MemoryOp, bool, error) {
	return db.Get[MemoryOp](ctx, builder.Eq{"owner_id": ownerID, "key": key})
}

// InsertMemoryOp records an applied save.
func InsertMemoryOp(ctx context.Context, op *MemoryOp) error {
	return db.Insert(ctx, op)
}

// DeleteMemoryOps forgets the owner's saves, with their store.
func DeleteMemoryOps(ctx context.Context, ownerID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Delete(new(MemoryOp))
	return err
}
