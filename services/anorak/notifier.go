// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package anorak runs triggers of code repos with the CI files of a CI repo, and reports each run as one commit status.
package anorak

import (
	"context"
	"errors"
	"slices"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	"gitea.dev/models/organization"
	packages_model "gitea.dev/models/packages"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/repository"
	"gitea.dev/modules/util"
	anorak_runners "gitea.dev/services/anorak/runners"
	issue_service "gitea.dev/services/issue"
	notify_service "gitea.dev/services/notify"

	"xorm.io/builder"
)

const logPrefix = "[anorak]"

// Notifier logs every push/PR event it is notified about. Everything not
// explicitly overridden below falls through to NullNotifier's no-op.
type Notifier struct {
	notify_service.NullNotifier
}

var _ notify_service.Notifier = (*Notifier)(nil)

// NewNotifier creates a new anorak spike notifier.
func NewNotifier() notify_service.Notifier {
	return &Notifier{}
}

// TransferRepository writes the stops and issue unlinks the transfer's transaction decided for the repo's agent tasks.
// Reconciliation writes any this misses.
func (n *Notifier) TransferRepository(ctx context.Context, _ *user_model.User, repo *repo_model.Repository, _ string) {
	stopPendingAgentTasks(ctx, repo)
	unlinkTransferredIssues(ctx, repo.ID)
	pushRepoPilots(ctx, repo)
}

// DeleteIssue removes the agent tasks' links to the issue, its made by agent marker and a pull request's reviews' row.
// Reconciliation removes any links or marker this misses.
func (n *Notifier) DeleteIssue(ctx context.Context, _ *user_model.User, issue *issues_model.Issue) {
	pushHistory(anorak_model.HistoryIssue, issue.ID) // its worker finds it gone
	if err := anorak_model.DeleteAgentIssueLinksByIssue(ctx, issue.ID); err != nil {
		log.Error("%s DeleteIssue: links of issue %d: %v", logPrefix, issue.ID, err)
	}
	if err := anorak_model.DeleteAgentMadeIssue(ctx, issue.ID); err != nil {
		log.Error("%s DeleteIssue: marker of issue %d: %v", logPrefix, issue.ID, err)
	}
	if err := forgetDeletedEpicIssue(ctx, issue.ID); err != nil {
		log.Error("%s DeleteIssue: epic of issue %d: %v", logPrefix, issue.ID, err)
	}
	if issue.PullRequest != nil {
		deletePullReview(ctx, issue.PullRequest.ID)
	}
}

func pusherName(u *user_model.User) string {
	if u == nil {
		return "<nil>"
	}
	return u.Name
}

func (n *Notifier) PushCommits(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, commits *repository.PushCommits) {
	pushCommits(ctx, pusher, repo, opts, commits, false)
}

// pushCommits handles a push, or a mirror's sync when mirrored: its pusher didn't write what it brings.
func pushCommits(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, commits *repository.PushCommits, mirrored bool) {
	log.Info("%s event=PushCommits repo=%s ref=%s old_sha=%s new_sha=%s pusher=%s commits=%d",
		logPrefix, repo.FullName(), opts.RefFullName.String(), opts.OldCommitID, opts.NewCommitID, pusherName(pusher), commits.Len)
	if !mirrored {
		queuePublishRef(ctx, repo, opts.RefFullName, opts.NewCommitID)
	}
	if opts.RefFullName.IsBranch() {
		if err := publishGitHint(ctx, repo, opts.RefFullName.BranchName()); err != nil {
			log.Error("%s publishGitHint(%s): %v", logPrefix, repo.FullName(), err)
		}
	}

	isPipelineRepo, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		log.Error("%s IsPipelineRepo(%s): %v", logPrefix, repo.FullName(), err)
		return
	}
	if isPipelineRepo {
		noteFleetPush(ctx, repo, opts.RefFullName, opts.NewCommitID)
		doer := pusher
		if mirrored {
			doer = nil // nobody's push, so it moves no Run as OK
		}
		if err := reconcileNodeRunAsOKs(ctx, doer, repo, opts.RefFullName, opts.OldCommitID, opts.NewCommitID); err != nil {
			log.Error("%s reconcile the Run as OKs of %s: %v", logPrefix, repo.FullName(), err)
		}
		if opts.RefFullName.IsBranch() && opts.RefFullName.BranchName() == repo.DefaultBranch && isRealCommitID(opts.NewCommitID) {
			if err := SyncStartRules(ctx, repo, TriggerChangeBy{Doer: doer}, false); err != nil {
				log.Error("%s SyncStartRules(%s): %v", logPrefix, repo.FullName(), err)
			}
			offerUseUpdates(ctx, repo)
		} // synced first, so a push that turns a runs-here rule on also runs it
	}

	if !isRealCommitID(opts.NewCommitID) {
		return // ref deletion push (all-zero SHA); nothing to post a status against
	}

	matchPush(ctx, pusher, repo, opts, commits)
}

