// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"
	issue_service "gitea.dev/services/issue"
	notify_service "gitea.dev/services/notify"
	pull_service "gitea.dev/services/pull"
)

// The Anorak tool set's server side: each tool acts on the run's
// code repo only, as one person, with the check the web and the API make for the same action, made right before it.

// ToolRefusedError is a tool call the person may not make, or that can't be made as given: it fails the node.
type ToolRefusedError struct{ Message string }

func (e *ToolRefusedError) Error() string { return e.Message }

func refused(format string, args ...any) error {
	return &ToolRefusedError{Message: fmt.Sprintf(format, args...)}
}

// maxDiffBytes keeps read_diff's output well under the built-in runner's 1 MiB output limit.
const maxDiffBytes = 256 * 1024

// toolCall is one call of a tool, with its fields as the node's with: evaluated them.
type toolCall struct {
	spec   pipeline.ToolSpec
	actor  *user_model.User
	repo   *repo_model.Repository
	runPR  int64 // the run's pull request, 0 when it has none
	fields map[string]string
	res    *anorak_model.NodeToolCall // the write's reservation
	runID  int64                      // the Anorak run, 0 when the Actions run isn't one's
	run    *actions_model.ActionRun   // the Actions run the node is part of
	mcp    *mcpCall                   // an agent node's MCP tool, which the server answers
}

type sharedTool struct {
	call func(ctx context.Context, c *toolCall) (map[string]any, error)
	// readBack finds what an earlier attempt of the call wrote, for a write whose result wasn't stored: ok false when it
	// wrote nothing, so the call runs again.
	readBack func(ctx context.Context, c *toolCall) (out map[string]any, ok bool, err error)
}

var sharedTools = map[string]sharedTool{
	"read_issue":              {call: readIssueTool},
	"read_pull_request":       {call: readPullRequestTool},
	"read_diff":               {call: readDiffTool},
	"read_pipeline_run":       {call: readPipelineRunTool},
	"comment_on_issue":        {call: commentTool, readBack: commentReadBack},
	"comment_on_pull_request": {call: commentTool, readBack: commentReadBack},
	"merge_pull_request":      {call: mergeTool, readBack: mergeReadBack},
}

// runPullRequest is the pull request a run is for, 0 when it isn't for one.
func runPullRequest(run *actions_model.ActionRun) int64 {
	if p, err := run.GetPullRequestEventPayload(); err == nil {
		if p.Index > 0 {
			return p.Index
		}
		if p.PullRequest != nil {
			return p.PullRequest.Index
		}
	}
	if n, ok := strings.CutPrefix(run.Ref, git.PullPrefix); ok {
		if v, err := strconv.ParseInt(strings.TrimSuffix(n, "/head"), 10, 64); err == nil {
			return v
		}
	}
	return 0
}

// readToolFields checks the evaluated with: against the tool's fields: unknown ones, required ones left empty, and
// values of the wrong type. A field left empty takes its default.
func readToolFields(spec pipeline.ToolSpec, with map[string]string) (map[string]string, error) {
	fields := map[string]string{}
	for k, v := range with {
		if k == "tool" || k == "runs-as" || k == "when-no-starter" {
			continue
		}
		f, ok := spec.Field(k)
		if !ok {
			return nil, fmt.Errorf("%s isn't a field of %s", k, spec.Name)
		}
		trimmed := strings.TrimSpace(v)
		if trimmed == "" {
			continue
		}
		if f.Type != pipeline.InputText { // text keeps its indentation and newlines
			v = trimmed
		}
		if msg := pipeline.CheckToolField(f, v); msg != "" {
			return nil, fmt.Errorf("%s %s", k, msg)
		}
		if f.Type == pipeline.InputNumber {
			if n, err := strconv.ParseInt(v, 10, 64); err != nil || n < 1 {
				return nil, fmt.Errorf("%s must be a whole number from 1", k)
			}
		}
		fields[k] = v
	}
	for _, f := range spec.Fields {
		if f.Required && fields[f.Name] == "" {
			return nil, fmt.Errorf("%s is empty, and %s needs it", f.Name, spec.Name)
		}
	}
	return fields, nil
}

