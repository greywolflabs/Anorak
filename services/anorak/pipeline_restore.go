// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	repo_service "gitea.dev/services/repository"
)

// RestoreInput is a Restore of one of production's versions: all of it, or one file of it.
type RestoreInput struct {
	Doer       *user_model.User
	Perm       access_model.Permission
	Repo       *repo_model.Repository
	Version    string // the version's commit
	File       string // the one file put back, "" for everything
	Production string // production's head the dialog showed
	Note       string
	// Reviewers and Teams are who to ask when production asks for approvals first, or the doer may not promote
	Reviewers []int64
	Teams     []int64
}

// restoreSource is what a check or restore puts back.
type restoreSource struct {
	version, file string
	plan          *restorePlan // set once prepared
}

// restorePlan is a Restore's changeset against production as it is.
type restorePlan struct {
	version    *Version
	production string
	changes    []DraftChange
}

// RestoreNote is the note a Restore of version n suggests, which History then shows.
func RestoreNote(n int) string { return fmt.Sprintf("Restore version %d", n) }

func restoreLock(ctx context.Context, repoID, userID int64) (globallock.ReleaseFunc, error) {
	return globallock.Lock(ctx, fmt.Sprintf("anorak_restore:%d:%d", repoID, userID))
}

// RestorePull is the person's open pull request from their restore branch into production, if there is one.
func RestorePull(ctx context.Context, repo *repo_model.Repository, userID int64) (*issues_model.PullRequest, bool, error) {
	pr, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, repo.ID, putlive.RestoreBranch(userID), repo.DefaultBranch, issues_model.PullRequestFlowGithub)
	if issues_model.IsErrPullRequestNotExist(err) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return pr, true, pr.LoadIssue(ctx)
}

// RestoreWaiting refuses a Restore while the person's earlier one waits for review.
type RestoreWaiting struct{ Pull *Promoted }

func (e *RestoreWaiting) Error() string {
	return fmt.Sprintf("your earlier restore is still waiting: #%d. Take it back or wait for it first", e.Pull.Number)
}

func refuseWaitingRestore(ctx context.Context, repo *repo_model.Repository, userID int64) error {
	pr, has, err := RestorePull(ctx, repo, userID)
	if err != nil || !has {
		return err
	}
	return &RestoreWaiting{Pull: &Promoted{Number: pr.Index, URL: pullLink(repo, pr.Index), Waiting: true}}
}

// restoreChanges are the changes that put production back to the version: every pipeline, node and server file, or the
// one file, as it was then (removed when the version had none).
func restoreChanges(ctx context.Context, repo *repo_model.Repository, gitRepo *git.Repository, production, version, file string) ([]DraftChange, error) {
	if file == "" {
		return draftChanges(ctx, gitRepo, production, version, pipelineFile)
	}
	if k := fileKind(file); k == "" || k == kindWorkflow {
		return nil, util.ErrNotExist
	}
	blob := func(at string) (string, bool, error) {
		id, err := PipelineFileBlobID(ctx, repo, at, file)
		if git.IsErrNotExist(err) {
			return "", false, nil
		}
		return id, err == nil, err
	}
	then, hadIt, err := blob(version)
	if err != nil {
		return nil, err
	}
	now, hasIt, err := blob(production)
	if err != nil {
		return nil, err
	}
	switch {
	case hadIt && hasIt && then != now:
		return []DraftChange{{Path: file, Op: "update"}}, nil
	case hadIt && !hasIt:
		return []DraftChange{{Path: file, Op: "create"}}, nil
	case !hadIt && hasIt:
		return []DraftChange{{Path: file, Op: "delete"}}, nil
	}
	return nil, nil
}

