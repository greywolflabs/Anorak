// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// What made an agent-made comment, and what it is.
const (
	MadeCommentReviewer = "reviewer"
	MadeCommentPipeline = "pipeline"
	MadeCommentReview   = "review"
	MadeCommentCode     = "code"
)

// AgentMadeComment is the made by agent marker of a comment an agent posted on a pull request (docs/anorak/agents.md,
// "The review's tables"), the comments' twin of AgentMadeIssue. It outlives its task, then naming none.
type AgentMadeComment struct {
	ID        int64  `xorm:"pk autoincr"`
	CommentID int64  `xorm:"UNIQUE NOT NULL"`
	ReviewID  int64  `xorm:"INDEX NOT NULL DEFAULT 0"` // the Gitea review it belongs to
	IssueID   int64  `xorm:"INDEX NOT NULL"`
	RepoID    int64  `xorm:"INDEX NOT NULL"`
	Source    string `xorm:"VARCHAR(16) NOT NULL"`
	TaskID    int64  `xorm:"INDEX NOT NULL DEFAULT 0"` // 0 once the task is deleted
	TaskIndex int64  `xorm:"NOT NULL DEFAULT 0"`
	TurnID    string `xorm:"VARCHAR(36) INDEX NOT NULL DEFAULT ''"`
	Engine    string `xorm:"VARCHAR(32) NOT NULL DEFAULT ''"`
	Pipeline  string `xorm:"VARCHAR(255) NOT NULL DEFAULT ''"` // a pipeline's name
	RunID     int64  `xorm:"NOT NULL DEFAULT 0"`               // a pipeline's Anorak run
	Kind      string `xorm:"VARCHAR(8) NOT NULL"`
	Severity  string `xorm:"VARCHAR(8) NOT NULL DEFAULT ''"` // a code comment's
	// a review's
	Verdict     string             `xorm:"VARCHAR(16) NOT NULL DEFAULT ''"`
	High        int                `xorm:"NOT NULL DEFAULT 0"`
	Medium      int                `xorm:"NOT NULL DEFAULT 0"`
	Low         int                `xorm:"NOT NULL DEFAULT 0"`
	BaseSHA     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	HeadSHA     string             `xorm:"VARCHAR(64) NOT NULL DEFAULT ''"`
	Commits     int                `xorm:"NOT NULL DEFAULT 0"`
	Full        bool               `xorm:"NOT NULL DEFAULT false"`
	Dismissed   []int64            `xorm:"JSON TEXT"` // the approvals its posting withdrew first, for a retry's pull.review_posted
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*AgentMadeComment) TableName() string { return "anorak_agent_made_comment" }

func init() {
	db.RegisterModel(new(AgentMadeComment))
}

// AgentMadeCommentsOfTurn are the markers of what the reviewer's posting of a turn's answer made, the review's first.
func AgentMadeCommentsOfTurn(ctx context.Context, taskID int64, turnID string) ([]*AgentMadeComment, error) {
	var rows []*AgentMadeComment
	return rows, db.GetEngine(ctx).Where(builder.Eq{"task_id": taskID, "turn_id": turnID, "source": MadeCommentReviewer}).
		OrderBy("CASE WHEN kind = 'review' THEN 0 ELSE 1 END, id").Find(&rows)
}

// AgentMadeCommentsByID are the markers of the comments among ids that have one, by comment ID.
func AgentMadeCommentsByID(ctx context.Context, ids []int64) (map[int64]*AgentMadeComment, error) {
	made := make(map[int64]*AgentMadeComment, len(ids))
	if len(ids) == 0 {
		return made, nil
	}
	var rows []*AgentMadeComment
	if err := db.GetEngine(ctx).In("comment_id", ids).Find(&rows); err != nil {
		return nil, err
	}
	for _, m := range rows {
		made[m.CommentID] = m
	}
	return made, nil
}

// AgentMadeReviewsOfIssue are the reviewer's review markers on a pull request, the first first.
func AgentMadeReviewsOfIssue(ctx context.Context, issueID int64) ([]*AgentMadeComment, error) {
	var rows []*AgentMadeComment
	return rows, db.GetEngine(ctx).Where(builder.Eq{"issue_id": issueID, "kind": MadeCommentReview, "source": MadeCommentReviewer}).
		OrderBy("comment_id").Find(&rows)
}

// ReviewerApprovals are the standing approvals on a pull request whose review a reviewer agent posted, whichever task
// made it, but for those on the commit keep, when given.
func ReviewerApprovals(ctx context.Context, issueID int64, keep string) ([]int64, error) {
	var ids []int64
	cond := builder.Cond(builder.Eq{"issue_id": issueID, "type": issues_model.ReviewTypeApprove, "dismissed": false})
	if keep != "" {
		cond = cond.And(builder.Neq{"commit_id": keep})
	}
	return ids, db.GetEngine(ctx).Table(new(issues_model.Review)).Where(cond.
		And(builder.In("id", builder.Select("review_id").From("anorak_agent_made_comment").
			Where(builder.Eq{"issue_id": issueID, "kind": MadeCommentReview, "source": MadeCommentReviewer})))).
		OrderBy("id").Cols("id").Find(&ids)
}

// DeleteAgentMadeComment removes a deleted comment's marker and suggestion.
func DeleteAgentMadeComment(ctx context.Context, commentID int64) error {
	return db.WithTx(ctx, func(ctx context.Context) error {
		if _, err := db.GetEngine(ctx).Where("comment_id = ?", commentID).Delete(new(AgentMadeComment)); err != nil {
			return err
		}
		_, err := db.GetEngine(ctx).Where("comment_id = ?", commentID).Delete(new(PullSuggestion))
		return err
	})
}

// DeleteOrphanAgentMadeComments removes the markers and suggestions of comments that are gone: a deleted review or issue
// takes its comments without telling the notifier of each.
func DeleteOrphanAgentMadeComments(ctx context.Context) error {
	for _, table := range []any{new(AgentMadeComment), new(PullSuggestion)} {
		if _, err := db.GetEngine(ctx).Where(builder.NotIn("comment_id", builder.Select("id").From("comment"))).Delete(table); err != nil {
			return err
		}
	}
	return nil
}

// forgetAgentMadeCommentTasks makes the markers cond selects name no task, as their tasks are deleted.
func forgetAgentMadeCommentTasks(ctx context.Context, cond builder.Cond) error {
	_, err := db.GetEngine(ctx).Table(new(AgentMadeComment)).Where(cond).Update(map[string]any{"task_id": 0, "task_index": 0})
	return err
}
