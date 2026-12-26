// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"

	"xorm.io/builder"
)

// maxPullRoundsPerDay is how many review rounds a pull request starts in 24 hours.
const maxPullRoundsPerDay = 20

// withPullReviewLocked runs fn under the pull request's lock, which every write to its row holds; it is taken before
// the repo's agent lock, never inside it.
func withPullReviewLocked(ctx context.Context, pullID int64, fn func(context.Context) error) error {
	return globallock.LockAndDo(ctx, anorak_model.PullReviewLockKey(pullID), fn)
}

// pullReviewGate is the one place that decides whether a review of the pull request may run (docs/anorak/agents.md,
// "The gate"): PullReviewGo, or the state that stops it. row is the pull request's row as the caller holds it under the
// lock, nil while it has none. It reads, never writes.
func pullReviewGate(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, why anorak_model.PullReviewWhy) (anorak_model.PullReviewState, error) {
	if row == nil {
		row = &anorak_model.PullReview{}
	}
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return "", err
	}
	if !setting.AnorakAgents.PullReviews || !s.PullReviews || !AgentsEligible(ctx, repo) {
		return anorak_model.PullReviewOff, nil
	}
	if err := pr.LoadIssue(ctx); err != nil {
		return "", err
	}
	if pr.Issue.IsClosed {
		return anorak_model.PullReviewClosed, nil
	}
	if !s.ReviewDraftsOn && issues_model.HasWorkInProgressPrefix(pr.Issue.Title) {
		return anorak_model.PullReviewDraft, nil
	}
	if trusted, err := pullFromWriter(ctx, repo, pr); err != nil {
		return "", err
	} else if !trusted {
		if cleared, err := pullReviewCleared(ctx, row, pr); err != nil {
			return "", err
		} else if !cleared {
			return anorak_model.PullReviewWaiting, nil
		}
	}
	if why.Automatic() && pr.Issue.CreatedUnix < s.PullReviewsSince {
		return anorak_model.PullReviewNotReviewed, nil
	}
	// a reconcile that finds what no reviewer answered, after one answered, is a missed push or new base
	newCommits := why == anorak_model.PullReviewPushed || why == anorak_model.PullReviewRetargeted ||
		why == anorak_model.PullReviewReconcile && len(row.Reviewers) > 0 && !slices.ContainsFunc(row.Reviewers, func(r anorak_model.PullReviewer) bool {
			return r.Head == row.WantedHead && r.BaseSeq == row.Base.Seq
		})
	if newCommits && s.ReviewNewCommitsOff {
		return anorak_model.PullReviewNotReviewed, nil
	}
	runAs, err := user_model.GetUserByID(ctx, s.ReviewRunAs)
	if user_model.IsErrUserNotExist(err) {
		return anorak_model.PullReviewNoLogin, nil
	} else if err != nil {
		return "", err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, runAs)
	if err != nil {
		return "", err
	}
	if can, err := CanRunAgents(ctx, runAs, perm, repo); err != nil || !can {
		return anorak_model.PullReviewNoLogin, err
	}
	if can, err := pullReviewerCanRun(ctx, repo, s); err != nil || !can {
		return anorak_model.PullReviewNoLogin, err
	}
	host, err := hostFor(ctx, repo, runAs.ID)
	if err != nil {
		return "", err
	}
	if host == nil || !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPullReviews) {
		return anorak_model.PullReviewHostUpdate, nil
	}
	if why != anorak_model.PullReviewReply && row.RoundsSince(timeutil.TimeStamp(time.Now().Add(-24*time.Hour).Unix())) >= maxPullRoundsPerDay {
		return anorak_model.PullReviewLimited, nil
	}
	return anorak_model.PullReviewGo, nil
}

// pullFromWriter is whether the pull request's head is in the repository and its author can write code there; an AGit
// pull request by a reader is not.
func pullFromWriter(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest) (bool, error) {
	if pr.IsFromFork() {
		return false, nil
	}
	poster, err := user_model.GetUserByID(ctx, pr.Issue.PosterID)
	if user_model.IsErrUserNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, poster)
	return err == nil && perm.CanWrite(unit_model.TypeCode), err
}