// prepareRestoreProposal is a Restore as a changeset on production's head, checked as Promote checks a draft: the
// files validated, and the start rules read as production will have them.
func prepareRestoreProposal(ctx context.Context, in *ProposalInput) (*proposal, error) {
	src := in.restore
	v, err := VersionAt(ctx, in.CIRepo, src.version)
	if err != nil {
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.CIRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	production, err := gitRepo.GetBranchCommitID(ctx, in.CIRepo.DefaultBranch)
	if err != nil {
		return nil, err
	}
	changes, err := restoreChanges(ctx, in.CIRepo, gitRepo, production, v.Commit, src.file)
	if err != nil {
		return nil, err
	}
	if len(changes) == 0 {
		return nil, &ProposalRefused{Message: fmt.Sprintf("production is already as it was in version %d", v.Number)}
	}
	p := &proposal{ref: PipelineRef{Type: "branch", Name: in.CIRepo.DefaultBranch, Commit: production}, old: map[string][]byte{}}
	drafts := make(map[string]FileDraft, len(changes))
	for _, c := range changes {
		f := ProposalFile{Path: c.Path, From: c.From, Op: c.Op}
		if c.Op != "create" {
			if p.old[c.Path], err = readDraftFile(ctx, in.CIRepo, production, f.at()); err != nil {
				return nil, err
			}
			if f.Blob, err = PipelineFileBlobID(ctx, in.CIRepo, production, f.at()); err != nil {
				return nil, err
			}
		}
		if c.Op != "delete" {
			if f.Content, err = readDraftFile(ctx, in.CIRepo, v.Commit, c.Path); err != nil {
				return nil, err
			}
		}
		p.files = append(p.files, f)
		drafts[f.Path] = FileDraft{Op: f.Op, From: f.From, Content: string(f.Content)}
	}
	if err := CheckChangeset(drafts); err != nil {
		return nil, err
	}
	slices.SortStableFunc(p.files, func(a, b ProposalFile) int { return opOrder[a.Op] - opOrder[b.Op] })
	if err := validateChangeset(ctx, in.CIRepo, production, p.files); err != nil {
		return nil, err
	}
	if p.starts, err = restoreStartRules(ctx, in.Doer, in.CIRepo, gitRepo, production, v.Commit, src.file, changes); err != nil {
		return nil, err
	}
	src.plan = &restorePlan{version: v, production: production, changes: changes}
	in.Files = p.files
	return p, nil
}

// restoreStartRules checks the start rules a Restore brings, as draftStartRules does: all
// of the version's, or production's with the one file's as it was.
func restoreStartRules(ctx context.Context, doer *user_model.User, store *repo_model.Repository, gitRepo *git.Repository, production, version, file string, changes []DraftChange) (startRulesOutcome, error) {
	if is, err := anorak_model.IsPipelineRepo(ctx, store.ID); err != nil || !is {
		return startRulesOutcome{}, err
	}
	read := func(sha string) (map[string]*StartRule, bool, error) {
		commit, err := gitRepo.GetCommit(ctx, sha)
		if err != nil {
			return nil, false, err
		}
		return readStartRules(ctx, gitRepo, commit)
	}
	before, complete, err := read(production)
	if err != nil {
		return startRulesOutcome{}, err
	}
	var after map[string]*StartRule
	if file == "" {
		if after, complete, err = read(version); err != nil {
			return startRulesOutcome{}, err
		}
	} else {
		after = maps.Clone(before)
		delete(after, file)
		if isPipelineFile := pipeline.IsPipelinePath(file) && !pipeline.IsNodeFilePath(file) && !pipeline.IsMCPServerPath(file); isPipelineFile && changes[0].Op != "delete" {
			content, err := readDraftFile(ctx, store, version, file)
			if err != nil {
				return startRulesOutcome{}, err
			}
			if jobs, err := pipeline.HasJobs(content); err != nil || jobs {
				after[file] = StartRuleOf(file, content)
			}
		}
	}
	starts, findings, err := startRulesCheck(ctx, doer, store, gitRepo, before, after, complete, changes)
	if err != nil {
		return startRulesOutcome{}, err
	} else if len(findings) > 0 {
		return startRulesOutcome{}, &ProposalInvalid{Findings: findings}
	}
	return starts, nil
}

// CheckRestore answers what the Restore dialog shows, as Promote's check does: the files with their text in production
// and in the version, what changes in what starts them, production's head it pins, the suggested note, and who can be
// asked when production asks for approvals or the doer may not promote. Nothing is written.
func CheckRestore(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, version, file string) (*ProposalCheck, error) {
	if err := refuseWaitingRestore(ctx, repo, doer.ID); err != nil {
		return nil, err
	}
	in := &ProposalInput{Doer: doer, CIRepo: repo, Branch: repo.DefaultBranch, restore: &restoreSource{version: version, file: file}}
	c, err := CheckProposal(ctx, in)
	if err != nil {
		return nil, err
	}
	plan := in.restore.plan
	c.Title, c.Head = RestoreNote(plan.version.Number), plan.production
	c.Ask = !perm.CanPromote()
	if c.Review, err = reviewOf(ctx, doer, repo, nil, c.Ask); err != nil {
		return nil, err
	}
	return c, nil
}

// Restore puts production back to one of its versions, as a promote: one commit by the doer on their restore branch
// from production's head, its pull request into production, then Promote's rules: merged now (squash: one new
// version), or set to merge by itself once approved, or for someone who may not promote, an ask that never merges by
// itself. Drafts are left as they are. Production moving on since the dialog refuses it as stale, before anything is
// written or, should a promote land meanwhile, with the pull request closed and the branch removed again.
func Restore(ctx context.Context, in *RestoreInput) (*Promoted, error) {
	release, err := restoreLock(ctx, in.Repo.ID, in.Doer.ID)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := refuseWaitingRestore(ctx, in.Repo, in.Doer.ID); err != nil {
		return nil, err
	}
	if !in.Repo.UnitEnabled(ctx, unit.TypePullRequests) {
		return nil, &ProposalRefused{Message: "pull requests are off in this repository"}
	}
	pin := &ProposalInput{Doer: in.Doer, CIRepo: in.Repo, Branch: in.Repo.DefaultBranch, restore: &restoreSource{version: in.Version, file: in.File}}
	p, err := prepareRestoreProposal(ctx, pin)
	if err != nil {
		return nil, err
	}
	plan := pin.restore.plan
	moved := &ProposalStale{Message: "production changed since this page read it: look at the version again"}
	if plan.production != in.Production {
		return nil, moved
	}
	note := strings.TrimSpace(in.Note)
	if note == "" {
		note = RestoreNote(plan.version.Number)
	}
	title, err := proposalTitleOf(note, false)
	if err != nil {
		return nil, err
	}
	promote := &PromoteInput{Doer: in.Doer, Perm: in.Perm, Repo: in.Repo, Reviewers: in.Reviewers, Teams: in.Teams}
	ask := !in.Perm.CanPromote()
	_, missing, err := approvalsMissing(ctx, in.Repo, nil)
	if err != nil {
		return nil, err
	}
	var people []*user_model.User
	var teams []*organization.Team
	if ask || missing > 0 {
		if people, teams, err = pickReviewers(ctx, promote); err != nil {
			return nil, err
		}
	}
	style := promoteStyle(in.Repo.MustGetUnit(ctx, unit.TypePullRequests).PullRequestsConfig())
	if style == "" {
		return nil, &ProposalRefused{Message: "the repository allows no merge style"}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	branch := putlive.RestoreBranch(in.Doer.ID)
	if gitRepo.IsBranchExist(ctx, branch) { // left by a restore taken back or closed
		if err := repo_service.DeleteBranch(ctx, in.Doer, in.Repo, gitRepo, branch); err != nil && !git.IsErrBranchNotExist(err) {
			return nil, err
		}
	}
	body := proposalBody(p.files, p.old)
	head, err := commitOnto(ctx, in.Doer, in.Repo, in.Repo.DefaultBranch, branch, title, plan.production, p.files, func(context.Context) error { return nil }, moved)
	if refused, ok := errors.AsType[*ProposalFieldError](err); ok && refused.Field == "pull" {
		return nil, &ProposalRefused{Message: "the repository's branch rules keep you from writing " + branch}
	} else if err != nil {
		return nil, err
	}
	promote.Head = head
	pr, err := openPull(ctx, in.Doer, in.Repo, in.Repo, branch, in.Repo.DefaultBranch, plan.production, title, body)
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		return nil, &ProposalRefused{Message: "the repository doesn't take a pull request from you"}
	} else if err != nil {
		return nil, err
	}
	answer := &Promoted{Number: pr.Index, URL: pullLink(in.Repo, pr.Index)}
	if ask || missing > 0 {
		if err := requestReviews(ctx, promote, pr, people, teams); err != nil {
			return nil, err
		}
		answer.Waiting = true
		if ask {
			return answer, nil
		}
	}
	message := title + "\n\n" + body
	if missing > 0 {
		return answer, scheduleDraftMerge(ctx, promote, pr, style, message)
	}
	err = mergeDraftPull(ctx, promote, pr, style, message, plan.production)
	if blocked, ok := errors.AsType[*PromoteBlocked](err); ok && blocked.protection {
		if err := scheduleDraftMerge(ctx, promote, pr, style, message); err != nil {
			return nil, err
		}
		answer.Waiting, answer.Why = true, blocked.Message
		return answer, nil
	} else if _, behind := errors.AsType[*DraftBehind](err); behind {
		dropStaleRestore(ctx, in, gitRepo, pr, head)
		return nil, moved
	} else if err != nil {
		return nil, err
	}
	if err := SyncStartRules(ctx, in.Repo, TriggerChangeBy{Doer: in.Doer}, false); err != nil { // the push hook would retry
		log.Error("%s SyncStartRules(%s) after restoring #%d: %v", logPrefix, in.Repo.FullName(), pr.Index, err)
	}
	if at, err := gitRepo.GetBranchCommitID(ctx, branch); err == nil && at == head {
		if err := repo_service.DeleteBranch(ctx, in.Doer, in.Repo, gitRepo, branch); err != nil && !git.IsErrBranchNotExist(err) {
			log.Error("%s removing %s after restoring %s#%d: %v", logPrefix, branch, in.Repo.FullName(), pr.Index, err)
		}
	}
	return answer, nil
}

// dropStaleRestore closes the pull request of a restore production moved past and removes its branch.
func dropStaleRestore(ctx context.Context, in *RestoreInput, gitRepo *git.Repository, pr *issues_model.PullRequest, head string) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("%s loading stale restore #%d in %s: %v", logPrefix, pr.Index, in.Repo.FullName(), err)
	} else if err := closeWaitingPull(ctx, in.Doer, in.Repo, pr); err != nil {
		log.Error("%s closing stale restore #%d in %s: %v", logPrefix, pr.Index, in.Repo.FullName(), err)
	}
	if at, err := gitRepo.GetBranchCommitID(ctx, pr.HeadBranch); err != nil || at != head {
		return
	}
	if err := repo_service.DeleteBranch(ctx, in.Doer, in.Repo, gitRepo, pr.HeadBranch); err != nil && !git.IsErrBranchNotExist(err) {
		log.Error("%s removing stale %s in %s: %v", logPrefix, pr.HeadBranch, in.Repo.FullName(), err)
	}
}

// TakeBackRestore closes the person's waiting restore pull request and stops its merging by itself.
func TakeBackRestore(ctx context.Context, doer *user_model.User, repo *repo_model.Repository) error {
	release, err := restoreLock(ctx, repo.ID, doer.ID)
	if err != nil {
		return err
	}
	defer release()
	pr, has, err := RestorePull(ctx, repo, doer.ID)
	if err != nil {
		return err
	} else if !has {
		return util.ErrNotExist
	}
	return closeWaitingPull(ctx, doer, repo, pr)
}
