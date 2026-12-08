// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type ApprovalStatus string

const (
	ApprovalWaiting      ApprovalStatus = "waiting"
	ApprovalApproved     ApprovalStatus = "approved"
	ApprovalRejected     ApprovalStatus = "rejected"
	ApprovalTimedOut     ApprovalStatus = "timed_out"
	ApprovalCancelled    ApprovalStatus = "cancelled"
	ApprovalUnapprovable ApprovalStatus = "unapprovable" // no one could approve it when it started
)

// NodeApproval is an approval node's wait, one per Actions task. Everything but the decision is fixed when it's first
// reserved, and only a waiting approval changes.
type NodeApproval struct {
	ID            int64              `xorm:"pk autoincr"`
	ActionsTaskID int64              `xorm:"UNIQUE NOT NULL"`
	RunID         int64              `xorm:"INDEX NOT NULL"`
	JobID         int64              `xorm:"NOT NULL"`
	RepoID        int64              `xorm:"INDEX NOT NULL"` // the run's code repo, whose writers approve
	Approvers     string             `xorm:"TEXT"`           // the approvers input as written
	ExcludedIDs   []int64            `xorm:"JSON TEXT"`      // who started the run, when the starter may not approve
	ThenSkip      bool               `xorm:"NOT NULL DEFAULT false"`
	Message       string             `xorm:"TEXT"`
	DeadlineUnix  timeutil.TimeStamp `xorm:"NOT NULL"`
	Status        ApprovalStatus     `xorm:"VARCHAR(16) INDEX NOT NULL"`
	Reason        string             `xorm:"TEXT"` // why it's unapprovable
	DecidedBy     int64              `xorm:"NOT NULL DEFAULT 0"`
	DecidedByName string             `xorm:"VARCHAR(255)"` // kept for the outputs and the card, should the account go
	Comment       string             `xorm:"TEXT"`
	DecidedUnix   timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
}

func (*NodeApproval) TableName() string {
	return "anorak_node_approval"
}

// NodeApprover is one person who could approve when the approval started, and the entry that named them: TeamID is
// 0 when they were named themselves.
type NodeApprover struct {
	ID           int64              `xorm:"pk autoincr"`
	ApprovalID   int64              `xorm:"INDEX NOT NULL"`
	UserID       int64              `xorm:"INDEX NOT NULL"`
	TeamID       int64              `xorm:"NOT NULL DEFAULT 0"`
	NotifiedUnix timeutil.TimeStamp `xorm:"NOT NULL DEFAULT 0"`
}

func (*NodeApprover) TableName() string {
	return "anorak_node_approver"
}

func init() {
	db.RegisterModel(new(NodeApproval))
	db.RegisterModel(new(NodeApprover))
}

// GetNodeApproval returns the Actions task's approval, nil without one.
func GetNodeApproval(ctx context.Context, actionsTaskID int64) (*NodeApproval, error) {
	a := &NodeApproval{}
	has, err := db.GetEngine(ctx).Where("actions_task_id = ?", actionsTaskID).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// GetNodeApprovalByID returns the approval, nil without one.
func GetNodeApprovalByID(ctx context.Context, id int64) (*NodeApproval, error) {
	a := &NodeApproval{}
	has, err := db.GetEngine(ctx).ID(id).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// ReserveNodeApproval inserts a with its approvers in one transaction, or returns the approval its Actions task
// already has.
func ReserveNodeApproval(ctx context.Context, a *NodeApproval, approvers []*NodeApprover) (*NodeApproval, error) {
	if old, err := GetNodeApproval(ctx, a.ActionsTaskID); err != nil || old != nil {
		return old, err
	}
	err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := db.Insert(ctx, a); err != nil {
			return err
		}
		for _, p := range approvers {
			p.ApprovalID = a.ID
		}
		if len(approvers) == 0 {
			return nil
		}
		return db.Insert(ctx, approvers)
	})
	if err != nil {
		if old, getErr := GetNodeApproval(ctx, a.ActionsTaskID); getErr == nil && old != nil { // another reserved it meanwhile
			return old, nil
		}
		return nil, err
	}
	return a, nil
}

// NodeApproversOf returns who could approve when the approval started.
func NodeApproversOf(ctx context.Context, approvalID int64) ([]*NodeApprover, error) {
	var out []*NodeApprover
	return out, db.GetEngine(ctx).Where("approval_id = ?", approvalID).OrderBy("id").Find(&out)
}

