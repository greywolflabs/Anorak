// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repository

import (
	"context"
	"errors"

	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/util"
)

// ErrBranchMoved refuses DeleteBranchAt: the branch's head isn't the one asked for.
var ErrBranchMoved = errors.New("the branch moved")

// DeleteBranchAt deletes branchName as DeleteBranch does, only while its head is commitID: git removes the ref only
// at that value, so a push landing meanwhile keeps it. keep runs in the same transaction first and can refuse.
func DeleteBranchAt(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, gitRepo *git.Repository, branchName, commitID string, keep func(context.Context) error) error {
	if err := repo.MustNotBeArchived(); err != nil {
		return err
	}
	if err := CanDeleteBranch(ctx, repo, branchName, doer); err != nil {
		return err
	}
	branchCommit, err := gitRepo.GetBranchCommit(ctx, branchName)
	if errors.Is(err, util.ErrNotExist) || git.IsErrNotExist(err) {
		// a delete whose ref went but whose transaction didn't commit left the branch listed
		if active, err := git_model.IsBranchExist(ctx, repo.ID, branchName); err != nil {
			return err
		} else if active {
			if err := git_model.MarkBranchAsDeleted(ctx, repo.ID, branchName, doer.ID); err != nil {
				return err
			}
		}
		return git.ErrBranchNotExist{Name: branchName}
	} else if err != nil {
		return err
	}
	if branchCommit.ID.String() != commitID {
		return ErrBranchMoved
	}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if err := keep(ctx); err != nil {
			return err
		}
		if active, err := git_model.IsBranchExist(ctx, repo.ID, branchName); err != nil {
			return err
		} else if active {
			if err := git_model.MarkBranchAsDeleted(ctx, repo.ID, branchName, doer.ID); err != nil {
				return err
			}
		}
		if _, _, err := gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments(git.BranchPrefix+branchName, commitID).WithRepo(repo).RunStdString(ctx); err != nil {
			if !git.IsBranchExist(ctx, repo, branchName) {
				return git.ErrBranchNotExist{Name: branchName}
			}
			return ErrBranchMoved
		}
		return nil
	})
	if err != nil {
		return err
	}
	deleteBranchSuccessPostProcess(doer, repo, branchName, branchCommit)
	return nil
}
