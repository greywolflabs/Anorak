// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package repo

import (
	"errors"
	"net/http"
	"strconv"

	issues_model "gitea.dev/models/issues"
	"gitea.dev/modules/base"
	"gitea.dev/modules/setting"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"

	"github.com/google/uuid"
)

// PullAgentReview is the page's Review again and Review this pull request, posted by form-fetch-action: it goes back
// to the pull request, flashing a refusal's sentence, or that a review was queued already.
func PullAgentReview(ctx *context.Context) {
	if !setting.AnorakAgents.PullReviews {
		ctx.NotFound(nil)
		return
	}
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	answer, err := anorak_service.AskPullReviewAs(ctx, ctx.Doer, ctx.Repo.Repository, issue.PullRequest, ctx.FormString("action"), ctx.FormString("head"), ctx.FormString("idempotency_key"))
	if refused, ok := errors.AsType[*anorak_service.AgentError](err); ok && refused.Status == http.StatusNotFound {
		ctx.NotFound(nil)
		return
	} else if ok && refused.Status < http.StatusInternalServerError {
		ctx.Flash.Error(refused.Msg)
	} else if err != nil {
		ctx.ServerError("AskPullReviewAs", err)
		return
	} else if answer.AlreadyQueued {
		ctx.Flash.Info(ctx.Tr("repo.pulls.agent_review.already_queued"))
	}
	ctx.JSONRedirect(issue.Link())
}

// PullApplySuggestion is the page's Apply on a suggested change, posted by form-fetch-action: it goes back to the pull
// request's changed files, flashing the commit or a refusal's sentence.
func PullApplySuggestion(ctx *context.Context) {
	if !setting.AnorakAgents.PullReviews {
		ctx.NotFound(nil)
		return
	}
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	comment, err := issues_model.GetCommentByID(ctx, ctx.PathParamInt64("id"))
	if issues_model.IsErrCommentNotExist(err) || err == nil && comment.IssueID != issue.ID {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetCommentByID", err)
		return
	}
	answer, err := anorak_service.ApplySuggestion(ctx, ctx.Doer, ctx.Repo.Repository, comment.ID, ctx.FormString("idempotency_key"))
	if refused, ok := errors.AsType[*anorak_service.AgentError](err); ok && refused.Status == http.StatusNotFound {
		ctx.NotFound(nil)
		return
	} else if ok && refused.Status < http.StatusInternalServerError {
		ctx.Flash.Error(refused.Msg)
	} else if err != nil {
		ctx.ServerError("ApplySuggestion", err)
		return
	} else {
		ctx.Flash.Success(ctx.Tr("repo.pulls.agent_review.applied", base.ShortSha(answer.SHA)))
	}
	ctx.JSONRedirect(issue.Link() + "/files")
}

// PullFixSuggestion is the page's Fix with an agent on a suggested change, posted by form-fetch-action: it goes to the
// task it made, or back to the pull request's changed files flashing a refusal's sentence.
func PullFixSuggestion(ctx *context.Context) {
	if !setting.AnorakAgents.PullReviews || !setting.AnorakAgents.PullReviewFixes {
		ctx.NotFound(nil)
		return
	}
	issue, ok := getPullInfo(ctx)
	if !ok {
		return
	}
	comment, err := issues_model.GetCommentByID(ctx, ctx.PathParamInt64("id"))
	if issues_model.IsErrCommentNotExist(err) || err == nil && comment.IssueID != issue.ID {
		ctx.NotFound(nil)
		return
	} else if err != nil {
		ctx.ServerError("GetCommentByID", err)
		return
	}
	answer, err := anorak_service.FixSuggestion(ctx, ctx.Doer, ctx.Repo.Repository, comment.ID, ctx.FormString("idempotency_key"))
	if refused, ok := errors.AsType[*anorak_service.AgentError](err); ok && refused.Status == http.StatusNotFound {
		ctx.NotFound(nil)
		return
	} else if ok && refused.Status < http.StatusInternalServerError {
		ctx.Flash.Error(refused.Msg)
		ctx.JSONRedirect(issue.Link() + "/files")
		return
	} else if err != nil {
		ctx.ServerError("FixSuggestion", err)
		return
	}
	ctx.JSONRedirect(ctx.Repo.RepoLink + "/agents/" + strconv.FormatInt(answer.Task, 10))
}

// agentPullReviewPage is the reviewer's part of the pull request page, with the head the page shows and a key for its
// buttons.
type agentPullReviewPage struct {
	*anorak_service.PullReviewPage
	Head, Key string
}

// setAgentPullReview gives the page the reviewer's part for the comments ids, and with row the state row, nothing while
// reviews are off.
func setAgentPullReview(ctx *context.Context, issue *issues_model.Issue, ids []int64, row bool) {
	pr := issue.PullRequest
	pr.Issue = issue
	page, err := anorak_service.GetPullReviewPage(ctx, ctx.Doer, ctx.Repo.Repository, pr, ids, row)
	if err != nil {
		ctx.ServerError("GetPullReviewPage", err)
		return
	}
	if page != nil {
		head, _ := ctx.Data["PullHeadCommitID"].(string) // none when the pull request is broken
		ctx.Data["AgentPullReview"] = &agentPullReviewPage{PullReviewPage: page, Head: head, Key: uuid.NewString()}
	}
}

// prepareIssueViewAgentPullReview gives the Conversation tab the reviewer's part for its reviews and their code comments.
func prepareIssueViewAgentPullReview(ctx *context.Context, issue *issues_model.Issue) {
	var ids []int64
	for _, c := range issue.Comments {
		ids = append(ids, c.ID)
		if c.Review == nil {
			continue
		}
		for _, lines := range c.Review.CodeComments {
			for _, comments := range lines {
				for _, cc := range comments {
					ids = append(ids, cc.ID)
				}
			}
		}
	}
	setAgentPullReview(ctx, issue, ids, !ctx.Repo.Repository.IsArchived)
}

// setAgentPullReviewFiles gives the Files changed tab the reviewer's part for the comments on its diff.
func setAgentPullReviewFiles(ctx *context.Context, issue *issues_model.Issue, comments issues_model.CommentList) {
	ids := make([]int64, len(comments))
	for i, c := range comments {
		ids[i] = c.ID
	}
	setAgentPullReview(ctx, issue, ids, false)
}