// MarkNodeApproverNotified records that the person was mailed about the approval, on each entry that named them.
func MarkNodeApproverNotified(ctx context.Context, approvalID, userID int64, now timeutil.TimeStamp) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"approval_id": approvalID, "user_id": userID, "notified_unix": 0}).
		Cols("notified_unix").Update(&NodeApprover{NotifiedUnix: now})
	return err
}

// DecideNodeApproval records a person's decision while the approval waits, its deadline hasn't passed and its Actions
// task still runs; false when it didn't.
func DecideNodeApproval(ctx context.Context, id, actionsTaskID int64, status ApprovalStatus, by int64, byName, comment string) (bool, error) {
	decided := false
	err := db.WithTx(ctx, func(ctx context.Context) error {
		if running, err := actions_model.LockRunningTask(ctx, actionsTaskID); err != nil || !running { // a stop holds the same lock
			return err
		}
		now := timeutil.TimeStampNow() // after the lock, which may have waited
		n, err := db.GetEngine(ctx).Where("id = ? AND status = ? AND deadline_unix > ?", id, ApprovalWaiting, now).
			Cols("status", "decided_by", "decided_by_name", "comment", "decided_unix").
			Update(&NodeApproval{Status: status, DecidedBy: by, DecidedByName: byName, Comment: comment, DecidedUnix: now})
		decided = n == 1
		return err
	})
	return decided, err
}

// TimeOutNodeApproval ends a waiting approval whose deadline passed; false when it didn't.
func TimeOutNodeApproval(ctx context.Context, id int64, now timeutil.TimeStamp) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND status = ? AND deadline_unix <= ?", id, ApprovalWaiting, now).
		Cols("status", "decided_unix").Update(&NodeApproval{Status: ApprovalTimedOut, DecidedUnix: now})
	return n == 1, err
}

// CancelNodeApproval ends a waiting approval as cancelled; false when it wasn't waiting.
func CancelNodeApproval(ctx context.Context, id int64) (bool, error) {
	n, err := db.GetEngine(ctx).Where("id = ? AND status = ?", id, ApprovalWaiting).
		Cols("status", "decided_unix").Update(&NodeApproval{Status: ApprovalCancelled, DecidedUnix: timeutil.TimeStampNow()})
	return n == 1, err
}

// WaitingNodeApprovals returns every approval still waiting.
func WaitingNodeApprovals(ctx context.Context) ([]*NodeApproval, error) {
	var out []*NodeApproval
	return out, db.GetEngine(ctx).Where("status = ?", ApprovalWaiting).Find(&out)
}

// WaitingApprovalJobs returns the run's jobs whose approval waits.
func WaitingApprovalJobs(ctx context.Context, runID int64) (map[int64]bool, error) {
	var ids []int64
	if err := db.GetEngine(ctx).Table("anorak_node_approval").Where(builder.Eq{"run_id": runID, "status": ApprovalWaiting}).Cols("job_id").Find(&ids); err != nil {
		return nil, err
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// WaitingApprovalsNaming returns the waiting approvals whose snapshot names the user, newest first: only those whose
// deadline hasn't passed and whose job still runs their task, as the card needs.
func WaitingApprovalsNaming(ctx context.Context, userID int64, now timeutil.TimeStamp) ([]*NodeApproval, error) {
	var approvals []*NodeApproval
	return approvals, db.GetEngine(ctx).Table("anorak_node_approval").
		Join("INNER", "action_run_job", "action_run_job.id = anorak_node_approval.job_id AND action_run_job.task_id = anorak_node_approval.actions_task_id").
		Join("INNER", "action_task", "action_task.id = anorak_node_approval.actions_task_id").
		Where(builder.Eq{"anorak_node_approval.status": ApprovalWaiting, "action_task.status": actions_model.StatusRunning}).
		And(builder.Gt{"anorak_node_approval.deadline_unix": now}).
		And(builder.In("anorak_node_approval.id", builder.Select("approval_id").From("anorak_node_approver").Where(builder.Eq{"user_id": userID}))).
		OrderBy("anorak_node_approval.created_unix DESC, anorak_node_approval.id DESC").
		Find(&approvals)
}

// NodeApproverEntries returns, by approval, the entries that named the user in those approvals.
func NodeApproverEntries(ctx context.Context, userID int64, approvalIDs []int64) (map[int64][]*NodeApprover, error) {
	var entries []*NodeApprover
	if err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}.And(builder.In("approval_id", approvalIDs))).Find(&entries); err != nil {
		return nil, err
	}
	out := make(map[int64][]*NodeApprover, len(approvalIDs))
	for _, e := range entries {
		out[e.ApprovalID] = append(out[e.ApprovalID], e)
	}
	return out, nil
}
