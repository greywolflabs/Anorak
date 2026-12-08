// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// AgentRepoDefault is a person's defaults for the tasks they start in one repository
//: its coding agent, 0 for their first Coding agent, and, when
// OnlyReviewers, its own reviewers instead of their Reviewers list.
type AgentRepoDefault struct {
	ID            int64              `xorm:"pk autoincr"`
	OwnerID       int64              `xorm:"UNIQUE(owner_repo) NOT NULL"`
	RepoID        int64              `xorm:"UNIQUE(owner_repo) INDEX NOT NULL"`
	CodingAgent   int64              `xorm:"NOT NULL DEFAULT 0"`
	OnlyReviewers bool               `xorm:"NOT NULL DEFAULT false"`
	Reviewers     []int64            `xorm:"TEXT JSON"`
	CodingGone    string             `xorm:"VARCHAR(128) NOT NULL DEFAULT ''"` // the deleted agent it coded with, until the row is saved again
	ReviewersGone string             `xorm:"VARCHAR(128) NOT NULL DEFAULT ''"` // the deleted agent that emptied its reviewers, likewise
	CreatedUnix   timeutil.TimeStamp `xorm:"created"`
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (*AgentRepoDefault) TableName() string {
	return "anorak_agent_repo_default"
}

func init() {
	db.RegisterModel(new(AgentRepoDefault))
}

// GetAgentRepoDefault returns the person's row for the repo, nil when they have none.
func GetAgentRepoDefault(ctx context.Context, ownerID, repoID int64) (*AgentRepoDefault, error) {
	r := &AgentRepoDefault{}
	has, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "repo_id": repoID}).Get(r)
	if err != nil || !has {
		return nil, err
	}
	return r, nil
}

// ListAgentRepoDefaults lists the person's rows, oldest first.
func ListAgentRepoDefaults(ctx context.Context, ownerID int64) ([]*AgentRepoDefault, error) {
	list := make([]*AgentRepoDefault, 0, 8)
	return list, db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID}).Asc("id").Find(&list)
}

// SaveAgentRepoDefault inserts the row, or saves every field of it but its owner and repo.
func SaveAgentRepoDefault(ctx context.Context, r *AgentRepoDefault) error {
	if r.ID == 0 {
		return db.Insert(ctx, r)
	}
	_, err := db.GetEngine(ctx).ID(r.ID).Where(builder.Eq{"owner_id": r.OwnerID}).
		Cols("coding_agent", "only_reviewers", "reviewers", "coding_gone", "reviewers_gone").Update(r)
	return err
}

// DeleteAgentRepoDefault deletes the person's row for the repo.
func DeleteAgentRepoDefault(ctx context.Context, ownerID, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"owner_id": ownerID, "repo_id": repoID}).Delete(new(AgentRepoDefault))
	return err
}
