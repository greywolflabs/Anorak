// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"time"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/setting"
)

// starterColor is the starter project's colour, as the mockup draws it.
const starterColor = "purple"

// EnsureStarterProject makes the doer their starter project, named name with about in its README, once
// (docs/anorak/agents.md, "Projects on Home"): nothing when the instance makes none, the doer may make no project, or
// they had theirs. A project of theirs that already has the name counts as theirs. It answers the project's repo ID
// when this call made it, else 0.
func EnsureStarterProject(ctx context.Context, doer *user_model.User, name, about string) (int64, error) {
	if !setting.AnorakAgents.StarterProject {
		return 0, nil
	}
	if had, err := hadStarterProject(ctx, doer.ID); err != nil || had {
		return 0, err
	}
	if can, err := CanMakeProjects(ctx, doer); err != nil || !can {
		return 0, err
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_starter_project_%d", doer.ID)) // two tabs at once make one
	if err != nil {
		return 0, err
	}
	defer release()
	if had, err := hadStarterProject(ctx, doer.ID); err != nil || had {
		return 0, err
	}
	if has, err := anorak_model.HasProjectNamed(ctx, doer.ID, name, 0); err != nil {
		return 0, err
	} else if has {
		return 0, anorak_model.InsertStarterProject(ctx, doer.ID, 0)
	}
	var recorded int64
	made, err := makeProject(ctx, doer, NewProject{Name: name, Color: starterColor, About: about}, func(ctx context.Context, repo *repo_model.Repository) error {
		if err := anorak_model.InsertStarterProject(ctx, doer.ID, repo.ID); err != nil { // another process made it first
			return err
		}
		recorded = repo.ID
		return nil
	})
	if err == nil {
		publishAgentTasks(doer.ID) // the doer's other open pages list it
		return made.ID, nil
	}
	if ae, ok := errors.AsType[*AgentError](err); ok && ae.Code == "name_taken" {
		return 0, anorak_model.InsertStarterProject(ctx, doer.ID, 0)
	}
	if recorded != 0 { // its repository is gone with the failure: the next visit tries again
		return 0, errors.Join(err, anorak_model.DropStarterProject(ctx, doer.ID, recorded))
	}
	if had, hadErr := anorak_model.StarterProjectOf(ctx, doer.ID); hadErr != nil {
		return 0, errors.Join(err, hadErr)
	} else if had != nil {
		return 0, nil // another process made it first
	}
	return 0, err
}

// starterCutShort is how long a starter's repository may still be being made before its making counts as cut short.
const starterCutShort = time.Hour

// hadStarterProject reports whether the person had their starter project. One whose making a crash cut short, so its
// repository never became ready, doesn't count: its record goes, and the next make gets the next free address.
func hadStarterProject(ctx context.Context, userID int64) (bool, error) {
	had, err := anorak_model.StarterProjectOf(ctx, userID)
	if err != nil || had == nil || had.RepoID == 0 {
		return had != nil, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, had.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return true, nil // deleted: final
	} else if err != nil {
		return false, err
	}
	if repo.Status != repo_model.RepositoryBeingMigrated || time.Since(repo.CreatedUnix.AsTime()) < starterCutShort {
		return true, nil
	}
	return false, anorak_model.DropStarterProject(ctx, userID, had.RepoID)
}

// StarterProjectID is the repo of the doer's starter project, 0 when they have none.
func StarterProjectID(ctx context.Context, doerID int64) (int64, error) {
	s, err := anorak_model.StarterProjectOf(ctx, doerID)
	if err != nil || s == nil {
		return 0, err
	}
	return s.RepoID, nil
}
