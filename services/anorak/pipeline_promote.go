// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/anorak/putlive"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
	repo_service "gitea.dev/services/repository"

	"xorm.io/builder"
)

// PromoteInput is a person's saved draft going live.
type PromoteInput struct {
	Doer *user_model.User
	Perm access_model.Permission
	Repo *repo_model.Repository
	Head string // the draft's head the dialog showed
	Note string // the pull request's title; the suggested one when empty
	// Reviewers and Teams are who to ask when production asks for approvals first, or the doer may not promote
	Reviewers []int64
	Teams     []int64
	// Branch is the draft: the doer's own when empty, else theirs or, for a promoter, one its owner asked them about
	Branch string
}

// Promoted is the pull request a promote merged, or with Waiting set to merge by itself once production's rules let it.
type Promoted struct {
	Number  int64  `json:"number"`
	URL     string `json:"url"`
	Waiting bool   `json:"waiting,omitempty"`
	Why     string `json:"why,omitempty"` // what it waits for besides the review, in Gitea's words
}

// DraftBehind refuses a promote while production has changes the draft doesn't: Update draft brings them in first.
type DraftBehind struct{}

func (*DraftBehind) Error() string {
	return "production changed since your draft started: update your draft first"
}

// PromoteBlocked is a promote the store keeps from merging now, in Gitea's words; its pull request stays open.
type PromoteBlocked struct {
	Message    string
	Pull       *Promoted
	protection bool // production's protection rules: auto-merge can wait for them
}

func (e *PromoteBlocked) Error() string { return e.Message }

