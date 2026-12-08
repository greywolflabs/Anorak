// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// ChatMCPCall is a chat task's write through its driver's own MCP connection, reserved before it runs
//: a retry of its key, or the same call again after the agent host
// restarted, reads back what it did instead of writing twice.
type ChatMCPCall struct {
	ID           int64              `xorm:"pk autoincr"`
	TaskID       int64              `xorm:"UNIQUE(call) NOT NULL"`
	CallKey      string             `xorm:"UNIQUE(call) VARCHAR(64) NOT NULL"`
	TurnID       string             `xorm:"VARCHAR(36) INDEX NOT NULL"`
	Attempt      string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	ActorID      int64              `xorm:"NOT NULL"`
	ConnectionID int64              `xorm:"NOT NULL"`
	Tool         string             `xorm:"VARCHAR(255) NOT NULL"`
	InputHash    string             `xorm:"VARCHAR(64) NOT NULL"`
	Result       string             `xorm:"LONGTEXT"` // the answer as JSON, once done
	Done         bool               `xorm:"NOT NULL DEFAULT false"`
	ReservedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*ChatMCPCall) TableName() string { return "anorak_chat_mcp_call" }

func init() {
	db.RegisterModel(new(ChatMCPCall))
}

// GetChatMCPCallByKey returns the task's reservation of the call key, nil without one.
func GetChatMCPCallByKey(ctx context.Context, taskID int64, key string) (*ChatMCPCall, error) {
	c := &ChatMCPCall{}
	has, err := db.GetEngine(ctx).Where("task_id = ? AND call_key = ?", taskID, key).Get(c)
	if err != nil || !has {
		return nil, err
	}
	return c, nil
}

// FindChatMCPCallOfEarlierAttempt returns the newest call another attempt of the turn made with the same connection,
// tool, input and person, nil without one: the call a restart of its host cut off, which the agent repeats.
func FindChatMCPCallOfEarlierAttempt(ctx context.Context, c *ChatMCPCall) (*ChatMCPCall, error) {
	found := &ChatMCPCall{}
	has, err := db.GetEngine(ctx).
		Where(builder.Eq{"task_id": c.TaskID, "turn_id": c.TurnID, "actor_id": c.ActorID, "connection_id": c.ConnectionID, "tool": c.Tool, "input_hash": c.InputHash}.
			And(builder.Neq{"attempt": c.Attempt})).
		Desc("id").Get(found)
	if err != nil || !has {
		return nil, err
	}
	return found, nil
}

// AdoptChatMCPCall makes the call c the one of key in attempt, so it's adopted once.
func AdoptChatMCPCall(ctx context.Context, c *ChatMCPCall, key, attempt string) error {
	c.CallKey, c.Attempt = key, attempt
	_, err := db.GetEngine(ctx).ID(c.ID).Cols("call_key", "attempt").Update(c)
	return err
}

// ReserveChatMCPCall inserts c, or returns the reservation its task already has for its key.
func ReserveChatMCPCall(ctx context.Context, c *ChatMCPCall) (*ChatMCPCall, bool, error) {
	if old, err := GetChatMCPCallByKey(ctx, c.TaskID, c.CallKey); err != nil || old != nil {
		return old, false, err
	}
	if err := db.Insert(ctx, c); err != nil {
		if old, getErr := GetChatMCPCallByKey(ctx, c.TaskID, c.CallKey); getErr == nil && old != nil { // another reserved it meanwhile
			return old, false, nil
		}
		return nil, false, err
	}
	return c, true, nil
}

// FinishChatMCPCall stores the call's answer.
func FinishChatMCPCall(ctx context.Context, id int64, result string) error {
	_, err := db.GetEngine(ctx).ID(id).Cols("result", "done").Update(&ChatMCPCall{Result: result, Done: true})
	return err
}

// DeleteChatMCPCalls deletes a deleted task's calls.
func DeleteChatMCPCalls(ctx context.Context, taskID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ?", taskID).Delete(new(ChatMCPCall))
	return err
}
