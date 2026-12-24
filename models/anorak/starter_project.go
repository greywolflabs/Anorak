// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// StarterProject records that a person had their starter project (docs/anorak/agents.md, "Projects on Home"), so it
// is made once: the row stays when the project is deleted, renamed or given code.
type StarterProject struct {
	ID          int64              `xorm:"pk autoincr"`
	UserID      int64              `xorm:"UNIQUE NOT NULL"`
	RepoID      int64              `xorm:"NOT NULL"` // 0: a project of theirs with the name counted instead
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*StarterProject) TableName() string { return "anorak_starter_project" }

func init() {
	db.RegisterModel(new(StarterProject))
}

// StarterProjectOf is the person's record, nil before their starter project.
func StarterProjectOf(ctx context.Context, userID int64) (*StarterProject, error) {
	s, _, err := db.Get[StarterProject](ctx, builder.Eq{"user_id": userID})
	return s, err
}

// InsertStarterProject records the person's starter project; a second record of one person is refused.
func InsertStarterProject(ctx context.Context, userID, repoID int64) error {
	return db.Insert(ctx, &StarterProject{UserID: userID, RepoID: repoID})
}

// DropStarterProject removes the person's record of that repo, for a starter whose making failed.
func DropStarterProject(ctx context.Context, userID, repoID int64) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"user_id": userID, "repo_id": repoID}).Delete(new(StarterProject))
	return err
}
