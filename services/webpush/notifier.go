// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package webpush

import (
	"context"
	"strconv"

	issues_model "gitea.dev/models/issues"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	notify_service "gitea.dev/services/notify"
)

// notifier pushes being mentioned, assigned or asked for a review. Mentions come only from new issues, pull requests,
// comments and reviews, never from edits, so an edit never buzzes anyone again.
type notifier struct {
	notify_service.NullNotifier
}

// issuePush queues one push per receiver about the issue; doer never notifies themselves.
func issuePush(ctx context.Context, event Event, doer *user_model.User, issue *issues_model.Issue, receivers ...*user_model.User) {
	if len(receivers) == 0 || doer == nil {
		return
	}
	if err := issue.LoadRepo(ctx); err != nil {
		log.Error("webpush: issue %d: %v", issue.ID, err)
		return
	}
	tag := IssueTag(issue.ID)
	u := unit.TypeIssues
	if issue.IsPull {
		u = unit.TypePullRequests
	}
	for _, r := range receivers {
		if r == nil || r.ID == doer.ID {
			continue
		}
		Enqueue(&Item{
			UserID:  r.ID,
			Event:   event,
			RepoID:  issue.RepoID,
			Unit:    u,
			Doer:    doer.Name,
			Subject: "#" + strconv.FormatInt(issue.Index, 10) + " " + issue.Title,
			Repo:    issue.Repo.FullName(),
			URL:     issue.Link(),
			Tag:     tag,
		})
	}
}

func (*notifier) NewIssue(ctx context.Context, issue *issues_model.Issue, mentions []*user_model.User) {
	if err := issue.LoadPoster(ctx); err != nil {
		log.Error("webpush: issue %d: %v", issue.ID, err)
		return
	}
	issuePush(ctx, EventMentioned, issue.Poster, issue, mentions...)
}

func (*notifier) CreateIssueComment(ctx context.Context, doer *user_model.User, _ *repo_model.Repository, issue *issues_model.Issue, _ *issues_model.Comment, mentions []*user_model.User) {
	issuePush(ctx, EventMentioned, doer, issue, mentions...)
}

func (*notifier) NewPullRequest(ctx context.Context, pr *issues_model.PullRequest, mentions []*user_model.User) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("webpush: pull %d: %v", pr.ID, err)
		return
	}
	if err := pr.Issue.LoadPoster(ctx); err != nil {
		log.Error("webpush: pull %d: %v", pr.ID, err)
		return
	}
	issuePush(ctx, EventMentioned, pr.Issue.Poster, pr.Issue, mentions...)
}

func (*notifier) PullRequestReview(ctx context.Context, pr *issues_model.PullRequest, r *issues_model.Review, _ *issues_model.Comment, mentions []*user_model.User) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("webpush: pull %d: %v", pr.ID, err)
		return
	}
	issuePush(ctx, EventMentioned, r.Reviewer, pr.Issue, mentions...)
}

func (*notifier) PullRequestCodeComment(ctx context.Context, pr *issues_model.PullRequest, c *issues_model.Comment, mentions []*user_model.User) {
	if err := pr.LoadIssue(ctx); err != nil {
		log.Error("webpush: pull %d: %v", pr.ID, err)
		return
	}
	issuePush(ctx, EventMentioned, c.Poster, pr.Issue, mentions...)
}

func (*notifier) IssueChangeAssignee(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, assignee *user_model.User, removed bool, _ *issues_model.Comment) {
	if !removed {
		issuePush(ctx, EventAssigned, doer, issue, assignee)
	}
}

func (*notifier) PullRequestReviewRequest(ctx context.Context, doer *user_model.User, issue *issues_model.Issue, reviewer *user_model.User, isRequest bool, _ *issues_model.Comment) {
	if isRequest {
		issuePush(ctx, EventReviewRequested, doer, issue, reviewer)
	}
}