func (c *toolCall) perm(ctx context.Context) (access_model.Permission, error) {
	return access_model.GetIndividualUserRepoPermission(ctx, c.repo, c.actor)
}

// number is the issue or pull request the call names; a pull request's defaults to the run's.
func (c *toolCall) number(pull bool) (int64, error) {
	if s := c.fields["number"]; s != "" {
		return strconv.ParseInt(s, 10, 64)
	}
	if pull && c.runPR > 0 {
		return c.runPR, nil
	}
	return 0, refused("give number: this run isn't for a pull request")
}

func what(pull bool) string {
	if pull {
		return "pull request"
	}
	return "issue"
}

// issue is the call's issue or pull request in the code repo, which the person may read.
func (c *toolCall) issue(ctx context.Context, perm access_model.Permission, pull bool) (*issues_model.Issue, error) {
	n, err := c.number(pull)
	if err != nil {
		return nil, err
	}
	issue, err := issues_model.GetIssueByIndex(ctx, c.repo.ID, n)
	switch {
	case issues_model.IsErrIssueNotExist(err):
		return nil, refused("%s has no %s #%d", c.repo.FullName(), what(pull), n)
	case err != nil:
		return nil, err
	case !perm.CanReadIssuesOrPulls(issue.IsPull):
		return nil, refused("%s can't read %ss in %s", c.actor.Name, what(issue.IsPull), c.repo.FullName())
	case issue.IsPull != pull:
		return nil, refused("#%d in %s is a %s, not a %s", n, c.repo.FullName(), what(issue.IsPull), what(pull))
	}
	issue.Repo = c.repo
	return issue, nil
}

// writable refuses a write to an archived repo, which the API refuses too.
func (c *toolCall) writable() error {
	if c.repo.IsArchived {
		return refused("%s is archived", c.repo.FullName())
	}
	return nil
}

func labelNames(ctx context.Context, issue *issues_model.Issue) ([]string, error) {
	if err := issue.LoadLabels(ctx); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(issue.Labels))
	for _, l := range issue.Labels {
		names = append(names, l.Name)
	}
	return names, nil
}

func issueState(issue *issues_model.Issue) string {
	if issue.IsClosed {
		return "closed"
	}
	return "open"
}

func readIssueTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	issue, err := c.issue(ctx, perm, false)
	if err != nil {
		return nil, err
	}
	if err := issue.LoadPoster(ctx); err != nil {
		return nil, err
	}
	labels, err := labelNames(ctx, issue)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"number": issue.Index, "title": issue.Title, "body": issue.Content, "state": issueState(issue),
		"author": issue.Poster.Name, "labels": labels, "url": issue.HTMLURL(ctx),
	}, nil
}

// pull is the call's pull request with its repos loaded.
func (c *toolCall) pull(ctx context.Context, perm access_model.Permission) (*issues_model.PullRequest, error) {
	issue, err := c.issue(ctx, perm, true)
	if err != nil {
		return nil, err
	}
	if err := issue.LoadPullRequest(ctx); err != nil {
		return nil, err
	}
	pr := issue.PullRequest
	pr.Issue = issue
	if err := pr.LoadBaseRepo(ctx); err != nil {
		return nil, err
	}
	return pr, nil
}

func headSHA(ctx context.Context, pr *issues_model.PullRequest) (string, error) {
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, pr.BaseRepo)
	if err != nil {
		return "", err
	}
	defer closer.Close()
	return gitRepo.GetRefCommitID(ctx, pr.GetGitHeadRefName())
}

func readPullRequestTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	pr, err := c.pull(ctx, perm)
	if err != nil {
		return nil, err
	}
	issue := pr.Issue
	if err := issue.LoadPoster(ctx); err != nil {
		return nil, err
	}
	labels, err := labelNames(ctx, issue)
	if err != nil {
		return nil, err
	}
	sha, err := headSHA(ctx, pr)
	if err != nil {
		return nil, err
	}
	state := issueState(issue)
	if pr.HasMerged {
		state = "merged"
	}
	return map[string]any{
		"number": issue.Index, "title": issue.Title, "body": issue.Content, "state": state, "author": issue.Poster.Name,
		"head": pr.HeadBranch, "base": pr.BaseBranch, "head_sha": sha, "draft": pr.IsWorkInProgress(ctx), "merged": pr.HasMerged,
		"mergeable": !pr.HasMerged && pr.Mergeable(ctx), "labels": labels, "url": issue.HTMLURL(ctx),
	}, nil
}

