// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/commitstatus"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	commitstatus_service "gitea.dev/services/repository/commitstatus"

	"xorm.io/builder"
)

// createReviewStatus is the one write of the anorak-review status.
var createReviewStatus = commitstatus_service.CreateReservedCommitStatus

// beforeReviewStatusWrite runs in tests between reading a commit's rows and writing its status.
var beforeReviewStatusWrite func(ctx context.Context)

const notReviewedText = "Not reviewed yet. Write /review to ask for a review."

// reviewResult is what one pull request's row says its head's check is.
type reviewResult struct {
	state commitstatus.CommitStatusState
	text  string
}

// reviewWorstFirst orders the results of pull requests that share a head.
var reviewWorstFirst = []commitstatus.CommitStatusState{commitstatus.CommitStatusFailure, commitstatus.CommitStatusError, commitstatus.CommitStatusPending, commitstatus.CommitStatusSuccess}

// postReviewStatuses writes the check of each head once. A failure is logged: its rows stay due, for the pass.
func postReviewStatuses(ctx context.Context, repo *repo_model.Repository, heads ...string) {
	for i, sha := range heads {
		if sha == "" || slices.Contains(heads[:i], sha) {
			continue
		}
		if err := postReviewStatus(ctx, repo, sha); err != nil {
			log.Warn("%s the anorak-review status of %s@%s: %v", logPrefix, repo.FullName(), sha, err)
		}
	}
}

// postReviewStatus works out the commit's anorak-review status and writes it (docs/anorak/agents.md, "The anorak-review
// check"), under the commit's lock, which is taken last: the worst result of the open pull requests at it, then each
// row's status_due cleared while its status_gen is still the one read, so a change meanwhile waits for the next write.
func postReviewStatus(ctx context.Context, repo *repo_model.Repository, sha string) error {
	if !setting.AnorakAgents.PullReviews || sha == "" {
		return nil
	}
	return globallock.LockAndDo(ctx, fmt.Sprintf("anorak_review_status:%d:%s", repo.ID, sha), func(ctx context.Context) error {
		rows, err := anorak_model.OpenPullReviewsAt(ctx, repo.ID, sha)
		if err != nil {
			return err
		}
		latest, err := latestReviewStatus(ctx, repo.ID, sha)
		if err != nil {
			return err
		}
		var worst *reviewResult
		var from *issues_model.PullRequest
		results := 0
		for _, row := range rows {
			pr, err := issues_model.GetPullRequestByID(ctx, row.PullID)
			if err != nil {
				return err
			}
			res, err := pullReviewResult(ctx, repo, row, sha, latest != nil)
			if err != nil {
				return err
			}
			if res == nil {
				continue
			}
			results++
			if worst == nil || slices.Index(reviewWorstFirst, res.state) < slices.Index(reviewWorstFirst, worst.state) {
				worst, from = res, pr
			}
		}
		if beforeReviewStatusWrite != nil {
			beforeReviewStatusWrite(ctx)
		}
		if worst != nil {
			status := &git_model.CommitStatus{
				State: worst.state, Context: commitstatus_service.ReviewStatusContext, Description: worst.text,
				TargetURL: fmt.Sprintf("%s/pulls/%d", repo.Link(), from.Index),
			}
			if results > 1 {
				status.Description += fmt.Sprintf(" · #%d", from.Index)
			}
			if latest == nil || latest.CreatorID != user_model.GunterUserID || latest.State != status.State ||
				latest.Description != status.Description || latest.TargetURL != status.TargetURL {
				if err := createReviewStatus(ctx, repo, user_model.NewGunterUser(), sha, status); err != nil {
					return err
				}
			}
		}
		for _, row := range rows {
			if err := anorak_model.ClearPullStatusDue(ctx, row.ID, row.StatusGen); err != nil {
				return err
			}
		}
		return nil
	})
}

// latestReviewStatus is the commit's anorak-review status that stands, nil when it has none.
func latestReviewStatus(ctx context.Context, repoID int64, sha string) (*git_model.CommitStatus, error) {
	statuses, err := git_model.GetLatestCommitStatus(ctx, repoID, sha, db.ListOptionsAll)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(statuses, func(s *git_model.CommitStatus) bool { return s.Context == commitstatus_service.ReviewStatusContext }); i >= 0 {
		return statuses[i], nil
	}
	return nil, nil //nolint:nilnil // no status yet
}

