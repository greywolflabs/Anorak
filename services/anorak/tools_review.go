// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"path"
	"strconv"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	issue_service "gitea.dev/services/issue"
	pull_service "gitea.dev/services/pull"
)

// The tool set's pull request reviews (docs/anorak/agents.md, "Pipeline tools for reviews"): a pipeline posts a
// review or a reply as the person its node runs as, marked as the pipeline's, so it never passes for the reviewer.

func init() {
	sharedTools["post_pull_review"] = sharedTool{call: reviewTool, readBack: reviewReadBack}
	sharedTools["reply_to_review_comment"] = sharedTool{call: replyTool, readBack: commentReadBack}
}

// mayComment refuses a person who can't comment on the pull request: it's locked for them, or its author or the repo's
// owner blocked them.
func (c *toolCall) mayComment(ctx context.Context, perm access_model.Permission, issue *issues_model.Issue) error {
	if issue_service.IsLockedForDoer(issue, perm) {
		return refused("pull request #%d is locked, and %s can't write to it", issue.Index, c.actor.Name)
	}
	if user_model.IsUserBlockedBy(ctx, c.actor, issue.PosterID, c.repo.OwnerID) && !access_model.IsUserRepoAdmin(ctx, c.repo, c.actor) {
		return refused("%s is blocked from commenting on pull request #%d", c.actor.Name, issue.Index)
	}
	return nil
}

// pipelineName names the run's pipeline as its Pipelines tab does: its trigger's name, else its file's.
func (c *toolCall) pipelineName(ctx context.Context) (string, error) {
	if c.runID != 0 {
		run, err := anorak_model.GetRun(ctx, c.runID)
		if err != nil {
			return "", err
		}
		if run.TriggerName != "" {
			return run.TriggerName, nil
		}
	}
	name := path.Base(c.run.WorkflowID)
	return strings.TrimSuffix(name, path.Ext(name)), nil
}

// pipelineMarker makes the markers of what the call posts on a pull request: the pipeline's, never a reviewer's.
func (c *toolCall) pipelineMarker(ctx context.Context, issueID int64) (func(kind string) *anorak_model.AgentMadeComment, error) {
	name, err := c.pipelineName(ctx)
	if err != nil {
		return nil, err
	}
	return func(kind string) *anorak_model.AgentMadeComment {
		return &anorak_model.AgentMadeComment{IssueID: issueID, RepoID: c.repo.ID, Source: anorak_model.MadeCommentPipeline, Pipeline: name, RunID: c.runID, Kind: kind}
	}, nil
}

// reviewTool posts a plain review, never an approval, at the pull request's head now, of all its changes: the findings
// on the changed lines become code comments with their suggestions, the rest go in the review's text.
func reviewTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	pr, err := c.pull(ctx, perm)
	if err != nil {
		return nil, err
	}
	if err := c.mayComment(ctx, perm, pr.Issue); err != nil {
		return nil, err
	}
	answer := &agent.ReviewCompleted{Verdict: agent.ReviewVerdict(c.fields["verdict"]), Summary: c.fields["summary"]}
	if s := strings.TrimSpace(c.fields["findings"]); s != "" {
		if err := json.Unmarshal([]byte(s), &answer.Findings); err != nil {
			return nil, refused("findings must be a JSON array of findings: %v", err)
		}
	}
	if err := answer.Check(); err != nil {
		return nil, refused("%v", err)
	}
	head, err := headSHA(ctx, pr)
	if err != nil {
		return nil, err
	}
	base := pr.MergeBase
	placed, err := pullHunks(ctx, c.repo, base, head, answer.Findings)
	if err != nil {
		return nil, err
	}
	commits, err := countCommits(ctx, c.repo, base, head)
	if err != nil {
		return nil, err
	}
	marker, err := c.pipelineMarker(ctx, pr.IssueID)
	if err != nil {
		return nil, err
	}
	if err := c.repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	pr.Issue.PullRequest = pr
	var timeline *issues_model.Comment
	r := &pull_service.AgentReview{
		Doer: c.actor, Issue: pr.Issue, Type: issues_model.ReviewTypeComment, BaseSHA: base, HeadSHA: head, Marker: marker(anorak_model.MadeCommentReview),
		InTx: func(ctx context.Context, posted *issues_model.Comment) error {
			timeline = posted
			return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, posted.ID)
		},
	}
	r.Marker.Verdict, r.Marker.BaseSHA, r.Marker.HeadSHA, r.Marker.Commits, r.Marker.Full = string(answer.Verdict), base, head, commits, true
	unplaced, err := placeFindings(ctx, c.repo, pr, head, answer.Findings, placed, r, marker)
	if err != nil {
		return nil, err
	}
	r.Content = pullReviewText(answer.Summary, unplaced, nil)
	gitRepo, err := git.OpenRepository(ctx, c.repo)
	if err != nil {
		return nil, err
	}
	defer gitRepo.Close()
	review, _, err := pull_service.PostAgentReview(ctx, gitRepo, r)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": review.ID, "url": timeline.HTMLURL(ctx)}, nil
}

