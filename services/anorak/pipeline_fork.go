// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"strings"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	repo_module "gitea.dev/modules/repository"
	repo_service "gitea.dev/services/repository"
)

// ProposalFork is the fork in the person's own account that a proposal by someone who can't write the repo goes
// through, as Gitea's editor forks for a reader.
type ProposalFork struct {
	Repo   string `json:"repo"`   // its full name, or the name a new one gets
	Exists bool   `json:"exists"` // else Propose makes it
}

// ForkFor is the fork doer proposes to repo through, or why they can't ("" with a fork).
func ForkFor(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*ProposalFork, string, error) {
	_, f, why, err := proposalFork(ctx, &ProposalInput{Doer: doer, CIRepo: repo})
	return f, why, err
}

// proposalFork is ForkFor with the fork itself, nil when Propose makes it.
func proposalFork(ctx context.Context, in *ProposalInput) (*repo_model.Repository, *ProposalFork, string, error) {
	fork, name, why, err := forkState(ctx, in.Doer, in.CIRepo)
	switch {
	case err != nil || why != "":
		return nil, nil, why, err
	case fork != nil:
		return fork, &ProposalFork{Repo: fork.FullName(), Exists: true}, "", nil
	}
	return nil, &ProposalFork{Repo: in.Doer.Name + "/" + name}, "", nil
}

// forkState is doer's fork of repo, else the name a new one gets, or why there can be none.
func forkState(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (fork *repo_model.Repository, name, why string, err error) {
	if !repo.UnitEnabled(ctx, unit.TypePullRequests) {
		return nil, "", "pull requests are off in this repository", nil
	}
	if user_model.IsUserBlockedBy(ctx, doer, repo.OwnerID) {
		return nil, "", "the repository's owner blocked you", nil
	}
	if fork = repo_model.GetForkedRepo(ctx, doer.ID, repo.ID); fork != nil {
		if !fork.CanContentChange() {
			return nil, "", "your fork " + fork.FullName() + " is archived or a mirror", nil
		}
		return fork, "", "", nil
	}
	if !repo_module.CanUserForkBetweenOwners(repo.OwnerID, doer.ID) {
		return nil, "", "you can't fork a repository of your own", nil
	}
	if !doer.CanForkRepoIn(doer) {
		return nil, "", errRepoLimit, nil
	}
	name, err = freeRepoName(ctx, doer.ID, repo.Name)
	return nil, name, "", err
}

const errRepoLimit = "you have as many repositories as you may, so no fork can be made"

// freeRepoName is name, else name-1 … name-999, the first doer has no repository of, as Gitea's editor names a fork.
func freeRepoName(ctx context.Context, ownerID int64, name string) (string, error) {
	for i := range 1000 {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s-%d", name, i)
		}
		_, err := repo_model.GetRepositoryByName(ctx, ownerID, candidate)
		if repo_model.IsErrRepoNotExist(err) {
			return candidate, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", &ProposalRefused{Message: "no free name is left for a fork in your account"}
}

// forkOf finds or makes doer's fork of repo, as ForkToEditPost does: only the default branch, the rest comes with the
// proposal's push.
func forkOf(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) (*repo_model.Repository, error) {
	fork, name, why, err := forkState(ctx, doer, repo)
	if err != nil || fork != nil {
		return fork, err
	} else if why != "" {
		return nil, &ProposalRefused{Message: why}
	}
	made, err := repo_service.ForkRepository(ctx, doer, doer, repo_service.ForkRepoOptions{
		BaseRepo: repo, Name: name, Description: repo.Description, SingleBranch: repo.DefaultBranch,
	})
	switch {
	case repo_service.IsErrForkAlreadyExist(err): // made meanwhile
		if made = repo_model.GetForkedRepo(ctx, doer.ID, repo.ID); made != nil {
			return made, nil
		}
	case repo_model.IsErrRepoAlreadyExist(err):
		return nil, &ProposalRefused{Message: "a repository named " + doer.Name + "/" + name + " was just made: try again"}
	case repo_model.IsErrReachLimitOfRepo(err):
		return nil, &ProposalRefused{Message: errRepoLimit}
	case errors.Is(err, user_model.ErrBlockedUser):
		return nil, &ProposalRefused{Message: "the repository's owner blocked you"}
	}
	return made, err
}

// proposeThroughFork writes the changeset, checked at p.ref, as one commit by the person on a new branch of their fork
// and opens a pull request from it into the page's branch. The new branch starts at exactly the checked commit and is
// made only if no branch has the name, and the commit only fast-forwards it, so what lands is what was checked.
func proposeThroughFork(ctx context.Context, in *ProposalInput, title string, p *proposal) (*ProposalPull, error) {
	if in.AddToPull != 0 {
		return nil, &ProposalFieldError{Field: "pull", Message: "only people who can change this repository's code add to its pull requests: open a new one from your fork"}
	}
	fork, err := forkOf(ctx, in.Doer, in.CIRepo)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, fork)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if err := checkNewBranch(ctx, fork, gitRepo, in.NewBranch, ""); err != nil {
		return nil, err
	}
	ref := git.BranchPrefix + in.NewBranch
	if err := git.PushManaged(ctx, in.CIRepo, fork, git.PushOptions{
		Branch: p.ref.Commit + ":" + ref, ForceWithLease: ref + ":", Env: repo_module.PushingEnvironment(in.Doer, fork),
	}); err != nil {
		if rejected, ok := errors.AsType[*git.ErrPushRejected](err); ok && strings.Contains(rejected.StdErr, "stale info") {
			return nil, &ProposalFieldError{Field: "branch", Message: "a branch with this name was just made in your fork: pick another name"}
		}
		return nil, proposalWriteError(err)
	}
	drop := func(head string, cause error) error {
		return dropProposalBranch(ctx, in.Doer, fork, gitRepo, in.NewBranch, head, cause)
	}
	head, err := commitOnBranch(ctx, in.Doer, fork, in.NewBranch, title, p.ref.Commit, p.files, func(context.Context) error { return nil })
	if err != nil {
		return nil, drop(p.ref.Commit, err)
	}
	if err := checkWritten(ctx, fork, head, p.files, ReadPipelineSource, ": nothing was proposed"); err != nil {
		return nil, drop(head, err)
	}
	pr, err := openPull(ctx, in.Doer, fork, in.CIRepo, in.NewBranch, in.Branch, p.ref.Commit, title, proposalBody(in.Files, p.old))
	if err != nil { // NewPullRequest can fail after saving the pull request, which then stands with its branch
		saved, getErr := issues_model.GetUnmergedPullRequest(ctx, fork.ID, in.CIRepo.ID, in.NewBranch, in.Branch, issues_model.PullRequestFlowGithub)
		switch {
		case getErr == nil:
			log.Error("%s proposal pull request %s#%d from %s opened with an error: %v", logPrefix, in.CIRepo.FullName(), saved.Index, fork.FullName(), err)
			pr, err = saved, nil
		case !issues_model.IsErrPullRequestNotExist(getErr):
			return nil, proposalKept(fork.FullName()+":"+in.NewBranch, err, getErr)
		}
	}
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		err = &ProposalRefused{Message: "the repository doesn't take a pull request from you"}
	}
	if err != nil {
		return nil, drop(head, err)
	}
	return &ProposalPull{Number: pr.Index, URL: pullLink(in.CIRepo, pr.Index), Fork: fork.FullName()}, nil
}
