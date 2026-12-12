// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/runnerfleet"
	"gitea.dev/modules/git"
	"gitea.dev/modules/util"
)

// fleetFile is a file the fleet's drafts and versions count: anything in runners/
func fleetFile(p string) bool { return strings.HasPrefix(p, runnerfleet.Dir+"/") }

// FleetDraft is a draft of the fleet as the Fleet page and the API read it
type FleetDraft struct {
	Repo       *repo_model.Repository // nil before the fleet's first save
	Draft      *Draft
	Task       *anorak_model.AgentTask   // an agent task's draft
	Editor     *FleetEditor              // the Fleet page's files at the draft's head, production's without a draft
	Pull       *issues_model.PullRequest // the draft's open pull request into production
	Review     *DraftReview
	TaskDrafts []DraftRef // every agent task's draft in the fleet repo
}

// fleetRepoOrNil is the fleet repo, nil when there is none
func fleetRepoOrNil(ctx context.Context) (*repo_model.Repository, error) {
	repo, gone, err := FleetRepo(ctx)
	if err != nil || gone {
		return nil, err
	}
	return repo, nil
}

// fleetDraftRef is the draft at branch of the fleet repo the doer may use: their own for "", one of their agent tasks',
// and with anyTask, for a site admin reading or promoting it, any agent task's, as a non-admin driver can't promote
func fleetDraftRef(ctx context.Context, repo *repo_model.Repository, doer *user_model.User, branch string, anyTask bool) (DraftRef, error) {
	if branch == "" {
		return OwnDraft(doer.ID), nil
	}
	ref, ok, err := ResolveDraft(ctx, repo, branch)
	if err != nil {
		return ref, err
	}
	if ok && (ref.OwnerID == doer.ID || anyTask && doer.IsAdmin && ref.Task != nil) {
		return ref, nil
	}
	return ref, util.ErrNotExist
}

// ReadFleetDraft reads a draft of the fleet: the doer's own for "", or an agent task's
func ReadFleetDraft(ctx context.Context, doer *user_model.User, branch string) (*FleetDraft, error) {
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return nil, err
	}
	out := &FleetDraft{Repo: repo, Editor: &FleetEditor{Files: []FleetEditorFile{}}}
	if repo == nil || repo.IsEmpty {
		if branch != "" {
			return nil, util.ErrNotExist
		}
		out.Draft = &Draft{Branch: OwnDraft(doer.ID).Branch}
		return out, nil
	}
	ref, err := fleetDraftRef(ctx, repo, doer, branch, true)
	if err != nil {
		return nil, err
	}
	out.Task = ref.Task
	if out.Draft, err = readDraft(ctx, repo, ref.Branch, fleetFile, false); err != nil {
		return nil, err
	}
	shown := util.Iif(out.Draft.Exists(), ref.Branch, repo.DefaultBranch)
	out.Editor = &FleetEditor{Repo: repo.FullName(), RepoID: repo.ID, RepoLink: repo.Link(), Branch: shown, Files: []FleetEditorFile{}}
	if err := out.Editor.read(ctx, repo, shown); err != nil {
		return nil, err
	}
	if out.Draft.Exists() {
		pr, has, err := DraftPull(ctx, repo, ref.Branch)
		if err != nil {
			return nil, err
		} else if has {
			if out.Review, err = ReadDraftReview(ctx, repo, pr); err != nil {
				return nil, err
			}
			out.Pull = pr
		}
	}
	if out.TaskDrafts, err = TaskDrafts(ctx, repo, util.Iif[int64](doer.IsAdmin, 0, doer.ID)); err != nil {
		return nil, err
	}
	return out, nil
}

// FleetDraftAt is what a draft branch of the fleet repo changes against production
func FleetDraftAt(ctx context.Context, repo *repo_model.Repository, branch string) (*Draft, error) {
	return readDraft(ctx, repo, branch, fleetFile, false)
}

// FleetDraftSave is a Fleet page's unsaved changes going into a draft
type FleetDraftSave struct {
	Doer   *user_model.User
	Branch string // the draft: the doer's own for "", or one of their agent tasks'
	Head   string // the draft's head the files were read at; "" for files read from production, which start the doer's draft
	Files  []ProposalFile
}

// SaveFleetDraft writes the changes as one commit by the doer on the draft, on the head the page read, or for files read
// from production as their new draft branch; the fleet's first save makes its hidden repo. Files that don't validate
// save as they are; nothing applies.
func SaveFleetDraft(ctx context.Context, in *FleetDraftSave) (string, error) {
	if err := checkFleetFiles(in.Files, "save"); err != nil {
		return "", err
	}
	if in.Head == "" && in.Branch != "" {
		return "", &ProposalFieldError{Field: "head", Message: "an agent task's draft takes the head its files were read at"}
	}
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return "", err
	}
	if repo == nil || repo.IsEmpty {
		if in.Head != "" {
			return "", util.ErrNotExist
		}
		if err := anorak_model.WithFleet(ctx, func(ctx context.Context) (err error) {
			repo, err = EnsureFleetRepo(ctx, in.Doer)
			return err
		}); err != nil {
			return "", err
		}
	}
	ref, err := fleetDraftRef(ctx, repo, in.Doer, in.Branch, false)
	if err != nil {
		return "", err
	}
	release, err := draftLock(ctx, repo.ID, ref.Branch)
	if err != nil {
		return "", err
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	from, moved := ref.Branch, &ProposalStale{Message: ref.staleMessage()}
	if in.Head == "" {
		if gitRepo.IsBranchExist(ctx, ref.Branch) {
			return "", &DraftExists{Branch: ref.Branch}
		}
		from, moved = repo.DefaultBranch, &ProposalStale{Message: "you saved a draft in another tab or on another device meanwhile"}
	}
	commit, err := gitRepo.GetBranchCommit(ctx, from)
	if git.IsErrNotExist(err) || errors.Is(err, util.ErrNotExist) {
		return "", moved // discarded or promoted since the page read it
	} else if err != nil {
		return "", err
	}
	if in.Head != "" && commit.ID.String() != in.Head {
		return "", moved
	}
	files, _, err := fleetChangeset(ctx, gitRepo, commit, from, in.Files, true)
	if err != nil {
		return "", err
	}
	if len(files) == 0 {
		return "", &ProposalFieldError{Field: "content", Message: "there is nothing to save: the changes are the files as they are"}
	}
	head, err := commitOnto(ctx, in.Doer, repo, from, ref.Branch, draftMessage(files), commit.ID.String(), files, func(context.Context) error { return nil }, moved)
	if refused, ok := errors.AsType[*ProposalFieldError](err); ok && refused.Field == "pull" {
		return "", &ProposalRefused{Message: "the fleet repository's branch rules keep you from saving to " + ref.Branch}
	}
	return head, err
}

// DiscardFleetDraft deletes a draft of the doer's ("" for their own) at the head their page read
func DiscardFleetDraft(ctx context.Context, doer *user_model.User, branch, head string) error {
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return err
	} else if repo == nil {
		return util.ErrNotExist
	}
	return DiscardDraft(ctx, doer, repo, branch, head)
}

// UpdateFleetDraft brings production's changes into a draft of the doer's ("" for their own), as UpdateDraft does
func UpdateFleetDraft(ctx context.Context, doer *user_model.User, branch, head string, choices map[string]string) (string, error) {
	repo, err := fleetRepoOrNil(ctx)
	if err != nil {
		return "", err
	} else if repo == nil {
		return "", util.ErrNotExist
	}
	return UpdateDraft(ctx, doer, repo, branch, head, choices)
}
