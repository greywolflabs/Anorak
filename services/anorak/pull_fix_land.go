// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"sync/atomic"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	issues_model "gitea.dev/models/issues"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/graceful"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/queue"
	"gitea.dev/modules/setting"
)

// landAfterPush runs between a fix's push and its pull.fix_landed, for tests: an error stops there, as a crash would.
var landAfterPush func(context.Context) error

// MockLanding makes before run between a landing's record and its push, and after between a fix's push and its
// pull.fix_landed, until the returned func restores none.
func MockLanding(before, after func(context.Context) error) func() {
	landBeforePush, landAfterPush = before, after
	return func() { landBeforePush, landAfterPush = nil, nil }
}

var pullFixesPaused atomic.Bool

// PausePullFixes makes neither writes nor the pass land fixes, for tests that land them by hand, until the returned
// func restores it.
func PausePullFixes() func() {
	pullFixesPaused.Store(true)
	return func() { pullFixesPaused.Store(false) }
}

// fixesOn reports whether Fix with an agent is switched on.
func fixesOn() bool { return setting.AnorakAgents.PullReviews && setting.AnorakAgents.PullReviewFixes }

// LandPullFix lands a fix task's work once its own loop has ended (docs/anorak/agents.md, "Fix with an agent",
// Landing): under the suggestion's lock, only while the suggestion's fix is this task's and working. A commit recorded
// as landing that the head already holds landed, also after a push on top; otherwise the pull request and the person
// are checked again and the task branch lands only as a fast-forward of the head it began from. Running it twice does
// nothing more. Lock order: the suggestion's lock, then a journal write or the pull request's lock, never the reverse;
// the push holds only the suggestion's lock, which no hook takes.
func LandPullFix(ctx context.Context, repo *repo_model.Repository, index int64) error {
	if !fixesOn() {
		return nil
	}
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil || !has || task.FixCommentID == 0 {
		return err
	}
	s, has, err := anorak_model.GetPullSuggestionByComment(ctx, task.FixCommentID)
	if err != nil || !has || s.FixTaskIndex != index || s.FixState != anorak_model.FixWorking {
		return err
	}
	release, err := globallock.Lock(ctx, anorak_model.PullSuggestionLockKey(s.ID)) // the queue and the pass wait their turn
	if err != nil {
		return err
	}
	defer release()
	if task, err = catchUpTaskOf(ctx, repo, index); err != nil || task == nil {
		return err
	}
	if s, has, err = anorak_model.GetPullSuggestionByComment(ctx, task.FixCommentID); err != nil || !has || s.FixTaskIndex != index || s.FixState != anorak_model.FixWorking {
		return err
	}
	pr, err := issues_model.GetPullRequestByID(ctx, s.PullID)
	if issues_model.IsErrPullRequestNotExist(err) {
		return holdFix(ctx, repo, task, s, agent.FixClosed, "")
	} else if err != nil {
		return err
	}
	pr.BaseRepo, pr.HeadRepo = repo, repo // a fix is made only on a pull request from this repository
	if err := pr.LoadIssue(ctx); err != nil {
		return err
	}
	if s.LandingSHA != "" { // pushed before a crash, perhaps with commits on top since: landed, whatever the task did next
		head, err := revParseCommit(ctx, repo, git.BranchPrefix+pr.HeadBranch)
		if err != nil {
			return err
		}
		if head != "" {
			if in, err := isAncestorCommit(ctx, repo, s.LandingSHA, head); err != nil {
				return err
			} else if in {
				return writePullTask(ctx, repo, index, agent.KindPullFixLanded, agent.PullFixLanded{CommentID: s.CommentID, SHA: s.LandingSHA})
			}
		}
	}
	switch task.Status {
	case agent.StatusFailed:
		return holdFix(ctx, repo, task, s, agent.FixTurnFailed, "")
	case agent.StatusIdle:
	case agent.StatusStopped, agent.StatusDone: // the projection leaves a fix whose landing was recorded to landing
		return anorak_model.ProjectPullFix(ctx, repo.ID, s.CommentID, index, &anorak_model.PullSuggestion{FixState: anorak_model.FixStopped}, "fix_state")
	default: // still running its loop
		return nil
	}
	if pr.Issue.IsClosed || pr.HasMerged {
		return holdFix(ctx, repo, task, s, agent.FixClosed, "")
	}
	driver, err := user_model.GetUserByID(ctx, task.DriverID)
	if user_model.IsErrUserNotExist(err) {
		return holdFix(ctx, repo, task, s, agent.FixNoPush, "")
	} else if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, driver)
	if err != nil {
		return err
	}
	if may, err := mayFix(ctx, driver, perm, repo, pr); err != nil {
		return err
	} else if !may {
		return holdFix(ctx, repo, task, s, agent.FixNoPush, "")
	}
	landing, err := LandTaskBranch(ctx, driver, repo, task.Branch, task.BranchSHA, pr.HeadBranch, func(ctx context.Context, sha string) error {
		return recordFixLanding(ctx, repo, task, agent.PullFixLanding{CommentID: s.CommentID, SHA: sha, From: task.BranchSHA})
	})
	if errors.Is(err, errFixMovedOn) { // the next time it is idle lands it
		return nil
	} else if err != nil {
		return err
	}
	if landing.SHA == "" {
		return holdFix(ctx, repo, task, s, landing.Reason, landing.Message)
	}
	if landAfterPush != nil {
		if err := landAfterPush(ctx); err != nil {
			return err
		}
	}
	return writePullTask(ctx, repo, index, agent.KindPullFixLanded, agent.PullFixLanded{CommentID: s.CommentID, SHA: landing.SHA})
}