// pullReviewCleared is whether a yes holds: someone gave one, and the pull request wasn't closed since, which Gitea's
// close comment tells however the close was seen.
func pullReviewCleared(ctx context.Context, row *anorak_model.PullReview, pr *issues_model.PullRequest) (bool, error) {
	if row.ClearedBy == 0 {
		return false, nil
	}
	closed, err := db.Exist[issues_model.Comment](ctx, builder.Eq{"issue_id": pr.IssueID, "type": issues_model.CommentTypeClose}.And(builder.Gt{"id": row.ClearedComment}))
	return !closed, err
}

// pullReviewerCanRun is whether a ticked reviewer can review here: still the person's, in their Reviewers list, on an
// engine that reviews pull requests, with a login on the repository's agent host.
func pullReviewerCanRun(ctx context.Context, repo *repo_model.Repository, s *anorak_model.AgentRepoSetting) (bool, error) {
	reviewers, err := pullReviewersOf(ctx, s)
	if err != nil {
		return false, err
	}
	lists, err := GetAgentLists(ctx, s.ReviewRunAs)
	if err != nil {
		return false, err
	}
	for _, p := range reviewers {
		if !agent.ReviewsPulls(p.Engine) || !slices.Contains(lists.Reviewers, p.ID) {
			continue
		}
		if login, err := reviewLogin(ctx, repo, s.ReviewRunAs, copyOf(p).AIModel); err != nil || login != "" {
			return login != "", err
		}
	}
	return false, nil
}

// PullStart is the pull request whose reviews a task holds and the reviewers it starts with, never a person's request.
type PullStart struct {
	Origin    agent.PullOrigin `json:"origin"`
	Reviewers []int64          `json:"reviewers"`
}

// pullTaskTitle names a pull request's task.
func pullTaskTitle(index int64) string {
	return fmt.Sprintf("Reviews of pull request #%d", index)
}

// pullTaskRefusal refuses a person's command on a pull request's task, which only the server drives.
func pullTaskRefusal(ctx context.Context, task *anorak_model.AgentTask) error {
	if pr, err := issues_model.GetPullRequestByID(ctx, task.PullID); err == nil {
		return agentErr(http.StatusConflict, "pull_review_task", "this task holds the reviews of pull request #%d", pr.Index)
	}
	return agentErr(http.StatusConflict, "pull_review_task", "this task holds the reviews of a pull request")
}

// serverTaskRefusal is pipelineTaskRefusal or pullTaskRefusal, as the task is.
func serverTaskRefusal(ctx context.Context, task *anorak_model.AgentTask) error {
	if task.NodeRunID != 0 {
		return pipelineTaskRefusal(task)
	}
	return pullTaskRefusal(ctx, task)
}

// pullReviewTask is the pull request's task as its reviews run now, under the pull request's lock: the row's while it
// is the person's, else the person's own of this pull request, reopened when closed, else a new one made through the
// create command; a task of an earlier person is closed as archived first, so a journal never mixes two people's logins.
// The row records it.
func pullReviewTask(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview) (*anorak_model.AgentTask, error) {
	s, err := anorak_model.GetAgentRepoSetting(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	runAs, err := user_model.GetUserByID(ctx, s.ReviewRunAs)
	if err != nil {
		return nil, err
	}
	row.RepoID, row.PullID = repo.ID, pr.ID
	cols := []string{"task_index", "run_as_id", "task_seq"}
	if row.TaskIndex != 0 {
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, row.TaskIndex)
		switch {
		case err != nil:
			return nil, err
		case !has: // deleted without the row learning of it
			forgetPullTask(row)
			cols = pullTaskCols
		case task.DriverID != runAs.ID && task.Status != agent.StatusDone:
			if err := writePullTask(ctx, repo, task.Index, agent.KindTaskClosed, agent.TaskClosed{Reason: agent.CloseArchived}); err != nil {
				return nil, err
			}
		}
	}
	var task *anorak_model.AgentTask
	mine := &anorak_model.AgentTask{}
	if has, err := db.GetEngine(ctx).Where(builder.Eq{"repo_id": repo.ID, "pull_id": pr.ID, "driver_id": runAs.ID}).Desc("`index`").Get(mine); err != nil {
		return nil, err
	} else if has {
		if mine.Status == agent.StatusDone {
			if err := writePullTask(ctx, repo, mine.Index, agent.KindTaskReopened, struct{}{}); err != nil {
				return nil, err
			}
		}
		task = mine
	} else {
		reviewers, err := pullReviewersOf(ctx, s) // the ticked ones still theirs
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(reviewers))
		for _, p := range reviewers {
			ids = append(ids, p.ID)
		}
		if task, err = createPullTask(ctx, repo, pr, row, runAs, ids); err != nil {
			return nil, err
		}
	}
	row.TaskIndex, row.RunAsID = task.Index, runAs.ID
	if err := anorak_model.SavePullReview(ctx, row, cols...); err != nil {
		return nil, err
	}
	return task, nil
}

