// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/modules/anorak/agent"
)

// buildLinkedIssues are the task's linked issues as an attempt of it starts, in the order linked, read with the
// driver's access: one the driver can't read is left out, and one that some reader of the task can't read holds only
// its ID, since the agent may repeat what it reads where every reader sees it.
func buildLinkedIssues(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) ([]agent.LinkedIssue, error) {
	links, err := taskIssueLinks(ctx, task)
	if err != nil || len(links) == 0 {
		return nil, err
	}
	driver, err := taskDriver(ctx, task)
	if err != nil {
		return nil, err
	}
	issues := make([]*issues_model.Issue, len(links))
	for i, l := range links {
		issues[i] = l.Issue
	}
	reads, err := IssuesReadBy(ctx, driver, issues)
	if err != nil {
		return nil, err
	}
	writers := map[[2]int64]bool{} // by repo and user
	out := make([]agent.LinkedIssue, 0, len(issues))
	for _, issue := range issues {
		if !reads[issue.ID] {
			continue
		}
		open, err := OpenToTaskReaders(ctx, repo, issue)
		if err != nil {
			return nil, err
		}
		if !open {
			out = append(out, agent.LinkedIssue{IssueID: issue.ID, Private: true})
			continue
		}
		item := agent.LinkedIssue{IssueID: issue.ID, Repo: issue.Repo.FullName(), Number: issue.Index, Title: issue.Title, State: string(issue.State()), Body: issue.Content}
		if item.Comments, err = newestIssueComments(ctx, issue, writers); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return agent.TrimLinkedIssues(out), nil
}

// newestIssueComments are the issue's newest comments, oldest first, each saying whether its author can write to the
// issue's repo's code; writers caches that by repo and user.
func newestIssueComments(ctx context.Context, issue *issues_model.Issue, writers map[[2]int64]bool) ([]agent.IssueComment, error) {
	var comments issues_model.CommentList
	if err := db.GetEngine(ctx).Where("issue_id = ? AND type = ?", issue.ID, issues_model.CommentTypeComment).
		OrderBy("created_unix DESC, id DESC").Limit(agent.MaxIssueComments).Find(&comments); err != nil || len(comments) == 0 {
		return nil, err // none is omitted, not an empty list
	}
	if err := comments.LoadPosters(ctx); err != nil {
		return nil, err
	}
	slices.Reverse(comments)
	out := make([]agent.IssueComment, len(comments))
	for i, c := range comments {
		out[i] = agent.IssueComment{Author: c.Poster.Name, Created: c.CreatedUnix.AsTime().UTC(), Body: c.Content}
		if c.Poster.ID <= 0 { // a ghost
			continue
		}
		key := [2]int64{issue.RepoID, c.Poster.ID}
		writer, ok := writers[key]
		if !ok {
			perm, err := access_model.GetIndividualUserRepoPermission(ctx, issue.Repo, c.Poster)
			if err != nil {
				return nil, err
			}
			writer = perm.CanWrite(unit_model.TypeCode)
			writers[key] = writer
		}
		out[i].Writer = writer
	}
	return out, nil
}

// buildPullLines is the block of the task's links for the pull request its agent opens, as the server writes it; none
// in a repo whose pull requests open upstream.
func buildPullLines(ctx context.Context, repo *repo_model.Repository, task *anorak_model.AgentTask) (string, error) {
	if _, _, ok := upstreamOf(repo); ok {
		return "", nil
	}
	return TaskPullBlock(ctx, task, repo, false)
}
