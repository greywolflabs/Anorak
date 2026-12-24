// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/git"
)

// ProjectPathKind says whether p is a folder ("folder") or anything else ("file") at the state's commit; a path the
// commit doesn't have is ErrNoProjectState.
func ProjectPathKind(ctx context.Context, repo *repo_model.Repository, s *ProjectState, p string) (string, error) {
	if p == "" {
		return "folder", nil
	} else if !cleanTreePath(p) {
		return "", ErrNoProjectState
	}
	gitRepo, err := git.OpenRepository(ctx, repo)
	if err != nil {
		return "", err
	}
	defer gitRepo.Close()
	commit, err := gitRepo.GetCommit(ctx, s.SHA)
	if err != nil {
		return "", err
	}
	entry, err := commit.GetTreeEntryByPath(ctx, gitRepo, p)
	if git.IsErrNotExist(err) {
		return "", ErrNoProjectState
	} else if err != nil {
		return "", err
	}
	if entry.IsDir() {
		return "folder", nil
	}
	return "file", nil
}

// ProjectRefState is the state a code page's ref names, once the reader may read it: the main branch now, a chat's
// branch now, or the commit any other ref is at (which may be a chat's state when only its branch holds it).
func ProjectRefState(ctx context.Context, perm access_model.Permission, repo *repo_model.Repository, ref git.RefName, commitID string) (*ProjectState, error) {
	if ref.IsBranch() {
		branch := ref.BranchName()
		if branch == repo.DefaultBranch {
			return ProjectStateOf(ctx, perm, repo, 0, "")
		}
		tasks, err := anorak_model.AgentTasksOnBranches(ctx, repo.ID, []string{branch})
		if err != nil {
			return nil, err
		} else if len(tasks) > 0 {
			return ProjectStateOf(ctx, perm, repo, tasks[0].Index, "")
		}
	}
	return ProjectStateOf(ctx, perm, repo, 0, commitID)
}