// pullReviewResult is what the row says the check at sha is (docs/anorak/agents.md, "The review's tables"), nil for
// none: a closed pull request, or reviews off on a head that has no anorak-review status.
func pullReviewResult(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PullReview, sha string, hasStatus bool) (*reviewResult, error) {
	pending := func(text string) (*reviewResult, error) {
		return &reviewResult{state: commitstatus.CommitStatusPending, text: text}, nil
	}
	failed := func(text string) (*reviewResult, error) {
		return &reviewResult{state: commitstatus.CommitStatusError, text: text}, nil
	}
	switch row.State {
	case anorak_model.PullReviewDue, anorak_model.PullReviewRunning:
		return pending("Reviewing…")
	case anorak_model.PullReviewDraft:
		return pending("Draft: reviewed when marked ready")
	case anorak_model.PullReviewWaiting:
		return pending("Waiting for a yes from someone with write access")
	case anorak_model.PullReviewNotReviewed:
		return pending(notReviewedText)
	case anorak_model.PullReviewNoLogin:
		name, err := pullStateName(ctx, row)
		if err != nil {
			return nil, err
		}
		return failed("No review: " + name + " is not signed in to an AI engine on this repository's agent host.")
	case anorak_model.PullReviewHostUpdate:
		return failed("No review: this repository's agent host needs an update.")
	case anorak_model.PullReviewLimited:
		return failed("Review limit reached for today. It starts again tomorrow.")
	case anorak_model.PullReviewDropped:
		reason, err := droppedWords(ctx, row)
		if err != nil {
			return nil, err
		}
		return failed("The review wasn't posted: " + reason + ".")
	case anorak_model.PullReviewOff:
		if !hasStatus {
			return nil, nil //nolint:nilnil // a new head gets no status while reviews are off
		}
		return failed("Pull request reviews are off.")
	case anorak_model.PullReviewIdle, anorak_model.PullReviewFailed, anorak_model.PullReviewStopped:
		return pullRoundResult(ctx, repo, row, sha)
	}
	return nil, nil //nolint:nilnil // closed, or nothing happened yet
}

// pullRoundResult is the check after the row's latest round at sha ended: failure when a posted answer at this head
// says Changes needed, error when the round couldn't finish, success when every reviewer's posted answer says Looks
// good; pending while an answer still waits to be posted, or when the round read another head.
func pullRoundResult(ctx context.Context, repo *repo_model.Repository, row *anorak_model.PullReview, sha string) (*reviewResult, error) {
	task, err := pullRowTask(ctx, repo, row)
	if err != nil {
		return nil, err
	}
	if task == nil || task.PullRound == nil || task.PullRound.Head != "" && (task.PullRound.Head != sha || task.PullRound.BaseSeq != row.Base.Seq) { // a round whose every reviewer was skipped has no head
		return &reviewResult{state: commitstatus.CommitStatusPending, text: notReviewedText}, nil
	}
	turns, err := pullRoundTurns(ctx, task)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(turns, func(t *anorak_model.AgentTurn) bool {
		return t.PullPost == anorak_model.PullPosted && t.Answer != nil && t.Answer.Verdict == agent.VerdictChangesNeeded
	}) {
		high, err := pullHighOpen(ctx, task, row, sha)
		if err != nil {
			return nil, err
		}
		return &reviewResult{state: commitstatus.CommitStatusFailure, text: "Changes needed · " + highOpenText(high)}, nil
	}
	cannot := func(reviewer int64, why string) (*reviewResult, error) {
		name, err := reviewerName(ctx, task, reviewer)
		if err != nil {
			return nil, err
		}
		return &reviewResult{state: commitstatus.CommitStatusError, text: "The review could not finish: " + name + ": " + why}, nil
	}
	switch row.State {
	case anorak_model.PullReviewFailed:
		detail := cmpDetail(row.StateDetail)
		return cannot(detail.Reviewer, reviewReasonWords(detail.Reason))
	case anorak_model.PullReviewStopped:
		_, by, err := user_model.GetPossibleUserByID(ctx, cmpDetail(row.StateDetail).UserID)
		if err != nil {
			return nil, err
		}
		return cannot(task.PullRound.Reviewer, "stopped by "+by.Name)
	}
	if pullRoundLooksGood(turns, sha, "") {
		return &reviewResult{state: commitstatus.CommitStatusSuccess, text: "Looks good · no High findings open"}, nil
	}
	for _, t := range turns {
		switch {
		case t.PullPost == anorak_model.PullDropped:
			return cannot(reviewerOf(t).ID, "its answer wasn't posted")
		case t.Answer == nil:
			return cannot(reviewerOf(t).ID, reviewReasonWords(agent.ReviewNoVerdict))
		}
	}
	return &reviewResult{state: commitstatus.CommitStatusPending, text: "Reviewing…"}, nil // an answer still waits to be posted
}

