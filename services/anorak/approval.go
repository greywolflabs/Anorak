// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/util"
	actions_service "gitea.dev/services/actions"
)

// isActionsBot reports whether u is the Actions bot. As in Actions, its events start nothing, so a CI file that pushes
// with its token cannot start itself again.
func isActionsBot(u *user_model.User) bool {
	return u != nil && u.ID == user_model.ActionsUserID
}

// isForkPullRequest is Actions' rule: anything but a pull request between two branches of one repo, since anyone who
// can read a repo can open an AGit one.
func isForkPullRequest(pr *issues_model.PullRequest) bool {
	return pr.Flow != issues_model.PullRequestFlowGithub || pr.IsFromFork()
}

// pullNeedsApproval asks needsApproval about whoever caused the event and the pull request's author, as Actions does.
func pullNeedsApproval(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) (bool, error) {
	if err := pr.LoadIssue(ctx); err != nil {
		return false, err
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		return false, err
	}
	users := []*user_model.User{doer}
	if pr.Issue.PosterID != doer.ID {
		users = append(users, pr.Issue.Poster)
	}
	return needsApproval(ctx, pr.BaseRepo, users...)
}

// needsApproval is Actions' rule for a fork pull request: a restricted user always needs approval, and anyone else
// unless they can write Actions or had a pull request merged in repo.
func needsApproval(ctx context.Context, repo *repo_model.Repository, users ...*user_model.User) (bool, error) {
	for _, u := range users {
		if u.IsRestricted {
			return true, nil
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
		if err != nil {
			return false, err
		}
		if perm.CanWrite(unit_model.TypeActions) {
			continue
		}
		if merged, err := issues_model.HasMergedPullRequestInRepo(ctx, repo.ID, u.ID); err != nil {
			return false, err
		} else if !merged {
			return true, nil
		}
	}
	return false, nil
}

// writeNeedsApproval reports whether runs of an event u caused wait for approval: u can't write the repo's code, such as
// an organization member whose team may only publish packages (TJ, issue 748 2a).
func writeNeedsApproval(ctx context.Context, repo *repo_model.Repository, u *user_model.User) (bool, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, u)
	if err != nil {
		return false, err
	}
	return !perm.CanWrite(unit_model.TypeCode), nil
}

// ApproveRun approves run's Actions run when it waits for approval.
func ApproveRun(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, run *anorak_model.Run) error {
	if run.Status.IsDone() {
		return nil
	}
	files, err := anorak_model.ListRunFiles(ctx, run.ID)
	if err != nil {
		return err
	}
	var ids []int64
	for _, f := range files {
		actionRun, err := actions_model.GetRunByRepoAndID(ctx, run.RepoID, f.ActionRunID)
		if errors.Is(err, util.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if actionRun.IsAwaitingApproval() {
			ids = append(ids, actionRun.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := actions_service.ApproveRuns(ctx, repo, doer, ids); err != nil {
		return err
	}
	// an approved run whose jobs all skip can finish the run during ApproveRuns; keep that final status
	if run, err = anorak_model.GetRun(ctx, run.ID); err != nil {
		return err
	} else if !run.Status.IsDone() {
		postRunStatus(ctx, run, commitstatus.CommitStatusPending, "Running")
	}
	return nil
}
