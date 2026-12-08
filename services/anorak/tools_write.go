// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	issue_service "gitea.dev/services/issue"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
	release_service "gitea.dev/services/release"
	repo_service "gitea.dev/services/repository"
)

func init() {
	sharedTools["add_label"] = sharedTool{call: addLabelTool, readBack: writtenIssueReadBack(labelsResult)}
	sharedTools["open_issue"] = sharedTool{call: openIssueTool, readBack: writtenIssueReadBack(openedResult)}
	sharedTools["open_pull_request"] = sharedTool{call: openPullTool, readBack: writtenIssueReadBack(openedResult)}
	sharedTools["push"] = sharedTool{call: pushTool, readBack: pushReadBack}
}

const maxTitleRunes = 255 // the API's limit

var commitIDRe = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// listField splits a list field: names separated by commas, blanks and repeats left out.
func listField(s string) []string {
	var out []string
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

// labelsByName finds the code repo's labels by name as the API does: the repo's first, then its org's for names the
// repo lacks. An unknown name is refused.
func (c *toolCall) labelsByName(ctx context.Context, names []string) ([]*issues_model.Label, error) {
	found := map[string]*issues_model.Label{}
	add := func(ids []int64, err error) error {
		if err != nil {
			return err
		}
		labels, err := issues_model.GetLabelsByIDs(ctx, ids)
		if err != nil {
			return err
		}
		for _, l := range labels {
			if old, ok := found[l.Name]; !ok || l.ID < old.ID {
				found[l.Name] = l
			}
		}
		return nil
	}
	if err := add(issues_model.GetLabelIDsInRepoByNames(ctx, c.repo.ID, names)); err != nil {
		return nil, err
	}
	if err := c.repo.LoadOwner(ctx); err != nil {
		return nil, err
	}
	missing := slices.DeleteFunc(slices.Clone(names), func(n string) bool { return found[n] != nil })
	if len(missing) > 0 && c.repo.Owner.IsOrganization() {
		if err := add(issues_model.GetLabelIDsInOrgByNames(ctx, c.repo.OwnerID, missing)); err != nil {
			return nil, err
		}
	}
	labels := make([]*issues_model.Label, 0, len(names))
	for _, n := range names {
		if found[n] == nil {
			return nil, refused("%s has no label named %s", c.repo.FullName(), n)
		}
		labels = append(labels, found[n])
	}
	return labels, nil
}

// anyIssue is the call's issue or pull request, either kind, which the person may read.
func (c *toolCall) anyIssue(ctx context.Context, perm access_model.Permission) (*issues_model.Issue, error) {
	n, err := c.number(false)
	if err != nil {
		return nil, err
	}
	issue, err := issues_model.GetIssueByIndex(ctx, c.repo.ID, n)
	switch {
	case issues_model.IsErrIssueNotExist(err):
		return nil, refused("%s has no issue or pull request #%d", c.repo.FullName(), n)
	case err != nil:
		return nil, err
	case !perm.CanReadIssuesOrPulls(issue.IsPull):
		return nil, refused("%s can't read %ss in %s", c.actor.Name, what(issue.IsPull), c.repo.FullName())
	}
	issue.Repo = c.repo
	return issue, nil
}

func labelsResult(ctx context.Context, issue *issues_model.Issue) (map[string]any, error) {
	names, err := labelNames(ctx, issue)
	if err != nil {
		return nil, err
	}
	return map[string]any{"labels": names}, nil
}

func openedResult(ctx context.Context, issue *issues_model.Issue) (map[string]any, error) {
	return map[string]any{"number": issue.Index, "url": issue.HTMLURL(ctx)}, nil
}

// writtenIssueReadBack answers an earlier attempt that stored the issue it made or labelled on the reservation, in
// the transaction that made it.
func writtenIssueReadBack(result func(context.Context, *issues_model.Issue) (map[string]any, error)) func(context.Context, *toolCall) (map[string]any, bool, error) {
	return func(ctx context.Context, c *toolCall) (map[string]any, bool, error) {
		if c.res.WrittenID == 0 {
			return nil, false, nil
		}
		issue, err := issues_model.GetIssueByID(ctx, c.res.WrittenID)
		if issues_model.IsErrIssueNotExist(err) {
			return nil, false, refused("the %s an earlier attempt wrote to was deleted", what(c.spec.Name == "open_pull_request"))
		} else if err != nil {
			return nil, false, err
		}
		issue.Repo = c.repo
		out, err := result(ctx, issue)
		return out, err == nil, err
	}
}

func addLabelTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	issue, err := c.anyIssue(ctx, perm)
	if err != nil {
		return nil, err
	}
	if !perm.CanWriteIssuesOrPulls(issue.IsPull) {
		return nil, refused("%s can't label %ss in %s", c.actor.Name, what(issue.IsPull), c.repo.FullName())
	}
	labels, err := c.labelsByName(ctx, listField(c.fields["labels"]))
	if err != nil {
		return nil, err
	}
	if err := issue.LoadLabels(ctx); err != nil {
		return nil, err
	}
	before := slices.Clone(issue.Labels)
	labels = slices.DeleteFunc(labels, func(l *issues_model.Label) bool {
		return slices.ContainsFunc(issue.Labels, func(had *issues_model.Label) bool { return had.ID == l.ID })
	})
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if len(labels) > 0 {
			if err := issues_model.NewIssueLabels(ctx, issue, labels, c.actor); err != nil {
				return err
			}
		}
		return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, issue.ID)
	}); err != nil {
		return nil, err
	}
	if added, removed := issue_service.LabelChanges(before, issue.Labels); len(added)+len(removed) > 0 { // a label of an exclusive scope replaces its sibling
		notify_service.IssueChangeLabels(ctx, c.actor, issue, added, removed)
	}
	if issue, err = issues_model.GetIssueByID(ctx, issue.ID); err != nil {
		return nil, err
	}
	return labelsResult(ctx, issue)
}