// CheckPromote checks a saved draft for the Promote dialog: what Propose's check answers, with the draft's head, and
// for someone who may not promote, or when production asks for approvals first, who can be asked. branch is the draft:
// the doer's own when empty, else one of theirs or, for a promoter, another person's they were asked about. Nothing is
// written.
func CheckPromote(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, branch string) (*ProposalCheck, error) {
	ref, owner, others, err := draftOwner(ctx, doer, perm, repo, branch)
	if err != nil {
		return nil, err
	}
	if others {
		if _, has, err := DraftPull(ctx, repo, ref.Branch); err != nil {
			return nil, err
		} else if !has {
			return nil, &ProposalRefused{Message: owner.Name + " isn't asking for this draft to be promoted"}
		}
	}
	c, err := CheckProposal(ctx, &ProposalInput{Doer: owner, CIRepo: repo, Branch: ref.Branch, Draft: true})
	if err != nil {
		return nil, err
	}
	if c.behind {
		return nil, &DraftBehind{}
	}
	c.Ask = !perm.CanPromote()
	if !others {
		if c.Review, err = promoteReviewOf(ctx, doer, repo, ref.Branch, c.Ask); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// draftOwner is the draft a promote is about and its owner: one of the doer's ("" for their own), or for a promoter
// another person's they were asked about.
func draftOwner(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, branch string) (DraftRef, *user_model.User, bool, error) {
	if branch == "" {
		return OwnDraft(doer.ID), doer, false, nil
	}
	ref, ok, err := ResolveDraft(ctx, repo, branch)
	if err != nil || !ok {
		return ref, nil, false, cmp.Or[error](err, util.ErrNotExist)
	}
	if ref.OwnerID == doer.ID {
		return ref, doer, false, nil
	}
	if !perm.CanPromote() {
		return ref, nil, false, util.ErrPermissionDenied
	}
	owner, err := user_model.GetUserByID(ctx, ref.OwnerID)
	if user_model.IsErrUserNotExist(err) {
		return ref, nil, false, util.ErrNotExist
	}
	return ref, owner, true, err
}

// promoting holds the pull requests a promote is merging, whose draft branch it removes itself under the draft's lock.
var promoting sync.Map

// PromoteDraft puts a saved draft live: the checks Propose runs, then the pull request from the draft into production,
// opened unless one is, squash-merged as the doer, and the draft branch removed. When production asks for approvals
// first it asks the picked people and merges by itself once approved. Someone who saves drafts but may not promote asks
// people who can instead, and nothing merges; a promoter promoting a draft its owner asked about (Owner) approves it
// where approvals are missing, then merges it.
func PromoteDraft(ctx context.Context, in *PromoteInput) (*Promoted, error) {
	ref, owner, others, err := draftOwner(ctx, in.Doer, in.Perm, in.Repo, in.Branch)
	if err != nil {
		return nil, err
	}
	ask := !in.Perm.CanPromote()
	release, err := draftLock(ctx, in.Repo.ID, ref.Branch)
	if err != nil {
		return nil, err
	}
	defer release()
	pin := &ProposalInput{Doer: owner, CIRepo: in.Repo, Branch: ref.Branch, Draft: true}
	p, err := prepareProposal(ctx, pin)
	if err != nil {
		return nil, err
	}
	if p.draft.Head != in.Head {
		return nil, &ProposalStale{Message: "the draft changed since this page read it"}
	}
	if p.draft.ProductionMoved() {
		return nil, &DraftBehind{}
	}
	note := strings.TrimSpace(in.Note)
	title := note
	if title == "" {
		title, _ = changesetSuggestion(pin.Files, p.old)
	}
	if title, err = proposalTitleOf(title, false); err != nil {
		return nil, err
	}
	pr, has, err := DraftPull(ctx, in.Repo, ref.Branch)
	if err != nil {
		return nil, err
	} else if others && !has {
		return nil, &ProposalRefused{Message: owner.Name + " isn't asking for this draft to be promoted"}
	}
	_, missing, err := approvalsMissing(ctx, in.Repo, util.Iif(has, pr, nil))
	if err != nil {
		return nil, err
	}
	var people []*user_model.User
	var teams []*organization.Team
	if ask || missing > 0 && !others {
		if people, teams, err = pickReviewers(ctx, in); err != nil {
			return nil, err
		}
	}
	style := promoteStyle(in.Repo.MustGetUnit(ctx, unit_model.TypePullRequests).PullRequestsConfig())
	if style == "" {
		return nil, &ProposalRefused{Message: "the repository allows no merge style"}
	}
	if !has {
		if pr, err = openDraftPull(ctx, pin, title, p); err != nil {
			return nil, err
		}
	} else {
		if note != "" && pr.Issue.Title != title {
			if err := issue_service.ChangeTitle(ctx, pr.Issue, in.Doer, title); err != nil {
				return nil, err
			}
		}
	}
	if err := noteTaskDraftPull(ctx, in.Repo, ref, pr); err != nil {
		return nil, err
	}
	answer := &Promoted{Number: pr.Index, URL: pullLink(in.Repo, pr.Index)}
	if ask {
		if err := requestReviews(ctx, in, pr, people, teams); err != nil {
			return nil, err
		}
		answer.Waiting = true
		return answer, nil
	}
	if others && missing > 0 && pr.Issue.PosterID != in.Doer.ID {
		if err := approveDraftPull(ctx, in, pr); err != nil {
			return nil, err
		}
		if _, missing, err = approvalsMissing(ctx, in.Repo, pr); err != nil {
			return nil, err
		}
	}
	message := title + "\n\n" + proposalBody(pin.Files, p.old)
	if missing > 0 {
		if !others {
			if err := requestReviews(ctx, in, pr, people, teams); err != nil {
				return nil, err
			}
		}
		if err := scheduleDraftMerge(ctx, in, pr, style, message); err != nil {
			return nil, err
		}
		answer.Waiting = true
		return answer, nil
	}
	err = mergeDraftPull(ctx, in, pr, style, message, p.draft.Base)
	if blocked, ok := errors.AsType[*PromoteBlocked](err); ok && blocked.protection {
		if err := scheduleDraftMerge(ctx, in, pr, style, message); err != nil {
			return nil, err
		}
		answer.Waiting, answer.Why = true, blocked.Message
		return answer, nil
	} else if err != nil {
		return nil, err
	}
	if err := SyncStartRules(ctx, in.Repo, TriggerChangeBy{Doer: in.Doer}, false); err != nil { // so the answer finds the start rules live; the push hook would retry
		log.Error("%s SyncStartRules(%s) after promoting #%d: %v", logPrefix, in.Repo.FullName(), pr.Index, err)
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	if at, err := gitRepo.GetBranchCommitID(ctx, pin.Branch); err == nil && at == in.Head {
		if err := repo_service.DeleteBranch(ctx, in.Doer, in.Repo, gitRepo, pin.Branch); err != nil && !git.IsErrBranchNotExist(err) {
			log.Error("%s removing %s after promoting %s#%d: %v", logPrefix, pin.Branch, in.Repo.FullName(), pr.Index, err)
		}
	}
	return answer, nil
}

// noteTaskDraftPull records a task draft's pull request on the task's row, so its merge reaches the task's journal and
// History names the agent.
func noteTaskDraftPull(ctx context.Context, repo *repo_model.Repository, ref DraftRef, pr *issues_model.PullRequest) error {
	if ref.Task == nil {
		return nil
	}
	row, has, err := anorak_model.GetAgentCIBranch(ctx, ref.Task.ID, repo.ID)
	if err != nil || !has || row.Branch != ref.Branch {
		return err
	}
	if row.PullID == pr.ID {
		return nil
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		if err := anorak_model.SetAgentCIBranchPull(ctx, row.ID, pr.ID); err != nil {
			return err
		}
		return anorak_model.MarkAgentPullLinesDue(ctx, builder.Eq{"id": ref.Task.ID}) // its issues' lines name the pull request
	})
}

// approveDraftPull approves the draft's pull request as the promoter, at the head they promote.
func approveDraftPull(ctx context.Context, in *PromoteInput, pr *issues_model.PullRequest) error {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	pr.Issue.Repo = in.Repo
	_, _, err = pull_service.SubmitReview(ctx, in.Doer, gitRepo, pr.Issue, issues_model.ReviewTypeApprove, "", in.Head, nil)
	return err
}

// mergeDraftPull merges the draft's pull request as the person at the head they promoted: squash when the store allows
// it, so one promote is one version, else its usual style.
func mergeDraftPull(ctx context.Context, in *PromoteInput, pr *issues_model.PullRequest, style repo_model.MergeStyle, message, base string) error {
	blocked := func(why string) *PromoteBlocked {
		return &PromoteBlocked{Message: why, Pull: &Promoted{Number: pr.Index, URL: pullLink(in.Repo, pr.Index)}}
	}
	release, err := globallock.Lock(ctx, fmt.Sprintf("anorak_promote:%d", in.Repo.ID)) // one promote at a time lands on production
	if err != nil {
		return err
	}
	defer release()
	if err := pull_service.CheckPullRequestMergeableNow(ctx, pr.ID); err != nil {
		return err
	}
	fresh, err := issues_model.GetPullRequestByID(ctx, pr.ID)
	if err != nil {
		return err
	}
	if err := fresh.LoadIssue(ctx); err != nil {
		return err
	}
	if err := fresh.LoadBaseRepo(ctx); err != nil {
		return err
	}
	if err := pull_service.CheckPullMergeable(ctx, in.Doer, &in.Perm, fresh, pull_service.MergeCheckTypeGeneral, style, false); err != nil {
		if why, ok := mergeCheckReason(err, in.Doer.Name); ok {
			b := blocked(why)
			b.protection = errors.Is(err, pull_service.ErrNotReadyToMerge)
			return b
		}
		return err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, in.Repo)
	if err != nil {
		return err
	}
	defer closer.Close()
	if now, err := gitRepo.GetBranchCommitID(ctx, in.Repo.DefaultBranch); err != nil {
		return err
	} else if now != base {
		return &DraftBehind{} // production moved since the draft's checks
	}
	promoting.Store(pr.ID, true)
	defer promoting.Delete(pr.ID)
	if err := pull_service.Merge(ctx, pr.ID, in.Doer, style, in.Head, message, false); err != nil {
		var rejected *git.ErrPushRejected
		switch {
		case pull_service.IsErrSHADoesNotMatch(err):
			return &ProposalStale{Message: "your draft changed since this page read it, in another tab or on another device"}
		case errors.As(err, &rejected):
			return blocked("the push was rejected: " + util.IfZero(rejected.Message, "no reason given"))
		case pull_service.IsErrMergeConflicts(err), pull_service.IsErrMergeUnrelatedHistories(err), git.IsErrPushOutOfDate(err):
			return &DraftBehind{}
		}
		return err
	}
	return nil
}

// promoteStyle is squash when allowed, else the style the store's Merge button offers.
func promoteStyle(cfg *repo_model.PullRequestsConfig) repo_model.MergeStyle {
	if cfg.IsMergeStyleAllowed(repo_model.MergeStyleSquash) {
		return repo_model.MergeStyleSquash
	}
	return buttonMergeStyle(cfg)
}

// dropMergedDraft removes a draft's (a person's or an agent task's), a Restore's or a Save and ask's branch, in a pipeline repository or
// the fleet's, once its pull request into production is merged some other way than Promote or Restore (on the pull
// request's page, or by auto-merge), unless the person saved again meanwhile.
func dropMergedDraft(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	if pr.HeadRepoID != pr.BaseRepoID {
		return
	}
	if _, ok := promoting.Load(pr.ID); ok {
		return
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		log.Error("%s dropMergedDraft LoadBaseRepo(%d): %v", logPrefix, pr.ID, err)
		return
	}
	repo := pr.BaseRepo
	if pr.BaseBranch != repo.DefaultBranch {
		return
	}
	if isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID); err != nil || !isCI {
		if isFleet, err := anorak_model.IsFleetRepo(ctx, repo.ID); err != nil || !isFleet {
			return
		}
	}
	var release globallock.ReleaseFunc
	var err error
	if owner := putlive.RestoreOwnerID(pr.HeadBranch); owner != 0 { // a Restore set to merge by itself, which leaves its branch behind the same way
		release, err = restoreLock(ctx, repo.ID, owner)
	} else if putlive.AskOwnerID(pr.HeadBranch) != 0 { // a Save and ask
		release, err = draftLock(ctx, repo.ID, pr.HeadBranch)
	} else if _, ok, rerr := ResolveDraft(ctx, repo, pr.HeadBranch); rerr != nil || !ok {
		return // no draft's: a feature branch stays
	} else {
		release, err = draftLock(ctx, repo.ID, pr.HeadBranch)
	}
	if err != nil {
		log.Error("%s dropMergedDraft lock: %v", logPrefix, err)
		return
	}
	defer release()
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, repo)
	if err != nil {
		log.Error("%s dropMergedDraft open %s: %v", logPrefix, repo.FullName(), err)
		return
	}
	defer closer.Close()
	at, err := gitRepo.GetBranchCommitID(ctx, pr.HeadBranch)
	if err != nil {
		return // gone already
	}
	merged, err := gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
	if err != nil || merged != at {
		return // saved again after the merge started: that stays a draft
	}
	if err := repo_service.DeleteBranch(ctx, doer, repo, gitRepo, pr.HeadBranch); err != nil && !git.IsErrBranchNotExist(err) {
		log.Error("%s removing merged draft %s in %s: %v", logPrefix, pr.HeadBranch, repo.FullName(), err)
	}
}
