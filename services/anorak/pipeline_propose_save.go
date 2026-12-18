// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
	files_service "gitea.dev/services/repository/files"
)

// ProposalCheckSave is Save to the branch: the changes as one commit straight onto the page's branch.
type ProposalCheckSave struct {
	CanSave bool   `json:"can_save"`
	Why     string `json:"why,omitempty"`
}

// saveOffered reports whether Save to the branch is a choice for in: a code writer's changes to nothing but a code
// repository's workflow files, on a branch heading no open pull request (Add to #N takes them there).
func saveOffered(ctx context.Context, in *ProposalInput) (bool, error) {
	if in.Fork || in.OwnDrafts || in.goesLive() || in.Branch == "" || len(in.Files) == 0 {
		return false, nil
	}
	for _, f := range in.Files {
		if !IsWorkflowFilePath(f.Path) || f.From != "" && !IsWorkflowFilePath(f.From) {
			return false, nil
		}
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, in.CIRepo.ID); err != nil || isCI { // production has its own Save
		return false, err
	}
	prs, err := issues_model.GetUnmergedPullRequestsByHeadInfo(ctx, in.CIRepo.ID, in.Branch)
	return len(prs) == 0, err
}

// branchSaveBlocked says why the branch's rules keep doer from saving files straight onto it, "" when nothing does: a rule
// asking for reviews or status checks, which only a pull request gets, or one keeping them from pushing the files.
func branchSaveBlocked(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, doer *user_model.User, branch string, files []ProposalFile) (string, error) {
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, repo.ID, branch)
	if err != nil {
		return "", err
	}
	if rule != nil && (rule.RequiredApprovals > 0 || rule.EnableStatusCheck) {
		return branch + " asks for reviews or checks before changes land: open a pull request into it", nil
	}
	err = files_service.VerifyBranchProtection(ctx, repo, gitRepo, doer, branch, touchedPaths(files))
	if field, ok := errors.AsType[*ProposalFieldError](pushRefusal(err, branch)); ok {
		return field.Message, nil
	}
	return "", err
}

// checkSave answers why in's changes can't be saved straight onto its branch now, as field save.
func checkSave(ctx context.Context, in *ProposalInput, gitRepo *git.Repository, files []ProposalFile) error {
	if offered, err := saveOffered(ctx, in); err != nil {
		return err
	} else if !offered {
		return &ProposalFieldError{Field: "save", Message: "these changes can't be saved straight to " + in.Branch + ": open a pull request"}
	}
	why, err := branchSaveBlocked(ctx, in.CIRepo, gitRepo, in.Doer, in.Branch, files)
	if err != nil {
		return err
	} else if why != "" {
		return &ProposalFieldError{Field: "save", Message: why}
	}
	return nil
}

// saveToBranch writes the changeset, checked at the head p.ref, as one commit by the person straight onto the page's
// branch, and answers the commit. The rules are checked again right before the push, which only fast-forwards.
func saveToBranch(ctx context.Context, in *ProposalInput, message string, p *proposal) (*ProposalPull, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.CIRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if err := checkSave(ctx, in, gitRepo, p.files); err != nil {
		return nil, err
	}
	moved := &ProposalRefused{Message: in.Branch + " moved on while your changes were being saved, so nothing was saved: try again"}
	head, err := commitOnto(ctx, in.Doer, in.CIRepo, in.Branch, in.Branch, message, p.ref.Commit, p.files, func(ctx context.Context) error { return checkSave(ctx, in, gitRepo, p.files) }, moved)
	if field, ok := errors.AsType[*ProposalFieldError](err); ok && field.Field == "pull" { // commitOnto's own protection check
		return nil, &ProposalFieldError{Field: "save", Message: field.Message}
	} else if err != nil {
		return nil, err
	}
	saved := &ProposalPull{URL: in.CIRepo.HTMLURL() + "/commit/" + util.PathEscapeSegments(head), Saved: true, Commit: head}
	if err := checkWritten(ctx, in.CIRepo, head, p.files, ReadPipelineSource, ""); err != nil { // can't differ, as written
		saved.Warn = fmt.Sprintf("but reading it back failed (%v): check the commit", err)
	}
	return saved, nil
}
