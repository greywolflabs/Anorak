// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentPrivateEvent is what a task event held that only one user may read, such as a person's memory: its
// journal keeps the event without it, since anyone who can read the code can fetch the journal.
type AgentPrivateEvent struct {
	ID          int64              `xorm:"pk autoincr"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"` // the repo's
	RepoID      int64              `xorm:"INDEX NOT NULL"`
	TaskID      int64              `xorm:"UNIQUE(task_event) INDEX(task_call) NOT NULL"`
	EventID     string             `xorm:"VARCHAR(36) UNIQUE(task_event) NOT NULL"`
	AttemptID   string             `xorm:"VARCHAR(36) INDEX(task_call) NOT NULL DEFAULT ''"`  // a tool call's, as its call ID is that session's
	CallID      string             `xorm:"VARCHAR(128) INDEX(task_call) NOT NULL DEFAULT ''"` // of a tool call or its result
	UserID      int64              `xorm:"INDEX NOT NULL"`                                    // who reads it
	Data        string             `xorm:"LONGTEXT NOT NULL"`                                 // the event's data as it came
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentPrivateEvent) TableName() string { return "anorak_agent_private_event" }

func init() {
	db.RegisterModel(new(AgentPrivateEvent))
}

// SaveAgentPrivateEvents stores the rows, each in place of one the task already has for its event, as a retried write
// brings them again.
func SaveAgentPrivateEvents(ctx context.Context, rows []*AgentPrivateEvent) error {
	if len(rows) == 0 {
		return nil
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, row := range rows {
			if _, err := db.GetEngine(ctx).Where("task_id = ? AND event_id = ?", row.TaskID, row.EventID).Delete(new(AgentPrivateEvent)); err != nil {
				return err
			}
			if err := db.Insert(ctx, row); err != nil {
				return err
			}
		}
		return nil
	})
}

// AgentPrivateCalls are the IDs of the attempt's tool calls the task holds private events for.
func AgentPrivateCalls(ctx context.Context, taskID int64, attemptID string) ([]string, error) {
	var calls []string
	err := db.GetEngine(ctx).Table(new(AgentPrivateEvent)).Where("task_id = ? AND attempt_id = ? AND call_id != ''", taskID, attemptID).Distinct("call_id").Find(&calls)
	return calls, err
}

// AgentPrivateCallEvents are the task's private events of one of the attempt's tool calls: its call and its result.
func AgentPrivateCallEvents(ctx context.Context, taskID int64, attemptID, callID string) ([]*AgentPrivateEvent, error) {
	var rows []*AgentPrivateEvent
	return rows, db.GetEngine(ctx).Where("task_id = ? AND attempt_id = ? AND call_id = ?", taskID, attemptID, callID).Asc("id").Find(&rows)
}

// AgentPrivateEventData is the data the user may read of the task's events among eventIDs, by event ID.
func AgentPrivateEventData(ctx context.Context, taskID, userID int64, eventIDs []string) (map[string]string, error) {
	data := make(map[string]string, len(eventIDs))
	if len(eventIDs) == 0 || userID == 0 {
		return data, nil
	}
	var rows []*AgentPrivateEvent
	if err := db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "user_id": userID}.And(builder.In("event_id", eventIDs))).Find(&rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		data[row.EventID] = row.Data
	}
	return data, nil
}

// AgentPrivateEventDataOfAnyone is the data of the task's events among eventIDs, whoever reads it, by event ID: only
// for events a site admin may read too.
func AgentPrivateEventDataOfAnyone(ctx context.Context, taskID int64, eventIDs []string) (map[string]string, error) {
	data := make(map[string]string, len(eventIDs))
	if len(eventIDs) == 0 {
		return data, nil
	}
	var rows []*AgentPrivateEvent
	if err := db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID}.And(builder.In("event_id", eventIDs))).Find(&rows); err != nil {
		return nil, err
	}
	for _, row := range rows {
		data[row.EventID] = row.Data
	}
	return data, nil
}

// DeleteAgentPrivateEventsByUser forgets what only the user could read, as their memory goes with them.
func DeleteAgentPrivateEventsByUser(ctx context.Context, userID int64) error {
	_, err := db.GetEngine(ctx).Where("user_id = ?", userID).Delete(new(AgentPrivateEvent))
	return err
}