// errFixMovedOn is a fix task that started a turn or changed hands between landing's checks and its record.
var errFixMovedOn = errors.New("the fix task moved on before its landing was recorded")

// recordFixLanding writes pull.fix_landing only while the task is as landing checked it: idle after the same turn, with
// the same driver. The journal's write serializes it with a takeover or a new turn; after it, the recorded commit is
// pushed as that driver, whatever the task does next.
func recordFixLanding(ctx context.Context, repo *repo_model.Repository, checked *anorak_model.AgentTask, d agent.PullFixLanding) error {
	return writeFixAsChecked(ctx, repo, checked, agent.KindPullFixLanding, d)
}

// writeFixAsChecked writes a fix event of kind only while the task has the status, turn and driver landing checked, else
// errFixMovedOn.
func writeFixAsChecked(ctx context.Context, repo *repo_model.Repository, checked *anorak_model.AgentTask, kind agent.Kind, d any) error {
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	moved := false
	_, err = appendAgentTask(ctx, repo, checked.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return nil, errAgentsNotFound
		}
		if moved = task.Status != checked.Status || task.TurnID != checked.TurnID || task.DriverID != checked.DriverID; moved {
			return &writePlan{done: true}, nil
		}
		return &writePlan{events: []agent.Envelope{{Kind: kind, Actor: agent.Actor{Type: agent.ActorSystem}, Data: b}}}, nil
	})
	if err == nil && moved {
		return errFixMovedOn
	}
	return err
}

// holdFix writes pull.fix_held only while the task is as landing checked it, as recordFixLanding does: a task that moved
// on since is landed or held after its next turn.
func holdFix(ctx context.Context, repo *repo_model.Repository, checked *anorak_model.AgentTask, s *anorak_model.PullSuggestion, reason, message string) error {
	err := writeFixAsChecked(ctx, repo, checked, agent.KindPullFixHeld, agent.PullFixHeld{CommentID: s.CommentID, Reason: reason, Message: message})
	if errors.Is(err, errFixMovedOn) {
		return nil
	}
	return err
}

var pullFixQueue *queue.WorkerPoolQueue[int64]

// initPullFixes starts the queue that lands a fix task's work once a write leaves it no longer running.
func initPullFixes(ctx context.Context) error {
	pullFixQueue = queue.CreateUniqueQueue(ctx, "anorak_pull_fix", func(ids ...int64) []int64 {
		for _, id := range ids {
			if err := landPullFixByID(ctx, id); err != nil {
				log.Warn("%s land the fix of task %d: %v", logPrefix, id, err) // the pass lands it
			}
		}
		return nil
	})
	if pullFixQueue == nil {
		return errors.New("unable to create the anorak_pull_fix queue")
	}
	go graceful.GetManager().RunWithCancel(pullFixQueue)
	return nil
}

