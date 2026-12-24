// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"net/http"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
)

// The pick of a project's new chat: Same files or Own branch, remembered per person and project
// (docs/anorak/agents.md, "Where a chat works").

const (
	PickSameFiles = string(agent.WorkspaceSameFiles)
	PickOwnBranch = "own_branch"
)

var errNotAProjectPick = agentErr(http.StatusNotFound, "not_a_project", "only a project's chats are picked Same files or Own branch")

// ProjectPick is how the doer's next new chat in the project works: their last pick, else Same files.
func ProjectPick(ctx context.Context, doerID int64, repo *repo_model.Repository) (string, error) {
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
		return "", err
	} else if !project {
		return "", errNotAProjectPick
	}
	pick, err := anorak_model.GetProjectPick(ctx, doerID, repo.ID)
	if err != nil || pick != "" {
		return pick, err
	}
	return PickSameFiles, nil
}

// SetProjectPick remembers the doer's pick in the project.
func SetProjectPick(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, pick string) error {
	if pick != PickSameFiles && pick != PickOwnBranch {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "workspace_mode is same_files or own_branch")
	}
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil {
		return err
	} else if !project {
		return errNotAProjectPick
	}
	return anorak_model.SetProjectPick(ctx, doer.ID, repo.ID, pick)
}

// RememberCreatedPick keeps the pick a chat just started with, when its create named one in a project; any other
// create changes nothing.
func RememberCreatedPick(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, named string) error {
	if named != PickSameFiles && named != PickOwnBranch {
		return nil
	}
	if project, err := anorak_model.IsProject(ctx, repo.ID); err != nil || !project {
		return err
	}
	return anorak_model.SetProjectPick(ctx, doer.ID, repo.ID, named)
}
