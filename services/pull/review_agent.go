// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package pull

import (
	"context"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	notify_service "gitea.dev/services/notify"
)

// AgentCodeComment is one code comment of an agent's review: on the new side of the reviewed range, with its marker and
// its suggested change, if any.
type AgentCodeComment struct {
	TreePath   string
	Line       int64
	Content    string
	Marker     *anorak_model.AgentMadeComment
	Suggestion *anorak_model.PullSuggestion
}

// AgentReview is a review an agent posts in a person's name, at the commits it read.
type AgentReview struct {
	Doer     *user_model.User
	Issue    *issues_model.Issue // the pull request's, its repo and pull request loaded
	Type     issues_model.ReviewType
	Content  string
	BaseSHA  string
	HeadSHA  string
	Marker   *anorak_model.AgentMadeComment
	Comments []AgentCodeComment
	InTx     func(ctx context.Context, timeline *issues_model.Comment) error // also written in the posting's transaction
}

// PostAgentReview posts an agent's review (docs/anorak/agents.md, "Posting a review"): the review at the reviewed head,
// its timeline comment and code comments, their marker rows and suggestion rows, in one transaction, never through the
// doer's pending review. A code comment on lines that changed since the reviewed head is Outdated. The notifications go
// out once it committed, so no hook sees an agent's comment without its marker.
func PostAgentReview(ctx context.Context, gitRepo *git.Repository, r *AgentReview) (*issues_model.Review, []*issues_model.Comment, error) {
	issue, pr := r.Issue, r.Issue.PullRequest
	stale, err := reviewStale(ctx, gitRepo, issue, r.Type, r.HeadSHA)
	if err != nil {
		return nil, nil, err
	}
	head, err := gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
	if err != nil {
		return nil, nil, err
	}
	var review *issues_model.Review
	var timeline *issues_model.Comment
	var comments []*issues_model.Comment
	mentions := map[int64][]*user_model.User{}
	err = db.WithTx(ctx, func(ctx context.Context) error {
		if review, timeline, err = issues_model.SubmitNewReview(ctx, r.Doer, issue, r.Type, r.Content, r.HeadSHA, stale); err != nil {
			return err
		}
		if mentions[timeline.ID], err = issues_model.FindAndUpdateIssueMentions(ctx, issue, r.Doer, timeline.Content); err != nil {
			return err
		}
		r.Marker.CommentID, r.Marker.ReviewID = timeline.ID, review.ID
		if err := db.Insert(ctx, r.Marker); err != nil {
			return err
		}
		for _, c := range r.Comments {
			comment, err := createCodeComment(ctx, r.Doer, issue.Repo, issue, c.Content, c.TreePath, c.Line, review.ID, nil, &reviewedCommits{base: r.BaseSHA, head: r.HeadSHA})
			if err != nil {
				return err
			}
			if head != r.HeadSHA {
				if err := checkInvalidation(ctx, comment, issue.Repo, gitRepo, pr.GetGitHeadRefName()); err != nil {
					return err
				}
			}
			if mentions[comment.ID], err = issues_model.FindAndUpdateIssueMentions(ctx, issue, r.Doer, comment.Content); err != nil {
				return err
			}
			c.Marker.CommentID, c.Marker.ReviewID = comment.ID, review.ID
			if err := db.Insert(ctx, c.Marker); err != nil {
				return err
			}
			if c.Suggestion != nil {
				c.Suggestion.CommentID = comment.ID
				if err := db.Insert(ctx, c.Suggestion); err != nil {
					return err
				}
			}
			comments = append(comments, comment)
		}
		if r.InTx != nil {
			return r.InTx(ctx, timeline)
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	notify_service.PullRequestReview(ctx, pr, review, timeline, mentions[timeline.ID])
	for _, c := range comments {
		notify_service.PullRequestCodeComment(ctx, pr, c, mentions[c.ID])
	}
	return review, comments, nil
}

// AgentReply is a reply an agent posts in a person's name in a conversation of a pull request.
type AgentReply struct {
	Doer    *user_model.User
	Issue   *issues_model.Issue   // the pull request's, its repo loaded
	First   *issues_model.Comment // the conversation's first comment
	Content string
	Marker  *anorak_model.AgentMadeComment
	InTx    func(ctx context.Context, reply *issues_model.Comment) error // also written in the posting's transaction
}

// PostAgentReply posts an agent's reply (docs/anorak/agents.md, "Replies to the reviewer"): the code comment in the
// conversation, as Gitea's reply makes it and never in a pending review, its mentions and its marker row, in one
// transaction. The notification goes out once it committed, so no hook sees the reply without its marker.
func PostAgentReply(ctx context.Context, r *AgentReply) (*issues_model.Comment, error) {
	var comment *issues_model.Comment
	var mentions []*user_model.User
	err := db.WithTx(ctx, func(ctx context.Context) error {
		var err error
		if comment, err = createCodeComment(ctx, r.Doer, r.Issue.Repo, r.Issue, r.Content, r.First.TreePath, r.First.Line, r.First.ReviewID, nil, nil); err != nil {
			return err
		}
		if mentions, err = issues_model.FindAndUpdateIssueMentions(ctx, r.Issue, r.Doer, comment.Content); err != nil {
			return err
		}
		r.Marker.CommentID, r.Marker.ReviewID = comment.ID, r.First.ReviewID
		if err := db.Insert(ctx, r.Marker); err != nil || r.InTx == nil {
			return err
		}
		return r.InTx(ctx, comment)
	})
	if err != nil {
		return nil, err
	}
	notify_service.CreateIssueComment(ctx, r.Doer, r.Issue.Repo, r.Issue, comment, mentions)
	return comment, nil
}
