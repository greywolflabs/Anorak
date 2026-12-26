// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"

	"xorm.io/builder"
)

// MadeCommentReply is the kind of a reviewer's posted reply.
const MadeCommentReply = "reply"

// PullConversation is one conversation a reviewer started on a pull request, and the replies in it still to answer
// (docs/anorak/agents.md, "Replies to the reviewer"), written under the pull request's lock.
type PullConversation struct {
	ID             int64  `xorm:"pk autoincr"`
	RepoID         int64  `xorm:"INDEX NOT NULL"`
	PullID         int64  `xorm:"UNIQUE(pull_first) NOT NULL"`
	FirstCommentID int64  `xorm:"UNIQUE(pull_first) NOT NULL"`
	ReviewerID     int64  `xorm:"NOT NULL"`
	DueCommentID   int64  `xorm:"INDEX NOT NULL DEFAULT 0"`        // the newest reply not yet answered
	Through        int64  `xorm:"NOT NULL DEFAULT 0"`              // the comment the last reply turn read through
	TurnID         string `xorm:"VARCHAR(36) NOT NULL DEFAULT ''"` // the reply turn running
}

func (*PullConversation) TableName() string { return "anorak_pull_conversation" }

func init() {
	db.RegisterModel(new(PullConversation))
}

// GetPullConversation reads a conversation by its first comment.
func GetPullConversation(ctx context.Context, pullID, firstID int64) (*PullConversation, bool, error) {
	c := &PullConversation{}
	has, err := db.GetEngine(ctx).Where("pull_id = ? AND first_comment_id = ?", pullID, firstID).Get(c)
	return c, has, err
}

// RecordPullReply records commentID as due in its conversation, raising due_comment_id only.
func RecordPullReply(ctx context.Context, c *PullConversation, commentID int64) error {
	old, has, err := GetPullConversation(ctx, c.PullID, c.FirstCommentID)
	if err != nil {
		return err
	}
	if !has {
		c.DueCommentID = commentID
		return db.Insert(ctx, c)
	}
	if commentID <= old.DueCommentID {
		return nil
	}
	old.DueCommentID = commentID
	return SavePullConversation(ctx, old, "due_comment_id")
}

// SavePullConversation writes a conversation's cols.
func SavePullConversation(ctx context.Context, c *PullConversation, cols ...string) error {
	_, err := db.GetEngine(ctx).ID(c.ID).Cols(cols...).Update(c)
	return err
}

// pullReplyDue selects conversations with a reply due and no turn.
var pullReplyDue = builder.Expr("anorak_pull_conversation.due_comment_id > anorak_pull_conversation.through").
	And(builder.Eq{"anorak_pull_conversation.turn_id": ""})

// NextDuePullConversation is the pull request's conversation whose due reply is oldest and has no turn running.
func NextDuePullConversation(ctx context.Context, pullID int64) (*PullConversation, bool, error) {
	c := &PullConversation{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"anorak_pull_conversation.pull_id": pullID}.And(pullReplyDue)).OrderBy("due_comment_id").Get(c)
	return c, has, err
}

// RunningPullConversations are the pull request's conversations whose reply turn runs or waits to be settled.
func RunningPullConversations(ctx context.Context, pullID int64) ([]*PullConversation, error) {
	var cs []*PullConversation
	return cs, db.GetEngine(ctx).Where(builder.Eq{"pull_id": pullID}.And(builder.Neq{"turn_id": ""})).OrderBy("id").Find(&cs)
}

// DeletePullConversations removes a pull request's conversations.
func DeletePullConversations(ctx context.Context, pullID int64) error {
	_, err := db.GetEngine(ctx).Where("pull_id = ?", pullID).Delete(new(PullConversation))
	return err
}