func (c *toolCall) title() (string, error) {
	title := c.fields["title"]
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", refused("title is longer than %d characters", maxTitleRunes)
	}
	return title, nil
}

func openIssueTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeIssues) {
		return nil, refused("%s can't open issues in %s", c.actor.Name, c.repo.FullName())
	}
	title, err := c.title()
	if err != nil {
		return nil, err
	}
	var labelIDs []int64
	if names := listField(c.fields["labels"]); len(names) > 0 {
		if !perm.CanWrite(unit_model.TypeIssues) {
			return nil, refused("%s can't label issues in %s", c.actor.Name, c.repo.FullName())
		}
		labels, err := c.labelsByName(ctx, names)
		if err != nil {
			return nil, err
		}
		for _, l := range labels {
			labelIDs = append(labelIDs, l.ID)
		}
	}
	if user_model.IsUserBlockedBy(ctx, c.actor, c.repo.OwnerID) {
		return nil, refused("%s is blocked from opening issues in %s", c.actor.Name, c.repo.FullName())
	}
	issue := &issues_model.Issue{RepoID: c.repo.ID, Repo: c.repo, Title: title, PosterID: c.actor.ID, Poster: c.actor, Content: c.fields["body"]}
	// as issue_service.NewIssue, with the issue stored on the reservation in the same transaction
	if err := db.WithTx(ctx, func(ctx context.Context) error {
		if err := issues_model.NewIssue(ctx, c.repo, issue, labelIDs, nil); err != nil {
			return err
		}
		return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, issue.ID)
	}); err != nil {
		return nil, err
	}
	mentions, err := issues_model.FindAndUpdateIssueMentions(ctx, issue, c.actor, issue.Content)
	if err != nil {
		return nil, err
	}
	notify_service.NewIssue(ctx, issue, mentions)
	if len(issue.Labels) > 0 {
		notify_service.IssueChangeLabels(ctx, c.actor, issue, issue.Labels, nil)
	}
	return openedResult(ctx, issue)
}

// branchCommit is the branch's commit in the code repo, "" when it has no such branch.
func branchCommit(ctx context.Context, gitRepo *git.Repository, branch string) (string, error) {
	sha, err := gitRepo.GetRefCommitID(ctx, git.BranchPrefix+branch)
	if git.IsErrNotExist(err) {
		return "", nil
	}
	return sha, err
}

func openPullTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypePullRequests) {
		return nil, refused("%s can't open pull requests in %s", c.actor.Name, c.repo.FullName())
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, refused("%s can't read the code of %s", c.actor.Name, c.repo.FullName())
	}
	title, err := c.title()
	if err != nil {
		return nil, err
	}
	cfg := c.repo.MustGetUnit(ctx, unit_model.TypePullRequests).PullRequestsConfig()
	head, base := c.fields["head"], util.IfZero(c.fields["base"], util.IfZero(cfg.DefaultTargetBranch, c.repo.DefaultBranch))
	if head == base {
		return nil, refused("head and base are both %s", head)
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, c.repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commits := map[string]string{}
	for _, b := range []string{head, base} {
		if commits[b], err = branchCommit(ctx, gitRepo, b); err != nil {
			return nil, err
		} else if commits[b] == "" {
			return nil, refused("%s has no branch %s", c.repo.FullName(), b)
		}
	}
	if pr, err := issues_model.GetUnmergedPullRequest(ctx, c.repo.ID, c.repo.ID, head, base, issues_model.PullRequestFlowGithub); err == nil {
		if err := pr.LoadIssue(ctx); err != nil {
			return nil, err
		}
		return nil, refused("pull request #%d is already open from %s into %s", pr.Issue.Index, head, base)
	} else if !issues_model.IsErrPullRequestNotExist(err) {
		return nil, err
	}
	mergeBase, err := git.MergeBase(ctx, c.repo, commits[base], commits[head])
	if err != nil && !errors.Is(err, util.ErrNotExist) {
		return nil, err
	}
	if mergeBase == commits[head] {
		return nil, refused("%s has nothing %s doesn't", head, base)
	}
	if c.fields["draft"] == "true" && len(setting.Repository.PullRequest.WorkInProgressPrefixes) > 0 {
		title = setting.Repository.PullRequest.WorkInProgressPrefixes[0] + " " + title
	}
	issue := &issues_model.Issue{RepoID: c.repo.ID, Repo: c.repo, Title: title, PosterID: c.actor.ID, Poster: c.actor, IsPull: true, Content: c.fields["body"]}
	pr := &issues_model.PullRequest{
		HeadRepoID: c.repo.ID, BaseRepoID: c.repo.ID, HeadBranch: head, BaseBranch: base, HeadRepo: c.repo, BaseRepo: c.repo,
		MergeBase: mergeBase, Type: issues_model.PullRequestGitea, AllowMaintainerEdit: cfg.DefaultAllowMaintainerEdit,
	}
	err = pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{
		Repo: c.repo, Issue: issue, PullRequest: pr,
		InTx: func(ctx context.Context) error { return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, issue.ID) },
	})
	switch {
	case errors.Is(err, user_model.ErrBlockedUser):
		return nil, refused("%s is blocked from opening pull requests in %s", c.actor.Name, c.repo.FullName())
	case errors.Is(err, issues_model.ErrMustCollaborator), repo_model.IsErrUserDoesNotHaveAccessToRepo(err):
		return nil, refused("%s can't open pull requests in %s", c.actor.Name, c.repo.FullName())
	case err != nil:
		return nil, err
	}
	return openedResult(ctx, issue)
}

func pushResult(branch, sha, previous string) map[string]any {
	return map[string]any{"branch": branch, "sha": sha, "previous_sha": previous}
}

func pushTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	if c.repo.IsMirror {
		return nil, refused("%s is a mirror", c.repo.FullName())
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	if !perm.CanWrite(unit_model.TypeCode) {
		return nil, refused("%s can't push to %s", c.actor.Name, c.repo.FullName())
	}
	branch, want := c.fields["branch"], strings.ToLower(c.fields["sha"])
	if !git.IsValidRefPattern(branch) {
		return nil, refused("%s isn't a valid branch name", branch)
	}
	if !commitIDRe.MatchString(want) {
		return nil, refused("sha must be a commit ID, not %s", want)
	}
	rule, err := git_model.GetFirstMatchProtectedBranchRule(ctx, c.repo.ID, branch)
	if err != nil {
		return nil, err
	}
	if rule != nil && !rule.CanUserPush(ctx, c.actor, perm) {
		return nil, refused("%s can't push to the protected branch %s", c.actor.Name, branch)
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, c.repo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	commit, err := gitRepo.GetCommit(ctx, want)
	if git.IsErrNotExist(err) {
		return nil, refused("%s has no commit %s", c.repo.FullName(), want)
	} else if err != nil {
		return nil, err
	}
	sha := commit.ID.String()
	old, err := branchCommit(ctx, gitRepo, branch)
	if err != nil {
		return nil, err
	}
	if c.res.Ref != "" && old != c.res.OldSHA { // a retry pushes only from where the first attempt started
		return nil, refused("%s moved since an earlier attempt, so the node can't tell whether it pushed; nothing was pushed again", branch)
	}
	if old == "" && c.fields["create"] != "true" {
		return nil, refused("%s has no branch %s; set create: true to make it", c.repo.FullName(), branch)
	}
	if old == sha {
		return pushResult(branch, sha, old), nil // already there: nothing to push
	}
	if old != "" {
		if force, err := commit.IsForcePush(ctx, gitRepo, old); err != nil {
			return nil, err
		} else if force {
			return nil, refused("%s isn't ahead of %s (at %s); push never forces", sha, branch, old)
		}
	}
	if err := anorak_model.SetNodeToolCallTarget(ctx, c.res.ID, c.runID, git.BranchPrefix+branch, old, sha); err != nil {
		return nil, err
	}
	if old == "" {
		err = repo_service.CreateNewBranchFromCommit(ctx, c.actor, c.repo, gitRepo, sha, branch)
	} else {
		err = repo_service.UpdateBranch(ctx, c.repo, gitRepo, c.actor, branch, sha, old, false)
	}
	var rejected *git.ErrPushRejected
	switch {
	case errors.As(err, &rejected):
		return nil, refused("%s can't push to %s: the push was rejected: %s", c.actor.Name, branch, util.IfZero(rejected.Message, "no reason given"))
	case errors.Is(err, util.ErrInvalidArgument), git.IsErrPushOutOfDate(err), git_model.IsErrBranchAlreadyExists(err):
		return nil, refused("%s moved while the node pushed; nothing was pushed", branch)
	case git_model.IsErrBranchNameConflict(err), release_service.IsErrTagAlreadyExists(err):
		return nil, refused("%s can't be made: %v", branch, err)
	case err != nil:
		return nil, err
	}
	return pushResult(branch, sha, old), nil
}

// pushReadBack answers an earlier attempt from the target it recorded before pushing: the branch at or past it means
// the push happened, still at the old commit means it didn't, and anything else can't be told, so nothing is pushed.
func pushReadBack(ctx context.Context, c *toolCall) (map[string]any, bool, error) {
	if c.res.Ref == "" {
		return nil, false, nil
	}
	branch := strings.TrimPrefix(c.res.Ref, git.BranchPrefix)
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, c.repo)
	if err != nil {
		return nil, false, err
	}
	defer closer.Close()
	now, err := branchCommit(ctx, gitRepo, branch)
	if err != nil {
		return nil, false, err
	}
	switch now {
	case c.res.SHA:
		return pushResult(branch, c.res.SHA, c.res.OldSHA), true, nil
	case c.res.OldSHA:
		return nil, false, nil
	case "":
	default:
		commit, err := gitRepo.GetCommit(ctx, now)
		if err != nil {
			return nil, false, err
		}
		if behind, err := commit.IsForcePush(ctx, gitRepo, c.res.SHA); err != nil {
			return nil, false, err
		} else if !behind {
			return pushResult(branch, c.res.SHA, c.res.OldSHA), true, nil
		}
	}
	return nil, false, refused("%s moved since an earlier attempt, so the node can't tell whether it pushed; nothing was pushed again", branch)
}
