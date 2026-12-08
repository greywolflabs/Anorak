// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

type TriggerHistoryAction string

const (
	TriggerHistoryCreate  TriggerHistoryAction = "create"
	TriggerHistoryUpdate  TriggerHistoryAction = "update"
	TriggerHistoryEnable  TriggerHistoryAction = "enable"
	TriggerHistoryDisable TriggerHistoryAction = "disable"
	TriggerHistoryRun     TriggerHistoryAction = "run"     // started by hand
	TriggerHistoryEvent   TriggerHistoryAction = "event"   // a run of an event without a commit of its own, which no commit status points to
	TriggerHistoryWebhook TriggerHistoryAction = "webhook" // a new webhook URL, which isn't a save of the trigger
)

// TriggerFieldChange is one field a change set, with its value before (empty for a new trigger) and after.
type TriggerFieldChange struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

// TriggerHistory is one change to a trigger, or one run started by hand, kept whether or not audit output is on.
type TriggerHistory struct {
	ID          int64                `xorm:"pk autoincr"`
	OwnerID     int64                `xorm:"INDEX NOT NULL"`
	RepoID      int64                `xorm:"INDEX(trigger) NOT NULL"`
	TriggerID   int64                `xorm:"INDEX(trigger) NOT NULL"`
	Action      TriggerHistoryAction `xorm:"VARCHAR(16) NOT NULL"`
	DoerID      int64                `xorm:"NOT NULL DEFAULT 0"`
	AgentTask   int64                `xorm:"NOT NULL DEFAULT 0"` // the index of the agent task that made it, 0 for the UI
	RunID       int64                `xorm:"NOT NULL DEFAULT 0"`
	Changes     []TriggerFieldChange `xorm:"JSON TEXT"`
	CreatedUnix timeutil.TimeStamp   `xorm:"created"`
}

func (*TriggerHistory) TableName() string {
	return "anorak_trigger_history"
}

func init() {
	db.RegisterModel(new(TriggerHistory))
}

func InsertTriggerHistory(ctx context.Context, h *TriggerHistory) error {
	return db.Insert(ctx, h)
}

func DeleteTriggerHistory(ctx context.Context, repoID, triggerID int64) error {
	_, err := db.GetEngine(ctx).Where("repo_id = ? AND trigger_id = ?", repoID, triggerID).Delete(&TriggerHistory{})
	return err
}

// LastTriggerSaver is who last created or edited the trigger, 0 when no row says.
func LastTriggerSaver(ctx context.Context, repoID, triggerID int64) (int64, error) {
	h := &TriggerHistory{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID, "trigger_id": triggerID}.And(builder.In("action", TriggerHistoryCreate, TriggerHistoryUpdate))).
		Desc("id").Cols("doer_id").Get(h)
	if err != nil || !has {
		return 0, err
	}
	return h.DoerID, nil
}

// MovePipelineRowsToOwner gives a transferred repo's pipeline rows its new owner.
func MovePipelineRowsToOwner(ctx context.Context, repoID, ownerID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		for _, table := range []any{new(PipelineRepo), new(Trigger), new(Run), new(TriggerHistory), new(WorkflowMove), new(PipelineSetting)} {
			if _, err := db.GetEngine(ctx).Table(table).Where("repo_id = ?", repoID).Update(map[string]any{"owner_id": ownerID}); err != nil {
				return err
			}
		}
		return DeleteCILinksOf(ctx, repoID) // links need one owner on both sides
	})
}

type FindTriggerHistoryOptions struct {
	db.ListOptions
	RepoID    int64
	TriggerID int64
}

func (opts FindTriggerHistoryOptions) ToConds() builder.Cond {
	return builder.Eq{"repo_id": opts.RepoID, "trigger_id": opts.TriggerID}
}

func (opts FindTriggerHistoryOptions) ToOrders() string {
	return "id DESC"
}

// RunAgentTasks maps those of a trigger's runs an agent task started to the task's index.
func RunAgentTasks(ctx context.Context, repoID, triggerID int64, runIDs []int64) (map[int64]int64, error) {
	tasks := make(map[int64]int64, len(runIDs))
	if len(runIDs) == 0 {
		return tasks, nil
	}
	rows := make([]*TriggerHistory, 0, len(runIDs))
	cond := builder.Eq{"repo_id": repoID, "trigger_id": triggerID, "action": TriggerHistoryRun}.And(builder.In("run_id", runIDs), builder.Gt{"agent_task": 0})
	if err := db.GetEngine(ctx).Where(cond).Cols("run_id", "agent_task").Find(&rows); err != nil {
		return nil, err
	}
	for _, h := range rows {
		tasks[h.RunID] = h.AgentTask
	}
	return tasks, nil
}
