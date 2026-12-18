// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"
	pull_service "gitea.dev/services/pull"
)

// maxPullTitle is the most runes of a task's title its pull request's title takes, as the issue title column holds.
const maxPullTitle = 255

// OpenTaskPull opens the task's pull request from its branch to its base as the doer, its driver, and records it on
// the task, or records the one that stands already rather than opening a second. A retry under the same Idempotency-Key
// replays the first answer and opens nothing. Opening happens outside the repo's agent lock, which the new pull request's
// notifications take, under a lock of the task's own.
func OpenTaskPull(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64, idempotencyKey string) (*AgentCommandResult, error) {
	if !CanReadAgents(ctx, perm) {
		return nil, errAgentsNotFound
	}
	if idempotencyKey == "" {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "an Idempotency-Key is required")
	}
	cmd := AgentCommand{Op: OpOpenPR, Open: true, IdempotencyKey: idempotencyKey}
	var result *AgentCommandResult
	reasons := map[int64]string{} // why a repo, home's ID included, got no pull request in this call
	var homeRefusal *AgentError
	err := globallock.LockAndDo(ctx, fmt.Sprintf("anorak_task_pull_%d_%d", repo.ID, index), func(ctx context.Context) error {
		replay, err := commandReceipted(ctx, doer, repo, index, cmd)
		if err != nil {
			return err
		}
		rows, err := currentTaskRepos(ctx, repo, index)
		if err != nil {
			return err
		}
		if !replay && len(rows) == 0 {
			if err := ensureTaskPull(ctx, doer, perm, repo, index); err != nil {
				return err
			}
		} else if !replay {
			if homeRefusal, err = openPullsAcross(ctx, doer, perm, repo, index, reasons); err != nil {
				return err
			}
		}
		result, err = RunAgentCommand(ctx, doer, perm, repo, index, cmd)
		if err != nil && len(rows) > 0 {
			if homeRefusal != nil && errors.Is(err, errNoPullToRecord) {
				err = homeRefusal // nothing anywhere: why home has none, with every repo's reason
			}
			return withRepoReasons(ctx, doer, repo, index, err, reasons)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if result.PRIndex == 0 {
		result.Reason = reasons[repo.ID]
	}
	result.Repos, err = taskRepoPulls(ctx, doer, repo, index, reasons)
	return result, err
}

// ensureTaskPull opens the task's pull request unless one stands, after the checks recording it makes.
func ensureTaskPull(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, index int64) error {
	task, err := GetAgentTask(ctx, repo, index)
	if err != nil {
		return err
	}
	if _, _, ok := upstreamOf(repo); ok {
		return errPullUpstream
	}
	if err := openPullChecks(ctx, doer, perm, repo, task); err != nil {
		return err
	}
	return ensureHomePull(ctx, doer, repo, task)
}

var errPullUpstream = agentErr(http.StatusConflict, "upstream", "this repository's pull requests open upstream: send the work there")

// openPullChecks are the task's own reasons not to open or record a pull request, whatever repo it would be in.
func openPullChecks(ctx context.Context, doer *user_model.User, perm access_model.Permission, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if openPullForbidden(task, doer, perm) != "" {
		return agentErr(http.StatusForbidden, "forbidden", "only the task's driver, with write access to the code, opens its pull request")
	}
	if ok, err := CanRunAgents(ctx, doer, perm, repo); err != nil {
		return err
	} else if !ok {
		return agentErr(http.StatusForbidden, "forbidden", "agents can't run in this repository")
	}
	if openPullNotReady(task) != "" {
		return agentErr(http.StatusConflict, "not_ready", "a pull request needs a checkpoint in the build phase")
	}
	return nil
}

// ensureHomePull opens the pull request in the task's own repo unless one stands.
func ensureHomePull(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, task *anorak_model.AgentTask) error {
	if _, _, ok := upstreamOf(repo); ok {
		return errPullUpstream
	}
	pr, has, err := taskPull(ctx, repo, task)
	if err != nil {
		return err
	}
	if has {
		if r, err := resolveTaskRange(ctx, repo, task, pr, true); err != nil || pullHolds(pr, r) {
			return err
		}
	}
	block, err := TaskPullBlock(ctx, task, repo, false)
	if err != nil {
		return err
	}
	body, _ := rewritePullBlock("Opened from Anorak task "+taskLink(repo, task.Index), block)
	return newTaskPull(ctx, doer, repo, task.Branch, task.BaseBranch, pullTitle(task.Title, task.Branch), body)
}

// pullTitle is a pull request's title from a task's, or the branch without one, cut to what the column holds.
func pullTitle(title, branch string) string {
	title = cmp.Or(title, branch)
	if runes := []rune(title); len(runes) > maxPullTitle {
		title = string(runes[:maxPullTitle])
	}
	return title
}

func taskLink(repo *repo_model.Repository, index int64) string {
	return repo.HTMLURL() + fmt.Sprintf("/agents/%d", index)
}

// newTaskPull opens a pull request from a task's branch to its base, unless an open one from the branch to the base
// appeared meanwhile, as an agent's own tea opens one.
func newTaskPull(ctx context.Context, doer *user_model.User, repo *repo_model.Repository, branch, base, title, body string) error {
	head, err := revParseCommit(ctx, repo, git.BranchPrefix+branch)
	if err != nil || head == "" {
		return cmp.Or[error](err, agentErr(http.StatusConflict, "no_branch", "the task's branch is gone"))
	}
	baseSHA, err := revParseCommit(ctx, repo, git.BranchPrefix+base)
	if err != nil || baseSHA == "" {
		return cmp.Or[error](err, agentErr(http.StatusConflict, "no_base", "the base branch does not exist"))
	}
	gitCtx, cancel := context.WithTimeout(ctx, gitContextTimeout)
	stdout, _, err := gitcmd.NewCommand("merge-base").AddDynamicArguments(baseSHA, head).WithRepo(repo).RunStdString(gitCtx)
	cancel()
	if gitcmd.IsErrorExitCode(err, 1) {
		return agentErr(http.StatusConflict, "unknown", "the task's branch shares no history with its base")
	} else if err != nil {
		return err
	}
	mergeBase := strings.TrimSpace(stdout)
	if mergeBase == head {
		return agentErr(http.StatusConflict, "nothing_ahead", "the task's branch has nothing its base hasn't")
	}
	if _, err := issues_model.GetUnmergedPullRequest(ctx, repo.ID, repo.ID, branch, base, issues_model.PullRequestFlowGithub); err == nil {
		return nil // the record that follows takes it
	} else if !issues_model.IsErrPullRequestNotExist(err) {
		return err
	}
	_, err = openPull(ctx, doer, repo, repo, branch, base, mergeBase, title, body)
	if errors.Is(err, user_model.ErrBlockedUser) || errors.Is(err, issues_model.ErrMustCollaborator) {
		return agentErr(http.StatusForbidden, "forbidden", "the repository doesn't take a pull request from the driver")
	}
	return err
}

// openPull opens a pull request in repo from headRepo's branch head to repo's base, whose merge base the caller found.
func openPull(ctx context.Context, doer *user_model.User, headRepo, repo *repo_model.Repository, head, base, mergeBase, title, content string) (*issues_model.PullRequest, error) {
	pulls, err := repo.GetUnit(ctx, unit_model.TypePullRequests)
	if err != nil {
		return nil, err
	}
	pr := &issues_model.PullRequest{
		HeadRepoID: headRepo.ID, BaseRepoID: repo.ID, HeadBranch: head, BaseBranch: base, HeadRepo: headRepo, BaseRepo: repo,
		MergeBase: mergeBase, Type: issues_model.PullRequestGitea, AllowMaintainerEdit: pulls.PullRequestsConfig().DefaultAllowMaintainerEdit,
	}
	issue := &issues_model.Issue{RepoID: repo.ID, Title: title, PosterID: doer.ID, Poster: doer, IsPull: true, Content: content}
	if err := pull_service.NewPullRequest(ctx, &pull_service.NewPullRequestOptions{Repo: repo, Issue: issue, PullRequest: pr}); err != nil {
		return nil, err
	}
	return pr, nil
}
