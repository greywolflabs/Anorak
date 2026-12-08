// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// WorkflowMove is a code repo's offer to move its workflow files to pipelines: whether it was dismissed, and the agent
// task moving them.
type WorkflowMove struct {
	RepoID      int64              `xorm:"pk"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	Dismissed   bool               `xorm:"NOT NULL DEFAULT false"`
	TaskIndex   int64              `xorm:"NOT NULL DEFAULT 0"`              // the move task's index, -1 while one is being started
	ClaimToken  string             `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the start holding it, and its create's idempotency key
	ClaimedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	UpdatedUnix timeutil.TimeStamp `xorm:"updated"`
}

func (*WorkflowMove) TableName() string {
	return "anorak_workflow_move"
}

func init() {
	db.RegisterModel(new(WorkflowMove))
}

// workflowMoveClaimTTL is how long a start may take before another may claim the move, as after a crash.
const workflowMoveClaimTTL = 5 * time.Minute

// GetWorkflowMove is the repo's row, a zero one when it has none.
func GetWorkflowMove(ctx context.Context, repoID int64) (*WorkflowMove, error) {
	m := &WorkflowMove{RepoID: repoID}
	_, err := db.GetEngine(ctx).ID(repoID).Get(m)
	return m, err
}

func ensureWorkflowMove(ctx context.Context, ownerID, repoID int64) error {
	if has, err := db.GetEngine(ctx).ID(repoID).Exist(new(WorkflowMove)); err != nil || has {
		return err
	}
	if err := db.Insert(ctx, &WorkflowMove{RepoID: repoID, OwnerID: ownerID}); err != nil {
		if has, err2 := db.GetEngine(ctx).ID(repoID).Exist(new(WorkflowMove)); err2 == nil && has {
			return nil // another request inserted it
		}
		return err
	}
	return nil
}

// SetWorkflowMoveDismissed hides or shows the repo's offer.
func SetWorkflowMoveDismissed(ctx context.Context, ownerID, repoID int64, dismissed bool) error {
	if err := ensureWorkflowMove(ctx, ownerID, repoID); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).ID(repoID).Cols("dismissed").Update(&WorkflowMove{Dismissed: dismissed})
	return err
}

// ClaimWorkflowMove claims the right to start the repo's move task, answering the claim's token, which is also the
// create's idempotency key. It fails while another start holds a fresh claim or a task is recorded, unless that's
// closedTask: the recorded task's index, which the caller found closed or gone. A stale claim is taken over with its
// token, so a create it already made answers again instead of making a second task.
func ClaimWorkflowMove(ctx context.Context, ownerID, repoID, closedTask int64, newToken string) (string, bool, error) {
	if err := ensureWorkflowMove(ctx, ownerID, repoID); err != nil {
		return "", false, err
	}
	now := timeutil.TimeStampNow()
	free := builder.Eq{"task_index": 0}.Or(builder.Eq{"task_index": max(closedTask, 0)}.And(builder.Gt{"task_index": 0}))
	n, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}.And(free)).Cols("task_index", "claim_token", "claimed_unix").
		Update(&WorkflowMove{TaskIndex: -1, ClaimToken: newToken, ClaimedUnix: now})
	if err != nil || n == 1 {
		return newToken, n == 1, err
	}
	stale := builder.Eq{"repo_id": repoID, "task_index": -1}.And(builder.Lt{"claimed_unix": now.Add(-int64(workflowMoveClaimTTL.Seconds()))})
	if n, err = db.GetEngine(ctx).Where(stale).Cols("claimed_unix").Update(&WorkflowMove{ClaimedUnix: now}); err != nil || n == 0 {
		return "", false, err
	}
	m, err := GetWorkflowMove(ctx, repoID)
	return m.ClaimToken, err == nil, err
}

// FinishWorkflowMoveClaim records the task token's start made, or with 0 gives the claim up; a claim another start
// took over meanwhile stays theirs.
func FinishWorkflowMoveClaim(ctx context.Context, repoID int64, token string, taskIndex int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "task_index": -1, "claim_token": token}).Cols("task_index", "claimed_unix").
		Update(&WorkflowMove{TaskIndex: taskIndex})
	return err
}

// TriggersOfMoveTask are the repo's triggers a move task created that nobody turned on or off since.
func TriggersOfMoveTask(ctx context.Context, repoID, taskIndex int64) ([]int64, error) {
	toggled := builder.Select("trigger_id").From("anorak_trigger_history").
		Where(builder.Eq{"repo_id": repoID}.And(builder.In("action", TriggerHistoryEnable, TriggerHistoryDisable)))
	var ids []int64
	return ids, db.GetEngine(ctx).Table("anorak_trigger_history").
		Where(builder.Eq{"repo_id": repoID, "action": TriggerHistoryCreate, "agent_task": taskIndex}.And(builder.NotIn("trigger_id", toggled))).
		Cols("trigger_id").Find(&ids)
}