// reviewReadBack answers an earlier attempt that posted its review: the reservation holds its timeline comment.
func reviewReadBack(ctx context.Context, c *toolCall) (map[string]any, bool, error) {
	if c.res.WrittenID == 0 {
		return nil, false, nil
	}
	comment, err := issues_model.GetCommentByID(ctx, c.res.WrittenID)
	if issues_model.IsErrCommentNotExist(err) {
		return nil, false, refused("the review an earlier attempt posted was deleted")
	} else if err != nil {
		return nil, false, err
	}
	return map[string]any{"id": comment.ReviewID, "url": comment.HTMLURL(ctx)}, true, nil
}

// replyTool replies in the conversation of a review comment on a pull request of the code repo, as Gitea's reply does.
func replyTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	id, _ := strconv.ParseInt(c.fields["comment_id"], 10, 64)
	comment, issue, err := c.reviewComment(ctx, perm, id)
	if err != nil {
		return nil, err
	}
	if err := c.mayComment(ctx, perm, issue); err != nil {
		return nil, err
	}
	first, err := pullConversationFirst(ctx, comment)
	if err != nil {
		return nil, err
	}
	marker, err := c.pipelineMarker(ctx, issue.ID)
	if err != nil {
		return nil, err
	}
	reply, err := pull_service.PostAgentReply(ctx, &pull_service.AgentReply{
		Doer: c.actor, Issue: issue, First: first, Content: c.fields["body"], Marker: marker(anorak_model.MadeCommentReply),
		InTx: func(ctx context.Context, reply *issues_model.Comment) error {
			return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, reply.ID)
		},
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": reply.ID, "url": reply.HTMLURL(ctx)}, nil
}

// reviewComment is a published review comment of a pull request of the code repo that the person may read, with its
// pull request; any other comment is refused alike, so the answer doesn't tell other repos' comments apart.
func (c *toolCall) reviewComment(ctx context.Context, perm access_model.Permission, id int64) (*issues_model.Comment, *issues_model.Issue, error) {
	none := refused("%s has no review comment %d", c.repo.FullName(), id)
	comment, err := issues_model.GetCommentByID(ctx, id)
	if issues_model.IsErrCommentNotExist(err) {
		return nil, nil, none
	} else if err != nil {
		return nil, nil, err
	}
	if comment.Type != issues_model.CommentTypeCode || comment.ReviewID == 0 {
		return nil, nil, none
	}
	issue, err := issues_model.GetIssueByID(ctx, comment.IssueID)
	if issues_model.IsErrIssueNotExist(err) {
		return nil, nil, none
	} else if err != nil {
		return nil, nil, err
	}
	if issue.RepoID != c.repo.ID || !issue.IsPull {
		return nil, nil, none
	}
	if !perm.CanReadIssuesOrPulls(true) {
		return nil, nil, refused("%s can't read pull requests in %s", c.actor.Name, c.repo.FullName())
	}
	review, err := issues_model.GetReviewByID(ctx, comment.ReviewID)
	if issues_model.IsErrReviewNotExist(err) {
		return nil, nil, none
	} else if err != nil {
		return nil, nil, err
	}
	if review.Type == issues_model.ReviewTypePending { // only its author sees it
		return nil, nil, none
	}
	issue.Repo = c.repo
	if err := issue.LoadPullRequest(ctx); err != nil {
		return nil, nil, err
	}
	issue.PullRequest.Issue = issue
	return comment, issue, nil
}