func landPullFixByID(ctx context.Context, taskID int64) error {
	task, has, err := anorak_model.GetAgentTaskByID(ctx, taskID)
	if err != nil || !has {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
	if err != nil {
		return err
	}
	return LandPullFix(ctx, repo, task.Index)
}

// pushPullFix asks for a fix task's work to be landed, after a write left the task no longer running.
func pushPullFix(taskID int64) {
	if pullFixQueue == nil || !fixesOn() || pullFixesPaused.Load() {
		return
	}
	go func() { // never inside the write that asks: an immediate queue would land it under the write's own lock
		if err := pullFixQueue.Push(taskID); err != nil && !errors.Is(err, queue.ErrAlreadyInQueue) {
			log.Warn("%s push the fix of task %d: %v", logPrefix, taskID, err)
		}
	}()
}

// pullFixCursor is the last working fix the pass looked at, so fixes that keep failing take turns with the rest.
var pullFixCursor atomic.Int64

// settleWorkingFixes lands up to n working fixes whose task no longer runs, after the last one looked at, and stops
// those whose task was deleted, answering how many it looked at (docs/anorak/agents.md, "Healing lost reviews").
func settleWorkingFixes(ctx context.Context, n int) int {
	if !fixesOn() || n <= 0 || pullFixesPaused.Load() {
		return 0
	}
	working, err := anorak_model.WorkingPullFixes(ctx, pullFixCursor.Load(), n)
	if err == nil && len(working) < n && pullFixCursor.Load() > 0 { // round to the first at the end
		var first []*anorak_model.PullSuggestion
		first, err = anorak_model.WorkingPullFixes(ctx, 0, n-len(working))
		for _, s := range first {
			if s.ID <= pullFixCursor.Load() {
				working = append(working, s)
			}
		}
	}
	if err != nil {
		log.Error("%s working fixes: %v", logPrefix, err)
	}
	if len(working) > 0 {
		pullFixCursor.Store(working[len(working)-1].ID)
	}
	for _, s := range working {
		if err := settleWorkingFix(ctx, s); err != nil {
			log.Error("%s settle the fix of suggestion %d: %v", logPrefix, s.ID, err)
		}
	}
	return len(working)
}

func settleWorkingFix(ctx context.Context, s *anorak_model.PullSuggestion) error {
	task, has, err := anorak_model.GetAgentTask(ctx, s.RepoID, s.FixTaskIndex)
	if err != nil {
		return err
	} else if !has { // deleted, and its hook lost or its landing recorded
		return settleFixTaskGone(ctx, s.ID)
	}
	if task.Status.IsActive() && s.LandingSHA == "" { // one recorded may have been pushed before a crash
		return nil
	}
	repo, err := repo_model.GetRepositoryByID(ctx, s.RepoID)
	if err != nil {
		return err
	}
	return LandPullFix(ctx, repo, task.Index)
}

// settleFixTaskGone ends the working fix of a deleted task under the suggestion's lock, after any landing in flight:
// fixed when the pull request's head holds its recorded landing commit, else stopped.
func settleFixTaskGone(ctx context.Context, id int64) error {
	release, err := globallock.Lock(ctx, anorak_model.PullSuggestionLockKey(id))
	if err != nil {
		return err
	}
	defer release()
	s, has, err := db.GetByID[anorak_model.PullSuggestion](ctx, id)
	if err != nil || !has || s.FixState != anorak_model.FixWorking {
		return err
	}
	if _, has, err := anorak_model.GetAgentTask(ctx, s.RepoID, s.FixTaskIndex); err != nil || has {
		return err
	}
	end := &anorak_model.PullSuggestion{FixState: anorak_model.FixStopped}
	if s.LandingSHA != "" {
		if landed, err := fixLandingOnHead(ctx, s); err != nil {
			return err
		} else if landed {
			end = &anorak_model.PullSuggestion{FixState: anorak_model.FixFixed, FixedSHA: s.LandingSHA}
		}
	}
	return anorak_model.ProjectPullFix(ctx, s.RepoID, s.CommentID, s.FixTaskIndex, end, "fix_state", "fixed_sha")
}

// fixLandingOnHead reports whether the head branch of s's pull request holds s's recorded landing commit.
func fixLandingOnHead(ctx context.Context, s *anorak_model.PullSuggestion) (bool, error) {
	pr, err := issues_model.GetPullRequestByID(ctx, s.PullID)
	if issues_model.IsErrPullRequestNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, s.RepoID)
	if err != nil {
		return false, err
	}
	head, err := revParseCommit(ctx, repo, git.BranchPrefix+pr.HeadBranch)
	if err != nil || head == "" {
		return false, err
	}
	return isAncestorCommit(ctx, repo, s.LandingSHA, head)
}
