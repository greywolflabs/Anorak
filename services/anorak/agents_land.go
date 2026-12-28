// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"strings"

	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	repo_module "gitea.dev/modules/repository"
)

// Landing is how a task branch's landing ended: the commit pushed, or why nothing was (an agent.Fix* reason, with
// branch protection's own sentence for FixProtected).
type Landing struct {
	SHA     string
	Reason  string
	Message string
}

// landBeforePush runs between a landing's record and its push, for tests: an error stops there, as a crash would.
var landBeforePush func(context.Context) error

// LandTaskBranch lands the work of a task branch on target in repo as doer, only as a fast-forward of start, the commit
// the task began from (docs/anorak/agents.md, "Fix with an agent", Landing): the branch's tip is read once, must be
// start's descendant, is handed to record before anything is pushed, and that exact commit is pushed with a lease on
// target being start, through the normal push checks as doer. An error is neither landed nor refused: try again.
func LandTaskBranch(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, taskBranch, start, target string, record func(ctx context.Context, sha string) error) (*Landing, error) {
	tip, err := revParseCommit(ctx, repo, git.BranchPrefix+taskBranch)
	if err != nil {
		return nil, err
	} else if tip == "" || tip == start {
		return &Landing{Reason: agent.FixNoChange}, nil
	}
	if from, err := isAncestorCommit(ctx, repo, start, tip); err != nil {
		return nil, err
	} else if !from { // a lease alone would let a rewritten branch replace the history
		return &Landing{Reason: agent.FixRewritten}, nil
	}
	if err := record(ctx, tip); err != nil {
		return nil, err
	}
	if landBeforePush != nil {
		if err := landBeforePush(ctx); err != nil {
			return nil, err
		}
	}
	return pushLanding(ctx, doer, repo, tip, start, target)
}

// pushLanding pushes sha to target in repo as doer, only while target is at start, through the normal push checks:
// LandTaskBranch's push, also of a commit a landing recorded before a crash.
func pushLanding(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, sha, start, target string) (*Landing, error) {
	ref := git.BranchPrefix + target
	err := git.PushFromLocal(ctx, gitrepo.RepoLocalPath(repo), repo, git.PushOptions{
		LocalRefName: sha, Branch: ref, ForceWithLease: ref + ":" + start, Env: repo_module.PushingEnvironment(doer, repo),
	})
	rejected, isRejected := errors.AsType[*git.ErrPushRejected](err)
	switch {
	case err == nil:
		return &Landing{SHA: sha}, nil
	case git.IsErrPushOutOfDate(err), isRejected && !strings.Contains(rejected.StdErr, "[remote rejected]"): // the lease failed
		return &Landing{Reason: agent.FixMoved}, nil
	case isRejected: // the hooks: branch protection, protected files, signing
		return &Landing{Reason: agent.FixProtected, Message: cutBytes(cmp.Or(strings.TrimSpace(rejected.Message), "The push was refused"), 500)}, nil
	}
	return nil, err
}

// cutBytes is s cut to at most n bytes, never inside a character.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