// limitedBuffer keeps the first max bytes written and notes whether more came.
type limitedBuffer struct {
	bytes.Buffer
	max  int
	more bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); len(p) > room {
		b.more = true
		b.Buffer.Write(p[:max(room, 0)])
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

// cutText cuts s at a rune boundary.
func cutText(s []byte) string {
	for len(s) > 0 && !utf8.Valid(s) {
		r, size := utf8.DecodeLastRune(s)
		if r != utf8.RuneError || size != 1 {
			break
		}
		s = s[:len(s)-1]
	}
	return strings.ToValidUTF8(string(s), "")
}

func readDiffTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, refused("%s can't read the code of %s", c.actor.Name, c.repo.FullName())
	}
	pr, err := c.pull(ctx, perm)
	if err != nil {
		return nil, err
	}
	base := pr.MergeBase
	if b := c.fields["base"]; b != "" {
		if base, err = c.pullCommit(ctx, pr, b); err != nil {
			return nil, err
		}
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, pr.BaseRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	buf := &limitedBuffer{max: maxDiffBytes}
	if err := gitRepo.GetDiff(ctx, base+"..."+pr.GetGitHeadRefName(), buf); err != nil {
		return nil, err
	}
	files, err := gitRepo.GetFilesChangedBetween(ctx, base, pr.GetGitHeadRefName())
	if err != nil {
		return nil, err
	}
	return map[string]any{"diff": cutText(buf.Bytes()), "files": files, "truncated": buf.more}, nil
}

// pullCommit is the commit sha names when it is one of the pull request's: from its merge base to its head.
func (c *toolCall) pullCommit(ctx context.Context, pr *issues_model.PullRequest, sha string) (string, error) {
	outside := refused("base must be a commit of pull request #%d, from its merge base to its head", pr.Index)
	if !commitIDRe.MatchString(sha) {
		return "", outside
	}
	commit, err := revParseCommit(ctx, c.repo, sha)
	if err != nil || commit == "" || !isAncestor(ctx, c.repo, pr.MergeBase, commit) || !isAncestor(ctx, c.repo, commit, pr.GetGitHeadRefName()) {
		return "", outside // an ambiguous short SHA too: the caller's to fix
	}
	return commit, nil
}

func readPipelineRunTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	id, _ := strconv.ParseInt(c.fields["run_id"], 10, 64)
	run, err := APIPipelineRun(ctx, c.repo, c.actor, perm, id)
	if ae, ok := errors.AsType[*AgentError](err); ok {
		return nil, refused("%s", ae.Msg)
	} else if err != nil {
		return nil, err
	}
	return structFields(run, c.spec.Outputs)
}

// structFields are v's JSON fields that names lists, missing ones left out.
func structFields(v any, names []string) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var all map[string]any
	if err := json.Unmarshal(b, &all); err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, n := range names {
		if v, ok := all[n]; ok {
			out[n] = v
		}
	}
	return out, nil
}

func commentTool(ctx context.Context, c *toolCall) (map[string]any, error) {
	if err := c.writable(); err != nil {
		return nil, err
	}
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, err
	}
	pull := c.spec.Name == "comment_on_pull_request"
	issue, err := c.issue(ctx, perm, pull)
	if err != nil {
		return nil, err
	}
	if issue_service.IsLockedForDoer(issue, perm) {
		return nil, refused("%s #%d is locked, and %s can't write to it", what(pull), issue.Index, c.actor.Name)
	}
	comment, err := postNodeComment(ctx, c, issue)
	if errors.Is(err, user_model.ErrBlockedUser) {
		return nil, refused("%s is blocked from commenting on %s #%d", c.actor.Name, what(pull), issue.Index)
	} else if err != nil {
		return nil, err
	}
	return map[string]any{"id": comment.ID, "url": comment.HTMLURL(ctx)}, nil
}