// SyncPushCommits is a pull mirror's sync, which runs triggers like a push, as in Actions.
func (n *Notifier) SyncPushCommits(ctx context.Context, pusher *user_model.User, repo *repo_model.Repository, opts *repository.PushUpdateOptions, commits *repository.PushCommits) {
	pushCommits(ctx, pusher, repo, opts, commits, true)
}

// isRealCommitID reports whether sha looks like a real commit, as opposed to
// the all-zero SHA Gitea uses as a placeholder for a deleted ref.
func isRealCommitID(sha string) bool {
	return sha != "" && strings.Trim(sha, "0") != ""
}

// CreateRef runs create triggers for a pushed branch or tag, a renamed branch's new name or a release's new tag.
func (n *Notifier) CreateRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, refFullName git.RefName, refID string) {
	log.Info("%s event=CreateRef repo=%s ref=%s new_sha=%s pusher=%s", logPrefix, repo.FullName(), refFullName.String(), refID, pusherName(doer))
	queuePublishRef(ctx, repo, refFullName, refID)
	matchCreateRef(ctx, doer, repo, refFullName, refID)
}

// DeleteRef runs delete triggers for a deleted branch or tag, a renamed branch's old name or a release's deleted tag,
// and drops a pipeline repo's Run as OKs given on it.
func (n *Notifier) DeleteRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, refFullName git.RefName) {
	log.Info("%s event=DeleteRef repo=%s ref=%s pusher=%s", logPrefix, repo.FullName(), refFullName.String(), pusherName(doer))
	deleteRef(ctx, doer, repo, refFullName)
}

// deleteRef drops a pipeline repo's Run as OKs given on the ref, and runs the repo's delete triggers.
func deleteRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, refFullName git.RefName) {
	isPipelineRepo, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	if err != nil {
		log.Error("%s IsPipelineRepo(%s): %v", logPrefix, repo.FullName(), err)
		return
	}
	if isPipelineRepo {
		if err := dropNodeRunAsOKsOnRef(ctx, repo, refFullName); err != nil {
			log.Error("%s drop the Run as OKs on %s of %s: %v", logPrefix, refFullName, repo.FullName(), err)
		}
	}
	matchDeleteRef(ctx, doer, repo, refFullName)
}

// SyncCreateRef is a pull mirror's new ref, which runs create triggers as a pushed one does, as in Actions.
func (n *Notifier) SyncCreateRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, refFullName git.RefName, refID string) {
	matchCreateRef(ctx, doer, repo, refFullName, refID)
}

// SyncDeleteRef is a pull mirror's deleted ref, which runs delete triggers as a pushed deletion does.
func (n *Notifier) SyncDeleteRef(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, refFullName git.RefName) {
	deleteRef(ctx, doer, repo, refFullName)
}

func (n *Notifier) NewPullRequest(ctx context.Context, pr *issues_model.PullRequest, mentions []*user_model.User) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("%s NewPullRequest: pr.LoadIssue: %v", logPrefix, err)
		return
	}
	if err := pr.Issue.LoadRepo(ctx); err != nil {
		log.Error("%s NewPullRequest: pr.Issue.LoadRepo: %v", logPrefix, err)
		return
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		log.Error("%s NewPullRequest: pr.Issue.LoadPoster: %v", logPrefix, err)
		return
	}
	log.Info("%s event=NewPullRequest repo=%s ref=%s->%s old_sha= new_sha=%s pusher=%s pr_index=%d",
		logPrefix, pr.Issue.Repo.FullName(), pr.HeadBranch, pr.BaseBranch, pr.HeadCommitID, pusherName(pr.Issue.Poster), pr.Index)
	matchPullRequest(ctx, pr.Issue.Poster, pr, &pullActivity{name: "opened"})
	notePullReview(ctx, pr, anorak_model.PullReviewOpened)
	bumpHistoryIssue(ctx, pr.Issue)
	if err := recordTaskPull(ctx, pr); err != nil {
		log.Error("%s NewPullRequest: record it as its task's: %v", logPrefix, err)
	}
	if err := recordAddedPullOf(ctx, pr); err != nil {
		log.Error("%s NewPullRequest: record it as its task's added repo's: %v", logPrefix, err)
	}
}

