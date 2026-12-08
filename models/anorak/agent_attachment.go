// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"

	"xorm.io/builder"
)

// AgentAttachment links one of the repo's attachments to the task whose message sent it, so the task's readers may
// download it and nothing else may claim it (docs/anorak/agents.md, "Attachments"). The projection of message.user
// writes it.
type AgentAttachment struct {
	ID           int64 `xorm:"pk autoincr"`
	OwnerID      int64 `xorm:"INDEX NOT NULL"` // the repo's, which a transfer moves with the other agent rows
	AttachmentID int64 `xorm:"INDEX NOT NULL"` // one link; were two projections to race, the first row is it
	RepoID       int64 `xorm:"INDEX NOT NULL"`
	TaskID       int64 `xorm:"INDEX NOT NULL"`
	Seq          int64 `xorm:"NOT NULL"` // the message's
}

func (*AgentAttachment) TableName() string { return "anorak_agent_attachment" }

func init() {
	db.RegisterModel(new(AgentAttachment))
	repo_model.AttachmentHeld = func(ctx context.Context, attachmentID int64) (bool, error) {
		_, has, err := GetAgentAttachment(ctx, attachmentID)
		return has, err
	}
}

// GetAgentAttachment is the task an attachment was sent to, if any.
func GetAgentAttachment(ctx context.Context, attachmentID int64) (*AgentAttachment, bool, error) {
	link := new(AgentAttachment)
	has, err := db.GetEngine(ctx).Where(builder.Eq{"attachment_id": attachmentID}).OrderBy("id").Get(link)
	return link, has, err
}

// LinkAgentAttachment links an attachment to the task that sent it, once: a replayed projection changes nothing.
func LinkAgentAttachment(ctx context.Context, link *AgentAttachment) error {
	if _, has, err := GetAgentAttachment(ctx, link.AttachmentID); err != nil || has {
		return err
	}
	return db.Insert(ctx, link)
}
