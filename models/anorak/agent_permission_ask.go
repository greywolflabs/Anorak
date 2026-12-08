// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"time"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"
)

// The states of an AgentPermissionAsk.
const (
	PermissionAskRunning = "running"
	PermissionAskDone    = "done"
	PermissionAskUnknown = "unknown" // its server stopped partway: the request may or may not have happened
)

// AgentPermissionAsk is the request an ask_permission card allowed, claimed before it runs, so that of two calls for
// one approval only the first makes it and the second reads back its answer. The request itself is never kept.
type AgentPermissionAsk struct {
	ID          int64              `xorm:"pk autoincr"`
	RequestID   string             `xorm:"VARCHAR(36) UNIQUE NOT NULL"` // the card's approval
	TaskID      int64              `xorm:"INDEX NOT NULL"`
	Attempt     string             `xorm:"VARCHAR(64) NOT NULL"`
	State       string             `xorm:"VARCHAR(16) NOT NULL"`
	Status      int                `xorm:"NOT NULL DEFAULT 0"`
	Body        string             `xorm:"LONGTEXT"` // the answer's, at most MaxPermissionAnswer
	Cut         bool               `xorm:"NOT NULL DEFAULT false"`
	CreatedUnix timeutil.TimeStamp `xorm:"created INDEX"`
}

func (*AgentPermissionAsk) TableName() string { return "anorak_agent_permission_ask" }

func init() {
	db.RegisterModel(new(AgentPermissionAsk))
}

// GetAgentPermissionAsk returns the claim of an approval, nil without one.
func GetAgentPermissionAsk(ctx context.Context, requestID string) (*AgentPermissionAsk, error) {
	a := &AgentPermissionAsk{}
	has, err := db.GetEngine(ctx).Where("request_id = ?", requestID).Get(a)
	if err != nil || !has {
		return nil, err
	}
	return a, nil
}

// ClaimAgentPermissionAsk inserts a as running and answers true, or answers the claim its approval already has. It
// also drops the task's claims older than a day, whose attempts ended long ago.
func ClaimAgentPermissionAsk(ctx context.Context, a *AgentPermissionAsk) (*AgentPermissionAsk, bool, error) {
	if old, err := GetAgentPermissionAsk(ctx, a.RequestID); err != nil || old != nil {
		return old, false, err
	}
	a.State = PermissionAskRunning
	if err := db.Insert(ctx, a); err != nil {
		if old, getErr := GetAgentPermissionAsk(ctx, a.RequestID); getErr == nil && old != nil { // claimed meanwhile
			return old, false, nil
		}
		return nil, false, err
	}
	_, err := db.GetEngine(ctx).Where("task_id = ? AND created_unix < ?", a.TaskID, timeutil.TimeStamp(time.Now().Add(-24*time.Hour).Unix())).Delete(new(AgentPermissionAsk))
	return a, true, err
}

// FinishAgentPermissionAsk saves a running claim's answer, or marks it unknown when state says so.
func FinishAgentPermissionAsk(ctx context.Context, a *AgentPermissionAsk) error {
	_, err := db.GetEngine(ctx).ID(a.ID).Where("state = ?", PermissionAskRunning).Cols("state", "status", "body", "cut").Update(a)
	return err
}

// ExpireAgentPermissionAsk marks a's claim unknown if it is still running.
func ExpireAgentPermissionAsk(ctx context.Context, a *AgentPermissionAsk) error {
	_, err := db.GetEngine(ctx).ID(a.ID).Where("state = ?", PermissionAskRunning).Cols("state").Update(&AgentPermissionAsk{State: PermissionAskUnknown})
	a.State = PermissionAskUnknown
	return err
}

// DeleteAgentPermissionAsks deletes a deleted task's claims.
func DeleteAgentPermissionAsks(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Delete(new(AgentPermissionAsk))
	return err
}
