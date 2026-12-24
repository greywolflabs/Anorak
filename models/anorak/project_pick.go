// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	"gitea.dev/models/db"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// ProjectPick is how a person's last new chat in a project worked, which their next one starts on
// (docs/anorak/agents.md, "Where a chat works").
type ProjectPick struct {
	ID            int64              `xorm:"pk autoincr"`
	OwnerID       int64              `xorm:"UNIQUE(owner_repo) NOT NULL"`
	RepoID        int64              `xorm:"UNIQUE(owner_repo) INDEX NOT NULL"`
	WorkspaceMode string             `xorm:"VARCHAR(16) NOT NULL"` // same_files or own_branch
	UpdatedUnix   timeutil.TimeStamp `xorm:"updated"`
}

func (*ProjectPick) TableName() string { return "anorak_project_pick" }

func init() {
	db.RegisterModel(new(ProjectPick))
}

// GetProjectPick is the person's pick in the repo, "" when they have none.
func GetProjectPick(ctx context.Context, ownerID, repoID int64) (string, error) {
	p, _, err := db.Get[ProjectPick](ctx, builder.Eq{"owner_id": ownerID, "repo_id": repoID})
	if err != nil || p == nil {
		return "", err
	}
	return p.WorkspaceMode, nil
}

// SetProjectPick saves the person's pick in the repo.
func SetProjectPick(ctx context.Context, ownerID, repoID int64, mode string) error {
	var err error
	for range 2 { // the first pick of two requests at once: the insert that loses tries again as an update
		var p *ProjectPick
		var has bool
		if p, has, err = db.Get[ProjectPick](ctx, builder.Eq{"owner_id": ownerID, "repo_id": repoID}); err != nil {
			return err
		} else if has {
			_, err = db.GetEngine(ctx).ID(p.ID).Cols("workspace_mode").Update(&ProjectPick{WorkspaceMode: mode}) // MySQL counts an unchanged row as none
			return err
		}
		if err = db.Insert(ctx, &ProjectPick{OwnerID: ownerID, RepoID: repoID, WorkspaceMode: mode}); err == nil {
			return nil
		}
	}
	return err
}