func cmpDetail(d *anorak_model.PullReviewDetail) anorak_model.PullReviewDetail {
	if d == nil {
		return anorak_model.PullReviewDetail{}
	}
	return *d
}

// pullHighOpen counts the High findings of each reviewer's latest posted answer at sha, those it names still open
// included.
func pullHighOpen(ctx context.Context, task *anorak_model.AgentTask, row *anorak_model.PullReview, sha string) (int, error) {
	answers := taskAnswers{task: task, byTurn: map[string]*agent.ReviewCompleted{}}
	high := 0
	for _, r := range row.Reviewers {
		if r.Head != sha || r.BaseSeq != row.Base.Seq {
			continue
		}
		answer, err := answers.get(ctx, r.Turn)
		if err != nil || answer == nil {
			if err != nil {
				return 0, err
			}
			continue
		}
		for _, f := range answer.Findings {
			if f.Severity == "high" {
				high++
			}
		}
		still, err := answers.refs(ctx, answer.StillOpen)
		if err != nil {
			return 0, err
		}
		for _, f := range still {
			if f.Severity == "high" {
				high++
			}
		}
	}
	return high, nil
}

func highOpenText(n int) string {
	switch n {
	case 0:
		return "no High findings open"
	case 1:
		return "1 High finding open"
	}
	return fmt.Sprintf("%d High findings open", n)
}

// reviewReasonWords says why a reviewer gave no answer, in plain words.
func reviewReasonWords(reason string) string {
	switch reason {
	case agent.ReviewNotConnected:
		return "not signed in"
	case agent.ReviewHostUnsupported:
		return "the agent host needs an update"
	case agent.ReviewNoReviews:
		return "its engine can't review pull requests yet"
	case agent.ReviewNoVerdict:
		return "it ended without an answer"
	case "turns_spent":
		return "it used up its tool calls"
	}
	return "the agent host failed the turn"
}

// reviewerName is the name of the task person's reviewer agent, "a reviewer" once it is gone.
func reviewerName(ctx context.Context, task *anorak_model.AgentTask, id int64) (string, error) {
	p, err := anorak_model.GetAgentProfile(ctx, task.DriverID, id)
	if err != nil || p == nil {
		return "a reviewer", err
	}
	return p.Name, nil
}

// pullStateName is the name of the person the row's state was written for, which its detail keeps.
func pullStateName(ctx context.Context, row *anorak_model.PullReview) (string, error) {
	_, u, err := user_model.GetPossibleUserByID(ctx, cmpDetail(row.StateDetail).UserID)
	if err != nil {
		return "", err
	}
	return u.Name, nil
}

// droppedWords says why the row's answer wasn't posted, in plain words.
func droppedWords(ctx context.Context, row *anorak_model.PullReview) (string, error) {
	reason := cmpDetail(row.StateDetail).Reason
	switch reason {
	case agent.PullDropCannotPost, agent.PullDropNotEligible:
		name, err := pullStateName(ctx, row)
		if err != nil {
			return "", err
		}
		if reason == agent.PullDropCannotPost {
			return name + " can't comment on this pull request", nil
		}
		return "reviews no longer run here as " + name, nil
	case agent.PullDropNotCleared:
		return "the pull request was closed and opened again, so it needs a new yes", nil
	}
	return "it couldn't be posted", nil
}

// reviewStatusBatch is how many open pull requests a switch's save brings in line before the pass takes over.
var reviewStatusBatch = 100