// postNodeComment posts the comment as issue_service.CreateIssueComment does, but stores it on the call's reservation
// in the same transaction, so a later attempt finds exactly this comment and nothing else.
func postNodeComment(ctx context.Context, c *toolCall, issue *issues_model.Issue) (*issues_model.Comment, error) {
	if user_model.IsUserBlockedBy(ctx, c.actor, issue.PosterID, c.repo.OwnerID) && !access_model.IsUserRepoAdmin(ctx, c.repo, c.actor) {
		return nil, user_model.ErrBlockedUser
	}
	var comment *issues_model.Comment
	var mentions []*user_model.User
	err := db.WithTx(ctx, func(ctx context.Context) (err error) {
		comment, err = issues_model.CreateComment(ctx, &issues_model.CreateCommentOptions{Type: issues_model.CommentTypeComment, Doer: c.actor, Repo: c.repo, Issue: issue, Content: c.fields["body"]})
		if err != nil {
			return err
		}
		if mentions, err = issues_model.FindAndUpdateIssueMentions(ctx, issue, c.actor, comment.Content); err != nil {
			return err
		}
		return anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, comment.ID)
	})
	if err != nil {
		return nil, err
	}
	if issue, err = issues_model.GetIssueByID(ctx, issue.ID); err != nil { // with the new comment count
		return nil, err
	}
	notify_service.CreateIssueComment(ctx, c.actor, c.repo, issue, comment, mentions)
	return comment, nil
}

// commentReadBack answers an earlier attempt that posted its comment: the reservation holds it.
func commentReadBack(ctx context.Context, c *toolCall) (map[string]any, bool, error) {
	if c.res.WrittenID == 0 {
		return nil, false, nil
	}
	comment, err := issues_model.GetCommentByID(ctx, c.res.WrittenID)
	if issues_model.IsErrCommentNotExist(err) {
		return nil, false, refused("the comment an earlier attempt posted was deleted")
	} else if err != nil {
		return nil, false, err
	}
	return map[string]any{"id": comment.ID, "url": comment.HTMLURL(ctx)}, true, nil
}

var mergeRefusals = []struct {
	err error
	msg string
}{
	{pull_service.ErrIsClosed, "it's closed"},
	{pull_service.ErrNoPermissionToMerge, "%s may not merge it"},
	{pull_service.ErrIsWorkInProgress, "it's a work in progress"},
	{pull_service.ErrNotMergeableState, "it can't be merged now (conflicts, or its check isn't done)"},
	{pull_service.ErrIsChecking, "Gitea is still checking it"},
	{pull_service.ErrHeadCommitsNotAllVerified, "its head commits aren't all signed and verified, as its branch protection asks"},
}

// mergeCheckReason is why who can't merge a pull request, as CheckPullMergeable said, false for another error.
func mergeCheckReason(err error, who string) (string, bool) {
	if errors.Is(err, pull_service.ErrNotReadyToMerge) {
		return err.Error(), true
	}
	for _, r := range mergeRefusals {
		if errors.Is(err, r.err) {
			if strings.Contains(r.msg, "%s") {
				return fmt.Sprintf(r.msg, who), true
			}
			return r.msg, true
		}
	}
	return "", false
}

func mergedResult(pr *issues_model.PullRequest) map[string]any {
	return map[string]any{"merged": true, "sha": pr.MergedCommitID}
}