// PullRequestSynchronized logs when a PR's head is updated by a new push.
// before/after are the old/new head SHAs, given directly by the interface.
func (n *Notifier) PullRequestSynchronized(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, before, after string) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("%s PullRequestSynchronized: pr.LoadIssue: %v", logPrefix, err)
		return
	}
	if err := pr.Issue.LoadRepo(ctx); err != nil {
		log.Error("%s PullRequestSynchronized: pr.Issue.LoadRepo: %v", logPrefix, err)
		return
	}
	log.Info("%s event=PullRequestSynchronized repo=%s ref=%s old_sha=%s new_sha=%s pusher=%s pr_index=%d",
		logPrefix, pr.Issue.Repo.FullName(), pr.HeadBranch, before, after, pusherName(doer), pr.Index)
	matchPullRequest(ctx, doer, pr, &pullActivity{name: "synchronize", before: before, head: after})
	notePullReview(ctx, pr, anorak_model.PullReviewPushed)
}

// MergePullRequest also runs closed, which a merge doesn't send through IssueChangeStatus.
func (n *Notifier) MergePullRequest(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	noteCIPullMerged(ctx, doer, pr)
	if err := noteAddedPullMerged(ctx, pr, userIDOf(doer)); err != nil {
		log.Error("%s MergePullRequest: its task's added repo: %v", logPrefix, err)
	}
	noteFleetMerge(ctx, doer, pr) // not an auto-merge: its head can move on after a site admin scheduled it
	turnOnMovedTriggers(ctx, pr, userIDOf(doer))
	matchPullRequest(ctx, doer, pr, &pullActivity{name: "closed"})
	notePullClosed(ctx, pr)
	dropMergedDraft(ctx, doer, pr)
}

// CreateCommitStatus brings an auto pilot pass for the repo's epics, which watch their step's pull request: a status
// ending red stops one, a green one checks the merge.
func (n *Notifier) CreateCommitStatus(ctx context.Context, repo *repo_model.Repository, _ *repository.PushCommit, _ *user_model.User, status *git_model.CommitStatus) {
	if status.State.IsPending() {
		return
	}
	pushRepoPilots(ctx, repo)
}

// pushRepoPilots brings a pass for every epic of the repo with auto pilot on.
func pushRepoPilots(ctx context.Context, repo *repo_model.Repository) {
	var ids []int64
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentEpic)).Where(builder.Eq{"repo_id": repo.ID}.And(builder.Gt{"pilot_id": 0})).Cols("id").Find(&ids); err != nil {
		log.Error("%s auto pilot epics of %s: %v", logPrefix, repo.FullName(), err)
		return
	}
	pushEpicPilot(ids...)
}

// WorkflowJobStatusUpdate replaces a per-job fleet runner as soon as its job ends, and tells an agent node's task page
// its result is saved
func (n *Notifier) WorkflowJobStatusUpdate(ctx context.Context, _ *repo_model.Repository, _ *user_model.User, job *actions_model.ActionRunJob, task *actions_model.ActionTask) {
	if job != nil && job.Status.IsDone() {
		anorak_runners.KickFleet()
	}
	if task != nil && task.Status.IsDone() {
		if err := publishNodeTaskEnded(ctx, task.ID); err != nil {
			log.Error("%s publishNodeTaskEnded(%d): %v", logPrefix, task.ID, err)
		}
	}
}

func (n *Notifier) AutoMergePullRequest(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest) {
	noteCIPullMerged(ctx, doer, pr)
	if err := noteAddedPullMerged(ctx, pr, userIDOf(doer)); err != nil {
		log.Error("%s MergePullRequest: its task's added repo: %v", logPrefix, err)
	}
	turnOnMovedTriggers(ctx, pr, userIDOf(doer))
	matchPullRequest(ctx, doer, pr, &pullActivity{name: "closed"})
	notePullClosed(ctx, pr)
	dropMergedDraft(ctx, doer, pr)
}

// NewIssue runs opened. Labels and assignees it was opened with follow as their own events, as Actions sends them.
func (n *Notifier) NewIssue(ctx context.Context, issue *issues_model.Issue, _ []*user_model.User) {
	bumpHistoryIssue(ctx, issue)
	if err := issue.LoadPoster(ctx); err != nil {
		log.Error("%s NewIssue: issue.LoadPoster: %v", logPrefix, err)
		return
	}
	matchIssue(ctx, issue.Poster, issue, &issueActivity{name: "opened"})
}

