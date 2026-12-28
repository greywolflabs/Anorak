// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentTaskPin is a task a person pinned to the top of their sidebar. It's their view of the task, not its state, so
// it lives outside the journal, keyed by the task's index, which a rebuild of the projection keeps.
type AgentTaskPin struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE(user_repo_index) NOT NULL"`
	RepoID      int64              `xorm:"UNIQUE(user_repo_index) INDEX NOT NULL"`
	TaskIndex   int64              `xorm:"UNIQUE(user_repo_index) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentTaskPin) TableName() string { return "anorak_agent_task_pin" }

func init() {
	db.RegisterModel(new(AgentTaskPin))
}

// PinAgentTask pins the task for the person; pinning it again changes nothing.
func PinAgentTask(ctx context.Context, userID, repoID, index int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		has, err := db.GetEngine(ctx).Exist(&AgentTaskPin{UserID: userID, RepoID: repoID, TaskIndex: index})
		if err != nil || has {
			return err
		}
		return db.Insert(ctx, &AgentTaskPin{UserID: userID, RepoID: repoID, TaskIndex: index})
	})
}

func UnpinAgentTask(ctx context.Context, userID, repoID, index int64) error {
	_, err := db.GetEngine(ctx).Delete(&AgentTaskPin{UserID: userID, RepoID: repoID, TaskIndex: index})
	return err
}

// AgentTaskPins are the indexes of the person's pinned tasks in the repo, the latest pinned first.
func AgentTaskPins(ctx context.Context, userID, repoID int64) ([]int64, error) {
	var indexes []int64
	return indexes, db.GetEngine(ctx).Table(new(AgentTaskPin)).Where("user_id = ? AND repo_id = ?", userID, repoID).
		OrderBy("id DESC").Cols("task_index").Find(&indexes)
}

// AgentTaskPinsOf are the person's pins in every repo, or in repoIDs when given, the latest pinned first, at most limit.
func AgentTaskPinsOf(ctx context.Context, userID int64, limit int, repoIDs ...int64) ([]*AgentTaskPin, error) {
	var cond builder.Cond = builder.Eq{"user_id": userID}
	if len(repoIDs) > 0 {
		cond = cond.And(builder.In("repo_id", repoIDs))
	}
	var pins []*AgentTaskPin
	return pins, db.GetEngine(ctx).Where(cond).OrderBy("id DESC").Limit(limit).Find(&pins)
}

// AgentTasksPinned answers which of the tasks, of any repos, the person pinned, by task ID.
func AgentTasksPinned(ctx context.Context, userID int64, tasks []*AgentTask) (map[int64]bool, error) {
	pinned := map[int64]bool{}
	if len(tasks) == 0 {
		return pinned, nil
	}
	repos := make([]int64, 0, len(tasks))
	for _, t := range tasks {
		repos = append(repos, t.RepoID)
	}
	var pins []*AgentTaskPin
	if err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID}.And(builder.In("repo_id", repos))).Find(&pins); err != nil {
		return nil, err
	}
	type key struct{ repo, index int64 }
	has := make(map[key]bool, len(pins))
	for _, p := range pins {
		has[key{p.RepoID, p.TaskIndex}] = true
	}
	for _, t := range tasks {
		if has[key{t.RepoID, t.Index}] {
			pinned[t.ID] = true
		}
	}
	return pinned, nil
}