func mergeTool(ctx context.Context, c *toolCall) (map[string]any, error) {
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
	if pr.HasMerged {
		return mergedResult(pr), nil // a repeat changes nothing
	}
	cfg := c.repo.MustGetUnit(ctx, unit_model.TypePullRequests).PullRequestsConfig()
	style := repo_model.MergeStyle(c.fields["style"])
	if style == "" {
		style = cfg.DefaultMergeStyle
	}
	if !cfg.IsMergeStyleAllowed(style) {
		return nil, refused("%s doesn't allow the merge style %s", c.repo.FullName(), style)
	}
	head, err := headSHA(ctx, pr)
	if err != nil {
		return nil, err
	}
	n := pr.Issue.Index
	if err := pull_service.CheckPullMergeable(ctx, c.actor, &perm, pr, pull_service.MergeCheckTypeGeneral, style, false); err != nil {
		if why, ok := mergeCheckReason(err, c.actor.Name); ok {
			return nil, refused("%s can't merge pull request #%d: %s", c.actor.Name, n, why)
		}
		return nil, err
	}
	gitRepo, closer, err := git.RepositoryFromContextOrOpen(ctx, pr.BaseRepo)
	if err != nil {
		return nil, err
	}
	defer closer.Close()
	message := strings.TrimSpace(c.fields["message"])
	if message == "" {
		if message, _, err = pull_service.GetDefaultMergeMessage(ctx, gitRepo, pr, style); err != nil {
			return nil, err
		}
	}
	base, err := branchCommit(ctx, gitRepo, pr.BaseBranch)
	if err != nil {
		return nil, err
	}
	// the merge's push is traced to this run by the base's move from this commit; the commit it makes comes after
	if err := anorak_model.SetNodeToolCallTarget(ctx, c.res.ID, c.runID, git.BranchPrefix+pr.BaseBranch, base, ""); err != nil {
		return nil, err
	}
	if err := anorak_model.SetNodeToolCallWritten(ctx, c.res.ID, pr.IssueID); err != nil { // its closed event is traced by the pull request
		return nil, err
	}
	if err := pull_service.Merge(ctx, pr.ID, c.actor, style, head, message, false); err != nil {
		var rejected *git.ErrPushRejected
		switch {
		case pull_service.IsErrSHADoesNotMatch(err):
			return nil, refused("pull request #%d got new commits after the node checked it; nothing was merged", n)
		case errors.As(err, &rejected):
			return nil, refused("%s can't merge pull request #%d: the push was rejected: %s", c.actor.Name, n, util.IfZero(rejected.Message, "no reason given"))
		case pull_service.IsErrMergeConflicts(err), pull_service.IsErrRebaseConflicts(err), pull_service.IsErrMergeUnrelatedHistories(err), git.IsErrPushOutOfDate(err):
			return nil, refused("pull request #%d can't be merged: %v", n, err)
		}
		return nil, err
	}
	merged, err := issues_model.GetPullRequestByID(ctx, pr.ID)
	if err != nil {
		return nil, err
	}
	if err := anorak_model.SetNodeToolCallSHA(ctx, c.res.ID, merged.MergedCommitID); err != nil {
		return nil, err
	}
	return mergedResult(merged), nil
}

// mergeReadBack answers an attempt that merged: the pull request is merged.
func mergeReadBack(ctx context.Context, c *toolCall) (map[string]any, bool, error) {
	perm, err := c.perm(ctx)
	if err != nil {
		return nil, false, err
	}
	pr, err := c.pull(ctx, perm)
	if err != nil || !pr.HasMerged {
		return nil, false, err
	}
	if c.res.Ref != "" && c.res.SHA == "" {
		if err := anorak_model.SetNodeToolCallSHA(ctx, c.res.ID, pr.MergedCommitID); err != nil {
			return nil, false, err
		}
	}
	return mergedResult(pr), true, nil
}

// toolOutputs turns a tool's result into Actions outputs, which are strings: text as is, the rest as JSON.
func toolOutputs(spec pipeline.ToolSpec, result map[string]any) (map[string]string, error) {
	out := make(map[string]string, len(result))
	for k, v := range result {
		if !slices.Contains(spec.Outputs, k) {
			continue
		}
		if s, ok := v.(string); ok {
			out[k] = s
			continue
		}
		b, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[k] = string(b)
	}
	return out, nil
}

// toolTarget names what a call acts on, for the node's log.
func toolTarget(c *toolCall) string {
	f, ok := c.spec.Field("number")
	if !ok {
		return ""
	}
	if n, err := c.number(!f.Required); err == nil {
		return fmt.Sprintf(" #%d", n)
	}
	return ""
}