func (n *Notifier) IssueChangeStatus(ctx context.Context, doer *user_model.User, commitID string, issue *issues_model.Issue, _ *issues_model.Comment, isClosed bool) {
	if !issue.IsPull {
		if err := noteStepStatus(ctx, issue); err != nil { // a merge's Closes come here too, through CloseIssue
			log.Error("%s IssueChangeStatus: step of issue %d: %v", logPrefix, issue.ID, err)
		}
		matchIssue(ctx, doer, issue, &issueActivity{name: util.Iif(isClosed, "closed", "reopened"), commitID: commitID})
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("%s IssueChangeStatus: issue.LoadPullRequest: %v", logPrefix, err)
		return
	}
	if !isClosed {
		matchPullRequest(ctx, doer, issue.PullRequest, &pullActivity{name: "reopened"})
		notePullReview(ctx, issue.PullRequest, anorak_model.PullReviewReopened)
		return
	}
	matchPullRequest(ctx, doer, issue.PullRequest, &pullActivity{name: "closed", commitID: commitID})
	notePullClosed(ctx, issue.PullRequest)
}

// PullRequestChangeTargetBranch runs the triggers of the new target branch that take edited, as Actions.
func (n *Notifier) PullRequestChangeTargetBranch(ctx context.Context, doer *user_model.User, pr *issues_model.PullRequest, oldBranch string) {
	matchPullRequest(ctx, doer, pr, &pullActivity{name: "edited", oldBase: oldBranch})
	notePullReview(ctx, pr, anorak_model.PullReviewRetargeted)
}

// IssueChangeTitle also marks a pull request ready for its reviews when its title loses the work-in-progress prefix.
func (n *Notifier) IssueChangeTitle(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, oldTitle string) {
	bumpHistoryIssue(ctx, issue)
	matchPullRequestEdit(ctx, doer, issue)
	if issue.IsPull && !issue.IsClosed && issues_model.HasWorkInProgressPrefix(oldTitle) && !issues_model.HasWorkInProgressPrefix(issue.Title) {
		if err := issue.LoadPullRequest(ctx); err != nil {
			log.Error("%s IssueChangeTitle: issue.LoadPullRequest: %v", logPrefix, err)
		} else {
			notePullReview(ctx, issue.PullRequest, anorak_model.PullReviewReady)
		}
	}
	matchIssue(ctx, doer, issue, &issueActivity{name: "edited", oldTitle: &oldTitle})
}

func (n *Notifier) IssueChangeContent(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, oldContent string) {
	bumpHistoryIssue(ctx, issue)
	matchPullRequestEdit(ctx, doer, issue)
	matchIssue(ctx, doer, issue, &issueActivity{name: "edited", oldBody: &oldContent})
}

// matchPullRequestEdit runs an open pull request's triggers that take edited when its title or description changes.
func matchPullRequestEdit(ctx context.Context, doer *user_model.User, issue *issues_model.Issue) {
	matchPullIssue(ctx, doer, issue, &pullActivity{name: "edited"})
}

// matchPullIssue matches act when issue is an open pull request.
func matchPullIssue(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, act *pullActivity) {
	if !issue.IsPull || issue.IsClosed {
		return
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		log.Error("%s %s: issue.LoadPullRequest: %v", logPrefix, act.name, err)
		return
	}
	matchPullRequest(ctx, doer, issue.PullRequest, act)
}

// IssueChangeLabels runs labeled for the labels added and unlabeled for the ones removed. A replace passes every new
// label and every old one, so a label in both changed nothing.
func (n *Notifier) IssueChangeLabels(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, added, removed []*issues_model.Label) {
	added, removed = issue_service.LabelChanges(removed, added)
	if len(added) > 0 {
		matchPullIssue(ctx, doer, issue, &pullActivity{name: "labeled", added: added, removed: removed})
		matchIssue(ctx, doer, issue, &issueActivity{name: "labeled", added: added, removed: removed})
	}
	if len(removed) > 0 {
		matchPullIssue(ctx, doer, issue, &pullActivity{name: "unlabeled", added: added, removed: removed})
		matchIssue(ctx, doer, issue, &issueActivity{name: "unlabeled", added: added, removed: removed})
	}
}