// createPullTask makes the person's task of the pull request, once per key; a key whose task was deleted answers 404,
// so the row's count of deleted tasks goes up and the create runs once more under a new key.
func createPullTask(ctx context.Context, repo *repo_model.Repository, pr *issues_model.PullRequest, row *anorak_model.PullReview, runAs *user_model.User, reviewers []int64) (*anorak_model.AgentTask, error) {
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, runAs)
	if err != nil {
		return nil, err
	}
	for try := 0; ; try++ {
		res, err := RunAgentCommand(ctx, runAs, perm, repo, 0, AgentCommand{
			Op: OpCreate, IdempotencyKey: fmt.Sprintf("pull:%d:%d:%d", pr.ID, runAs.ID, row.TaskSeq),
			Title: pullTaskTitle(pr.Index), Text: pullTaskTitle(pr.Index), BaseBranch: pr.BaseBranch,
			Pull: &PullStart{Origin: agent.PullOrigin{ID: pr.ID, Index: pr.Index}, Reviewers: reviewers},
		})
		if errors.Is(err, errAgentsNotFound) && try == 0 {
			row.TaskSeq++
			continue
		} else if err != nil {
			return nil, err
		}
		task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, res.Index)
		if err == nil && !has {
			err = errAgentsNotFound
		}
		return task, err
	}
}

// writePullTask appends one event of the server's to the pull request's task.
func writePullTask(ctx context.Context, repo *repo_model.Repository, index int64, kind agent.Kind, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = appendAgentTask(ctx, repo, index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		if kind == agent.KindTaskClosed && task.Status == agent.StatusDone || kind == agent.KindTaskReopened && task.Status != agent.StatusDone {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}}}, nil
	})
	return err
}

// pullTaskCols are the columns forgetPullTask changes.
var pullTaskCols = []string{"task_seq", "task_index", "run_as_id", "auto_seq", "request", "reviewers", "answers_due"}

// forgetPullTask is the row after its task was deleted: nothing starts again by itself, and the next task is a new one.
// The rounds counted for the limit, the yes and what was posted stay.
func forgetPullTask(row *anorak_model.PullReview) {
	row.TaskSeq++
	row.TaskIndex, row.RunAsID, row.AutoSeq = 0, 0, 0
	row.Request, row.Reviewers, row.AnswersDue = nil, nil, false
}

// pullTaskDeleted tells the pull request's row its task was deleted, unless the row moved to another task meanwhile.
func pullTaskDeleted(ctx context.Context, task *anorak_model.AgentTask) error {
	return withPullReviewLocked(ctx, task.PullID, func(ctx context.Context) error {
		row, has, err := anorak_model.GetPullReview(ctx, task.PullID)
		if err != nil || !has || row.RepoID != task.RepoID || row.TaskIndex != task.Index {
			return err
		}
		forgetPullTask(row)
		if err := anorak_model.DeletePullConversations(ctx, task.PullID); err != nil { // their markers name no task now
			return err
		}
		return anorak_model.SavePullReview(ctx, row, pullTaskCols...)
	})
}

// deletePullReview removes a deleted pull request's row and conversations.
func deletePullReview(ctx context.Context, pullID int64) {
	if err := withPullReviewLocked(ctx, pullID, func(ctx context.Context) error {
		if err := anorak_model.DeletePullConversations(ctx, pullID); err != nil {
			return err
		}
		return anorak_model.DeletePullReview(ctx, pullID)
	}); err != nil {
		log.Error("%s deleting the reviews of pull request %d: %v", logPrefix, pullID, err)
	}
}
