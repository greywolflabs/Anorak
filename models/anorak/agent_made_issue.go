// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"

	"gitea.dev/models/db"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentMadeIssue is the made by agent marker of an issue Anorak made (docs/anorak/agents.md, "Auto issues and epics"):
// the issue page's badge and the issue list's icon read it. It outlives its task, then naming none.
type AgentMadeIssue struct {
	ID          int64  `xorm:"pk autoincr"`
	IssueID     int64  `xorm:"UNIQUE NOT NULL"`
	IssueRepoID int64  `xorm:"INDEX NOT NULL"`
	TaskID      int64  `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 once the task is deleted
	TaskRepoID  int64  `xorm:"INDEX NOT NULL"`
	TaskIndex   int64  `xorm:"NOT NULL"`
	Kind        string `xorm:"VARCHAR(8) NOT NULL"`
	Closes      bool   `xorm:"NOT NULL DEFAULT false"` // as issue.created links it
	// CallKey is the attempt and call_id of the call that made it, as one key (MadeIssueCallKey), so a retry finds it;
	// a row without a call keys its issue, as UNIQUE takes no two empty keys
	CallKey     string             `xorm:"VARCHAR(64) UNIQUE NOT NULL"`
	Noted       bool               `xorm:"INDEX NOT NULL DEFAULT false"` // its issue.created is in the task's journal
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentMadeIssue) TableName() string { return "anorak_agent_made_issue" }

func init() {
	db.RegisterModel(new(AgentMadeIssue))
}

// MadeIssueCallKey keys the engine call callID of an attempt.
func MadeIssueCallKey(attemptID, callID string) string {
	sum := sha256.Sum256([]byte(attemptID + "\x00" + callID))
	return hex.EncodeToString(sum[:])
}

// TaskIssueKey keys the marker of a task's own issue, so the task never gets a second one.
func TaskIssueKey(taskID int64) string { return "task:" + strconv.FormatInt(taskID, 10) }

// madeIssueKey keys a marker made without a call by its issue.
func madeIssueKey(issueID int64) string { return "issue:" + strconv.FormatInt(issueID, 10) }

// GetAgentMadeIssueByCall finds the marker of the issue a call made.
func GetAgentMadeIssueByCall(ctx context.Context, callKey string) (*AgentMadeIssue, bool, error) {
	return db.Get[AgentMadeIssue](ctx, builder.Eq{"call_key": callKey})
}

// GetAgentMadeIssue finds an issue's marker.
func GetAgentMadeIssue(ctx context.Context, issueID int64) (*AgentMadeIssue, bool, error) {
	return db.Get[AgentMadeIssue](ctx, builder.Eq{"issue_id": issueID})
}

// AgentMadeIssueIDs are those of issueIDs Anorak made.
func AgentMadeIssueIDs(ctx context.Context, issueIDs []int64) (container.Set[int64], error) {
	made := container.Set[int64]{}
	if len(issueIDs) == 0 {
		return made, nil
	}
	var ids []int64
	if err := db.GetEngine(ctx).Table(new(AgentMadeIssue)).In("issue_id", issueIDs).Cols("issue_id").Find(&ids); err != nil {
		return nil, err
	}
	made.AddMultiple(ids...)
	return made, nil
}

// CountAgentMadeIssues counts the issues of a kind a task made.
func CountAgentMadeIssues(ctx context.Context, taskID int64, kind string) (int64, error) {
	return db.GetEngine(ctx).Where("task_id = ? AND kind = ?", taskID, kind).Count(new(AgentMadeIssue))
}

// unnotedByIssueCreated leaves out the markers of an epic's pieces, which the epic's own batch of events records.
var unnotedByIssueCreated = builder.NotIn("kind", "epic", "step")

// UnnotedAgentMadeIssues are a task's markers whose issue.created isn't written yet, oldest first.
func UnnotedAgentMadeIssues(ctx context.Context, taskID int64) ([]*AgentMadeIssue, error) {
	var rows []*AgentMadeIssue
	return rows, db.GetEngine(ctx).Where("task_id = ? AND noted = ?", taskID, false).And(unnotedByIssueCreated).OrderBy("id").Find(&rows)
}

// TasksWithUnnotedAgentMadeIssues are the undamaged tasks with a marker whose issue.created isn't written yet.
func TasksWithUnnotedAgentMadeIssues(ctx context.Context) ([]*AgentTask, error) {
	var tasks []*AgentTask
	return tasks, db.GetEngine(ctx).Where(builder.Eq{"damaged": false}.And(builder.In("id",
		builder.Select("task_id").From("anorak_agent_made_issue").Where(builder.Eq{"noted": false}.And(builder.Neq{"task_id": 0}, unnotedByIssueCreated))))).
		Cols("id", "repo_id", "`index`").Find(&tasks)
}

// NoteAgentMadeIssue records an issue.created's projection on the issue's marker, adding the marker when it has none, as
// a rebuild from refs does.
func NoteAgentMadeIssue(ctx context.Context, m *AgentMadeIssue) error {
	had, has, err := GetAgentMadeIssue(ctx, m.IssueID)
	if err != nil {
		return err
	}
	if !has {
		m.CallKey, m.Noted = madeIssueKey(m.IssueID), true
		return db.Insert(ctx, m)
	}
	had.TaskID, had.TaskRepoID, had.TaskIndex, had.Noted = m.TaskID, m.TaskRepoID, m.TaskIndex, true
	_, err = db.GetEngine(ctx).ID(had.ID).Cols("task_id", "task_repo_id", "task_index", "noted").Update(had)
	return err
}

// DeleteAgentMadeIssue removes a deleted issue's marker.
func DeleteAgentMadeIssue(ctx context.Context, issueID int64) error {
	_, err := db.GetEngine(ctx).Where("issue_id = ?", issueID).Delete(new(AgentMadeIssue))
	return err
}

// DeleteOrphanAgentMadeIssues removes the markers of issues that are gone.
func DeleteOrphanAgentMadeIssues(ctx context.Context) error {
	_, err := db.GetEngine(ctx).Where(builder.NotIn("issue_id", builder.Select("id").From("issue"))).Delete(new(AgentMadeIssue))
	return err
}

// forgetAgentMadeIssueTasks makes the markers cond selects name no task, as their tasks are deleted.
func forgetAgentMadeIssueTasks(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Table(new(AgentMadeIssue)).Where(cond).Update(map[string]any{"task_id": 0})
	return err
}