// IssueClearLabels runs unlabeled with the labels the clear loaded before removing them.
func (n *Notifier) IssueClearLabels(ctx context.Context, doer *user_model.User, issue *issues_model.Issue) {
	matchPullIssue(ctx, doer, issue, &pullActivity{name: "unlabeled", removed: issue.Labels, cleared: true})
	matchIssue(ctx, doer, issue, &issueActivity{name: "unlabeled", removed: issue.Labels, cleared: true})
}

func (n *Notifier) IssueChangeAssignee(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, _ *user_model.User, removed bool, _ *issues_model.Comment) {
	matchPullIssue(ctx, doer, issue, &pullActivity{name: util.Iif(removed, "unassigned", "assigned")})
	matchIssue(ctx, doer, issue, &issueActivity{name: util.Iif(removed, "unassigned", "assigned")})
}

// IssueChangeMilestone runs milestoned when the issue or pull request has a milestone after the change, as Actions.
func (n *Notifier) IssueChangeMilestone(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, _ int64) {
	activity := util.Iif(issue.MilestoneID > 0, "milestoned", "demilestoned")
	matchPullIssue(ctx, doer, issue, &pullActivity{name: activity})
	matchIssue(ctx, doer, issue, &issueActivity{name: activity})
}

// PullRequestReviewRequest runs once for a team's review request, which Gitea sends once per team member, with no reviewer.
func (n *Notifier) PullRequestReviewRequest(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, reviewer *user_model.User, isRequest bool, comment *issues_model.Comment) {
	if comment != nil && comment.AssigneeTeamID > 0 {
		members, err := organization.GetTeamMembers(ctx, &organization.SearchMembersOptions{TeamID: comment.AssigneeTeamID})
		if err != nil {
			log.Error("%s members of team %d: %v", logPrefix, comment.AssigneeTeamID, err)
			return
		}
		// as teamReviewRequestNotify, which leaves the pull request's author out
		if i := slices.IndexFunc(members, func(u *user_model.User) bool { return u.ID != issue.PosterID }); i < 0 || members[i].ID != reviewer.ID {
			return
		}
		reviewer = nil
	}
	matchPullIssue(ctx, doer, issue, &pullActivity{name: util.Iif(isRequest, "review_requested", "review_request_removed"), reviewer: reviewer})
}

// PullRequestReview runs the triggers that take a submitted review. Pending reviews never get here.
func (n *Notifier) PullRequestReview(ctx context.Context, pr *issues_model.PullRequest, review *issues_model.Review, c *issues_model.Comment, _ []*user_model.User) {
	bumpHistoryIssueID(ctx, pr.IssueID)
	if err := review.LoadReviewer(ctx); err != nil {
		log.Error("%s PullRequestReview: review.LoadReviewer: %v", logPrefix, err)
		return
	} else if review.Reviewer == nil {
		return // a migrated review
	}
	var commentID int64
	if c != nil {
		commentID = c.ID
	}
	matchPullRequestReview(ctx, review.Reviewer, pr, review, "submitted", "", "", commentID)
}

// UpdateComment runs the triggers that take an edited comment, or an edited review when a review's summary changes.
func (n *Notifier) UpdateComment(ctx context.Context, doer *user_model.User, c *issues_model.Comment, oldContent string) {
	bumpHistoryIssueID(ctx, c.IssueID)
	if c.Content == oldContent {
		return
	}
	if c.Type != issues_model.CommentTypeReview {
		matchComment(ctx, doer, c, &commentActivity{name: "edited", oldBody: &oldContent})
		return
	}
	review, err := issues_model.GetReviewByID(ctx, c.ReviewID)
	if err != nil {
		log.Error("%s UpdateComment: review %d: %v", logPrefix, c.ReviewID, err)
		return
	}
	matchReviewOfIssue(ctx, doer, review, "edited", "", "")
}

// CreateIssueComment runs the triggers that take a created comment, and a pull request's reviews read it. It and the comment hooks below also read the
// issue's text again for search.
func (n *Notifier) CreateIssueComment(ctx context.Context, doer *user_model.User, _ *repo_model.Repository, issue *issues_model.Issue, c *issues_model.Comment, _ []*user_model.User) {
	bumpHistoryIssue(ctx, issue)
	matchComment(ctx, doer, c, &commentActivity{name: "created"})
	notePullComments(ctx, issue, c)
}

