// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strings"

	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/container"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// Project marks a repo made from a name as a project (docs/anorak/agents.md, "Projects"): a repo is one when it has a
// row here, whatever its parts, name or owner are.
type Project struct {
	ID          int64              `xorm:"pk autoincr"`
	RepoID      int64              `xorm:"UNIQUE NOT NULL"`
	OwnerID     int64              `xorm:"INDEX NOT NULL"`
	Name        string             `xorm:"VARCHAR(255) NOT NULL"` // as typed
	LowerName   string             `xorm:"VARCHAR(255) NOT NULL"`
	CreatedUnix timeutil.TimeStamp `xorm:"created"`
}

func (*Project) TableName() string { return "anorak_project" }

func init() {
	db.RegisterModel(new(Project))
}

// ErrIsProject refuses to make a project a pipeline repo.
var ErrIsProject = errors.New("a project can't be a pipeline repository")

// MarkProject marks a repo as the project name, in the transaction that makes the repo.
func MarkProject(ctx context.Context, repo *repo_model.Repository, name string) error {
	return db.Insert(ctx, &Project{RepoID: repo.ID, OwnerID: repo.OwnerID, Name: name, LowerName: strings.ToLower(name)})
}

// ProjectOf is the repo's project, nil for a code repo.
func ProjectOf(ctx context.Context, repoID int64) (*Project, error) {
	p, _, err := db.Get[Project](ctx, builder.Eq{"repo_id": repoID})
	return p, err
}

// IsProject reports whether the repo is a project.
func IsProject(ctx context.Context, repoID int64) (bool, error) {
	return db.Exist[Project](ctx, builder.Eq{"repo_id": repoID})
}

// ProjectsOf are the projects among the repos, by repo ID.
func ProjectsOf(ctx context.Context, repoIDs []int64) (map[int64]*Project, error) {
	byRepo := map[int64]*Project{}
	if len(repoIDs) == 0 {
		return byRepo, nil
	}
	var rows []*Project
	if err := db.GetEngine(ctx).Where(builder.In("repo_id", repoIDs)).Find(&rows); err != nil {
		return nil, err
	}
	for _, p := range rows {
		byRepo[p.RepoID] = p
	}
	return byRepo, nil
}

// HasProjectNamed reports whether the owner has a project of that name besides the repo except, whatever its case. One
// whose making was cut short, so its repo never got ready, holds no name.
func HasProjectNamed(ctx context.Context, ownerID int64, name string, except int64) (bool, error) {
	return db.GetEngine(ctx).Table(new(Project)).Join("INNER", "repository", "`repository`.id = `anorak_project`.repo_id").
		Where(builder.Eq{"`anorak_project`.owner_id": ownerID, "`anorak_project`.lower_name": strings.ToLower(name)}.
			And(builder.Neq{"`anorak_project`.repo_id": except, "`repository`.status": repo_model.RepositoryBeingMigrated})).Exist()
}

// Who can see a repo's chats, as its viewer is told.
const (
	SeenByOnlyYou = "only_you"
	SeenByOthers  = "others"
)

// ReposSeenBy says of each repo, by ID, whether only the viewer can see its chats: it is private and theirs, and no
// collaborator and no team was added. Site admins aren't counted.
func ReposSeenBy(ctx context.Context, viewer *user_model.User, repos ...*repo_model.Repository) (map[int64]string, error) {
	seen := make(map[int64]string, len(repos))
	var own []int64
	for _, r := range repos {
		seen[r.ID] = SeenByOthers
		if viewer != nil && r.IsPrivate && r.OwnerID == viewer.ID {
			own = append(own, r.ID)
		}
	}
	if len(own) == 0 {
		return seen, nil
	}
	shared := container.Set[int64]{}
	for _, table := range []string{"collaboration", "team_repo"} {
		var ids []int64
		if err := db.GetEngine(ctx).Table(table).Where(builder.In("repo_id", own)).Cols("repo_id").Find(&ids); err != nil {
			return nil, err
		}
		shared.AddMultiple(ids...)
	}
	for _, id := range own {
		if !shared.Contains(id) {
			seen[id] = SeenByOnlyYou
		}
	}
	return seen, nil
}

// RenameProject sets the name of the repo's project.
func RenameProject(ctx context.Context, repoID int64, name string) error {
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).Cols("name", "lower_name").Update(&Project{Name: name, LowerName: strings.ToLower(name)})
	return err
}

// UnmarkProject makes the repo a code repository: its mark goes, and with it everyone's remembered pick for it.
func UnmarkProject(ctx context.Context, repoID int64) error {
	if _, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).Delete(new(ProjectPick)); err != nil {
		return err
	}
	_, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repoID}).Delete(new(Project))
	return err
}