// pullReviewSettingsKey is the lock of a repository's review settings, which a switch's owed statuses hold too.
func pullReviewSettingsKey(repoID int64) string {
	return fmt.Sprintf("anorak_pull_review_settings:%d", repoID)
}

// SweepReviewStatuses brings up to n open pull requests in line with the repository's last switch of its reviews,
// for the pass (docs/anorak/agents.md, "Switching reviews on and off"), and answers how many it did.
func SweepReviewStatuses(ctx context.Context, repo *repo_model.Repository, n int) (did int, err error) {
	err = globallock.LockAndDo(ctx, pullReviewSettingsKey(repo.ID), func(ctx context.Context) error {
		did, err = sweepReviewStatuses(ctx, repo, n)
		return err
	})
	return did, err
}

// sweepReviewStatuses works through the open pull requests after the last one done, by ID, under the settings' lock:
// switched on, each gets a row and a fresh status that replaces whatever stood; switched off, its round stops and its
// row is off, with an error where its head has a status. Each one done moves the mark; the last clears the flag.
func sweepReviewStatuses(ctx context.Context, repo *repo_model.Repository, n int) (int, error) {
	if !setting.AnorakAgents.PullReviews || n <= 0 {
		return 0, nil
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil || s.ReviewStatusSweep == "" {
		return 0, err
	}
	var pulls []*issues_model.PullRequest
	if err := db.GetEngine(ctx).Join("INNER", "issue", "issue.id = pull_request.issue_id").
		Where(builder.Eq{"pull_request.base_repo_id": repo.ID, "issue.is_closed": false, "pull_request.has_merged": false}.And(builder.Gt{"pull_request.id": s.ReviewStatusSweepAfter})).
		OrderBy("pull_request.id").Limit(n).Find(&pulls); err != nil {
		return 0, err
	}
	after := s.ReviewStatusSweepAfter
	for i, pr := range pulls {
		if s.ReviewStatusSweep == anorak_model.ReviewStatusSweepOn {
			err = pullReviewSwitchedOn(ctx, repo, pr)
		} else {
			err = StopPullReview(ctx, pr, "reviews_off")
		}
		if err != nil {
			return i + 1, err
		}
		if moved, err := anorak_model.MoveReviewStatusSweep(ctx, repo.ID, s.ReviewStatusSweep, pr.ID); err != nil || !moved {
			return i + 1, err
		}
		after = pr.ID
	}
	if len(pulls) < n {
		return len(pulls), anorak_model.EndReviewStatusSweep(ctx, repo.ID, s.ReviewStatusSweep, after)
	}
	return len(pulls), nil
}

// pullReviewSwitchedOn is an open pull request as reviews switched on find it: a row, not_reviewed unless it holds a state
// of its own, its comments so far passed over, and a fresh status on its head. No review starts.
func pullReviewSwitchedOn(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) error {
	return withPullReviewLocked(ctx, pr.ID, func(ctx context.Context) error {
		row, _, err := anorak_model.GetPullReview(ctx, pr.ID)
		if err != nil {
			return err
		}
		head, err := revParseCommit(ctx, repo, pr.GetGitHeadRefName())
		if err != nil || head == "" {
			log.Warn("%s pull request %d has no head to post its status on: %v", logPrefix, pr.ID, err)
			return nil
		}
		through, err := pullCommentsThrough(ctx, pr)
		if err != nil {
			return err
		}
		reopen, err := pullLatestReopen(ctx, pr)
		if err != nil {
			return err
		}
		left := row.WantedHead
		row.RepoID, row.PullID, row.WantedHead = repo.ID, pr.ID, head
		row.CommentsThrough, row.ReopenComment = max(row.CommentsThrough, through), max(row.ReopenComment, reopen)
		if row.State == "" || row.State == anorak_model.PullReviewOff || row.State == anorak_model.PullReviewClosed {
			row.State, row.StateDetail, row.Request = anorak_model.PullReviewNotReviewed, nil, nil
		}
		if err := anorak_model.SavePullReview(ctx, row, "repo_id", "pull_id", "wanted_head", "comments_through", "reopen_comment", "state", "state_detail", "request"); err != nil {
			return err
		}
		postReviewStatuses(ctx, repo, left, head)
		return nil
	})
}