// DeleteComment runs the triggers that take a deleted comment, and removes its made by agent marker and suggestion;
// reconciliation removes those of comments that went without this.
func (n *Notifier) DeleteComment(ctx context.Context, doer *user_model.User, c *issues_model.Comment) {
	bumpHistoryIssueID(ctx, c.IssueID)
	if err := anorak_model.DeleteAgentMadeComment(ctx, c.ID); err != nil {
		log.Error("%s DeleteComment: marker of comment %d: %v", logPrefix, c.ID, err)
	}
	matchComment(ctx, doer, c, &commentActivity{name: "deleted"})
}

func (n *Notifier) PullRequestCodeComment(ctx context.Context, pr *issues_model.PullRequest, _ *issues_model.Comment, _ []*user_model.User) {
	bumpHistoryIssueID(ctx, pr.IssueID)
}

// PullReviewDismiss runs the triggers that take a dismissed review. A push dismissing it carries its commits on the comment.
func (n *Notifier) PullReviewDismiss(ctx context.Context, doer *user_model.User, review *issues_model.Review, comment *issues_model.Comment) {
	bumpHistoryIssueID(ctx, review.IssueID)
	matchReviewOfIssue(ctx, doer, review, "dismissed", comment.OldCommit, comment.NewCommit)
}

func matchReviewOfIssue(ctx context.Context, doer *user_model.User, review *issues_model.Review, activity, before, headSHA string) {
	if err := review.LoadIssue(ctx); err != nil {
		log.Error("%s %s review %d: review.LoadIssue: %v", logPrefix, activity, review.ID, err)
		return
	}
	if err := review.Issue.LoadPullRequest(ctx); err != nil {
		log.Error("%s %s review %d: issue.LoadPullRequest: %v", logPrefix, activity, review.ID, err)
		return
	}
	matchPullRequestReview(ctx, doer, review.Issue.PullRequest, review, activity, before, headSHA, 0)
}

// NewRelease runs the triggers that take a published release, also one published from a draft or made from a tag, as
// GitHub: published, then prereleased or released.
func (n *Notifier) NewRelease(ctx context.Context, rel *repo_model.Release) {
	matchRelease(ctx, nil, rel, "published")
	matchRelease(ctx, nil, rel, util.Iif(rel.IsPrerelease, "prereleased", "released"))
}

// ChangeRelease runs an edit's triggers, and released for a prerelease made a release. A draft whose tag already exists
// is published through it, without NewRelease.
func (n *Notifier) ChangeRelease(ctx context.Context, doer *user_model.User, old, rel *repo_model.Release) {
	if old.IsDraft {
		matchRelease(ctx, doer, rel, "published")
		matchRelease(ctx, doer, rel, util.Iif(rel.IsPrerelease, "prereleased", "released"))
		return
	}
	matchRelease(ctx, doer, rel, "edited")
	if old.IsPrerelease && !rel.IsPrerelease {
		matchRelease(ctx, doer, rel, "released")
	}
}

// DeleteRelease runs the triggers that take a deleted release. Deleting a tag sends it too, with the tag's own row
// already deleted, while a deleted release keeps its row as a tag's.
func (n *Notifier) DeleteRelease(ctx context.Context, doer *user_model.User, rel *repo_model.Release) {
	if exists, err := db.ExistByID[repo_model.Release](ctx, rel.ID); err != nil {
		log.Error("%s release %d: %v", logPrefix, rel.ID, err)
		return
	} else if !exists {
		return
	}
	matchRelease(ctx, doer, rel, "deleted")
}

// WorkflowRunStatusUpdate advances the Anorak run an Actions run belongs to.
func (n *Notifier) PackageCreate(ctx context.Context, doer *user_model.User, pd *packages_model.PackageDescriptor) {
	matchPackage(ctx, doer, pd, "published")
}

func (n *Notifier) PackageDelete(ctx context.Context, doer *user_model.User, pd *packages_model.PackageDescriptor) {
	matchPackage(ctx, doer, pd, "deleted")
}

func (n *Notifier) WorkflowRunStatusUpdate(ctx context.Context, _ *repo_model.Repository, _ *user_model.User, run *actions_model.ActionRun) {
	if !run.Status.IsDone() {
		return
	}
	if run.WorkflowID == anorak_model.BeforePublishingWorkflow {
		beforeRunEnded(ctx, run)
		return
	}
	f, err := anorak_model.GetRunFileByActionRun(ctx, run.ID)
	if errors.Is(err, util.ErrNotExist) {
		return
	} else if err != nil {
		log.Error("%s run file of action run %d: %v", logPrefix, run.ID, err)
		return
	}
	advanceRun(ctx, f.RunID)
}
