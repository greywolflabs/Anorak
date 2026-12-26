// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"

	"xorm.io/builder"
)

// notePullReview runs pullReviewDue for a hook, which only logs: what it loses, the pass finds again.
func notePullReview(ctx context.Context, pr *issues_model.PullRequest, why anorak_model.PullReviewWhy) {
	if err := pullReviewDue(ctx, pr, why); err != nil {
		log.Error("%s the reviews of pull request %d (%s): %v", logPrefix, pr.ID, why, err)
	}
}

// notePullClosed stops the reviews of a closed or merged pull request.
func notePullClosed(ctx context.Context, pr *issues_model.PullRequest) {
	if !setting.AnorakAgents.PullReviews {
		return
	}
	if err := StopPullReview(ctx, pr, "pull_closed"); err != nil {
		log.Error("%s stop the reviews of closed pull request %d: %v", logPrefix, pr.ID, err)
	}
}

// pullReviewDue takes a pull request's event into account (docs/anorak/agents.md, "What starts a review"). Under the
// pull request's lock it decides whether the event is a transition, so a hook and the pass never count one twice, and for
// one raises auto_seq and asks for the round auto:<head>:<auto_seq>, which the gate starts or stops. A push, or a new base
// branch with another merge base, first withdraws the reviewer's approvals; a push also while the repo's reviews are off.
func pullReviewDue(ctx context.Context, pr *issues_model.PullRequest, why anorak_model.PullReviewWhy) error {
	if !setting.AnorakAgents.PullReviews {
		return nil
	}
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return err
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	return withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		return pullReviewDueLocked(ctx, pr, why)
	})
}

// pullReviewDueLocked is pullReviewDue's work under the pull request's lock, the pull request's repo and issue loaded.
func pullReviewDueLocked(ctx context.Context, pr *issues_model.PullRequest, why anorak_model.PullReviewWhy) error {
	return pullTransition(ctx, pr, why, 0)
}

// pullTransition is pullReviewDueLocked whose new row's bookmark starts just below the comment below, when given, so
// the comment that makes the row is handled; else at the pull request's highest comment.
func pullTransition(ctx context.Context, pr *issues_model.PullRequest, why anorak_model.PullReviewWhy, below int64) error {
	repo := pr.BaseRepo
	row, has, err := anorak_model.GetPullReview(ctx, pr.ID)
	if err != nil {
		return err
	}
	if why == anorak_model.PullReviewPushed {
		if err := withdrawForEvent(ctx, repo, pr, row, "New commits arrived after this approval", ""); err != nil {
			return err
		}
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || !s.PullReviews { // the switch brings the rows in line; a new head gets no status while off
		return err
	}
	head, err := pullHead(ctx, repo, pr)
	if err != nil {
		return err
	}
	mergeBase, err := pullMergeBase(ctx, repo, pr.BaseBranch, head)
	if err != nil {
		return err
	}
	cols := []string{"base"}
	transition := !has || head != row.WantedHead
	if row.Base.Branch != "" && row.Base.Branch != pr.BaseBranch && row.Base.MergeBase != mergeBase {
		row.Base.Seq++
		transition = true
		if err := withdrawForEvent(ctx, repo, pr, row, "The base branch changed after this approval", ""); err != nil {
			return err
		}
	}
	baseMoved := row.Base.Branch != pr.BaseBranch || row.Base.MergeBase != mergeBase
	row.Base.Branch, row.Base.MergeBase = pr.BaseBranch, mergeBase
	reopen, err := pullLatestReopen(ctx, pr)
	if err != nil {
		return err
	}
	if !has { // its comments and reopens so far are passed over
		if row.CommentsThrough, err = pullCommentsThrough(ctx, pr); err != nil {
			return err
		}
		if below > 0 {
			row.CommentsThrough = min(row.CommentsThrough, below-1)
		}
		row.ReopenComment = reopen
		cols = append(cols, "comments_through", "reopen_comment")
	}
	if !transition {
		if transition, err = pullStateCleared(ctx, repo, pr, row, s); err != nil {
			return err
		}
	}
	// a reopen whose close was missed counts too, as does one the pass finds with both hooks missed; the same reopen once
	if (why == anorak_model.PullReviewReopened || why == anorak_model.PullReviewReconcile) && reopen > row.ReopenComment {
		transition = true
		row.ReopenComment = reopen
		cols = append(cols, "reopen_comment")
	}
	if !transition {
		if !baseMoved {
			return nil
		}
		if err := anorak_model.SavePullReview(ctx, row, cols...); err != nil {
			return err
		}
		postReviewStatuses(ctx, repo, row.WantedHead)
		return nil
	}
	row.AutoSeq++
	_, err = askPullReview(ctx, repo, pr, row, head, PullReviewAsk{ID: fmt.Sprintf("auto:%s:%d", head, row.AutoSeq), Why: why}, append(cols, "auto_seq")...)
	return err
}

// pullStateCleared is whether what held the row's reviews back is gone: a row its close left closed on an open pull
// request (a reopen, also at the same head), a draft the gate no longer holds, or a fork's pull request a yes now covers.
func pullStateCleared(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, s *anorak_model.AgentRepoSetting) (bool, error) {
	switch row.State {
	case anorak_model.PullReviewClosed:
		return !pr.Issue.IsClosed, nil
	case anorak_model.PullReviewDraft:
		return s.ReviewDraftsOn || !issues_model.HasWorkInProgressPrefix(pr.Issue.Title), nil
	case anorak_model.PullReviewWaiting:
		if trusted, err := pullFromWriter(ctx, repo, pr); err != nil || trusted {
			return trusted, err
		}
		return pullReviewCleared(ctx, row, pr)
	}
	return false, nil
}

// pullLatestReopen is the ID of the pull request's latest reopen comment, 0 for none.
func pullLatestReopen(ctx context.Context, pr *issues_model.PullRequest) (int64, error) {
	var id int64
	_, err := db.GetEngine(ctx).Table("comment").Where(builder.Eq{"issue_id": pr.IssueID, "type": issues_model.CommentTypeReopen}).
		Select("COALESCE(MAX(id), 0)").Get(&id)
	return id, err
}

// withdrawForEvent withdraws the reviewer's approvals as the row's person, as Gunter when it has none, but for those on
// the commit keep, when given.
func withdrawForEvent(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, message, keep string) error {
	person := user_model.NewGunterUser()
	if row.RunAsID != 0 {
		u, err := user_model.GetUserByID(ctx, row.RunAsID)
		if err == nil {
			person = u
		} else if !user_model.IsErrUserNotExist(err) {
			return err
		}
	}
	_, err := withdrawPullApprovals(ctx, repo, pr, person, message, keep)
	return err
}

// pullCommentsThrough is the pull request's highest comment ID, where a new row's comments start.
func pullCommentsThrough(ctx context.Context, pr *issues_model.PullRequest) (int64, error) {
	var through int64
	_, err := db.GetEngine(ctx).Table("comment").Where(builder.Eq{"issue_id": pr.IssueID}).Select("COALESCE(MAX(id), 0)").Get(&through)
	return through, err
}
