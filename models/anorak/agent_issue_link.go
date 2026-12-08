// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// AgentIssueLink is a task's link to an issue, which the projection of task.created, issue.linked and issue.unlinked
// writes (docs/anorak/agents.md, "Linked issues").
type AgentIssueLink struct {
	ID            int64 `xorm:"pk autoincr"`
	OwnerID       int64 `xorm:"INDEX NOT NULL"` // the task repo's, which a transfer moves with the other agent rows
	RepoID        int64 `xorm:"INDEX NOT NULL"`
	TaskID        int64 `xorm:"UNIQUE(task_issue) NOT NULL"`
	IssueID       int64 `xorm:"UNIQUE(task_issue) INDEX NOT NULL"`
	IssueRepoID   int64 `xorm:"INDEX NOT NULL"`
	Closes        bool  `xorm:"NOT NULL DEFAULT false"`
	Seq           int64 `xorm:"NOT NULL"`                     // the event that added the link, so links read in the order linked
	PendingUnlink bool  `xorm:"INDEX NOT NULL DEFAULT false"` // the task's repo was transferred; reconciliation unlinks it
}

func (*AgentIssueLink) TableName() string { return "anorak_agent_issue_link" }

func init() {
	db.RegisterModel(new(AgentIssueLink))
}

// AgentIssueLinks are a task's links in the order they were added, without those waiting to be unlinked.
func AgentIssueLinks(ctx context.Context, taskID int64) ([]*AgentIssueLink, error) {
	links := make([]*AgentIssueLink, 0, 2)
	return links, db.GetEngine(ctx).Where("task_id = ? AND pending_unlink = ?", taskID, false).OrderBy("seq, id").Find(&links)
}

// AgentIssueLinksByIssue are up to limit links to an issue of tasks older than beforeTaskID (0 for the newest), newest
// task first, without those waiting to be unlinked.
func AgentIssueLinksByIssue(ctx context.Context, issueID, beforeTaskID int64, limit int) ([]*AgentIssueLink, error) {
	var cond builder.Cond = builder.Eq{"issue_id": issueID, "pending_unlink": false}
	if beforeTaskID > 0 {
		cond = cond.And(builder.Lt{"task_id": beforeTaskID})
	}
	links := make([]*AgentIssueLink, 0, limit)
	return links, db.GetEngine(ctx).Where(cond).OrderBy("task_id DESC").Limit(limit).Find(&links)
}

// SetAgentIssueLink adds a link, or changes closes of the one the task has, which a relink keeps from being unlinked.
func SetAgentIssueLink(ctx context.Context, link *AgentIssueLink) error {
	had, has, err := db.Get[AgentIssueLink](ctx, builder.Eq{"task_id": link.TaskID, "issue_id": link.IssueID})
	if err != nil {
		return err
	} else if !has {
		return db.Insert(ctx, link)
	}
	had.Closes, had.PendingUnlink = link.Closes, false
	_, err = db.GetEngine(ctx).ID(had.ID).Cols("closes", "pending_unlink").Update(had)
	return err
}

func DeleteAgentIssueLink(ctx context.Context, taskID, issueID int64) error {
	_, err := db.GetEngine(ctx).Where("task_id = ? AND issue_id = ?", taskID, issueID).Delete(new(AgentIssueLink))
	return err
}

// MarkAgentIssueUnlinks marks the links of a transferred repo's tasks to be unlinked, in the transfer's transaction.
func MarkAgentIssueUnlinks(ctx context.Context, repoID int64) error {
	_, err := db.GetEngine(ctx).Table(new(AgentIssueLink)).Where("repo_id = ? AND pending_unlink = ?", repoID, false).
		Update(map[string]any{"pending_unlink": true})
	return err
}

// PendingAgentIssueUnlinks are the issues of a task's links marked to be unlinked.
func PendingAgentIssueUnlinks(ctx context.Context, taskID int64) ([]int64, error) {
	var ids []int64
	return ids, db.GetEngine(ctx).Table(new(AgentIssueLink)).Where("task_id = ? AND pending_unlink = ?", taskID, true).
		OrderBy("seq, id").Cols("issue_id").Find(&ids)
}

// TasksWithPendingAgentIssueUnlinks are the tasks of a repo, or of every repo for 0, with links marked to be unlinked. A
// damaged task takes no writes, so its marks stay, and keep its links hidden.
func TasksWithPendingAgentIssueUnlinks(ctx context.Context, repoID int64) ([]*AgentTask, error) {
	cond := builder.Eq{"damaged": false}.And(builder.In("id", builder.Select("task_id").From("anorak_agent_issue_link").Where(builder.Eq{"pending_unlink": true})))
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	var tasks []*AgentTask
	return tasks, db.GetEngine(ctx).Where(cond).Find(&tasks)
}

// DeleteAgentIssueLinksByIssue removes the links to a deleted issue.
func DeleteAgentIssueLinksByIssue(ctx context.Context, issueID int64) error {
	return deleteAgentIssueLinks(ctx, builder.Eq{"issue_id": issueID})
}

// deleteAgentIssueLinks removes the links cond selects, their tasks' pull request lines due first.
func deleteAgentIssueLinks(ctx context.Context, cond builder.Cond) error {
	if err := MarkAgentPullLinesDue(ctx, builder.In("id", builder.Select("task_id").From("anorak_agent_issue_link").Where(cond))); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(cond).Delete(new(AgentIssueLink))
	return err
}

// MarkAgentPullLinesDue makes the pull request lines of the tasks cond selects due without an event. Each mark is a new
// pull_lines_done, below every seq, so a write that began before it can't record itself as current.
func MarkAgentPullLinesDue(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Where(cond).Cols("pull_lines_done").SetExpr("pull_lines_done", "-1 - ABS(pull_lines_done)").NoAutoTime().Update(&AgentTask{})
	return err
}

// DeleteOrphanAgentIssueLinks removes the links to issues that are gone, which a projection racing the issue's
// deletion, or a failed notification of it, leaves.
func DeleteOrphanAgentIssueLinks(ctx context.Context) error {
	return deleteAgentIssueLinks(ctx, builder.NotIn("issue_id", builder.Select("id").From("issue")))
}
