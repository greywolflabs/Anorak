// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"

	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/git"
	"gitea.dev/modules/globallock"
)

// afterAgentProjection lets a test write between a write's projection and its final catch-up.
var afterAgentProjection func(ctx context.Context, repo *repo_model.Repository, index int64)

// maxAppendTries is how often the write path re-reads and re-validates after another writer moved the journal.
const maxAppendTries = 5

// catchUpTask brings a task's projection up to its journal head in j, projecting every commit after the projection's
// head commit in order. It returns the task, or nil when the task has neither a journal nor a projection. A damaged
// journal marks the task damaged, as far as it is valid, once j is known to still be where the journals are.
func catchUpTask(ctx context.Context, repo *repo_model.Repository, j *agentJournal, index int64) (*anorak_model.AgentTask, string, error) {
	return catchUpTaskWith(ctx, repo, j, index, true)
}

// catchUpTaskWith is catchUpTask, restoring leases unless a refs-only rebuild asks it not to.
func catchUpTaskWith(ctx context.Context, repo *repo_model.Repository, j *agentJournal, index int64, restoreLeases bool) (*anorak_model.AgentTask, string, error) {
	for range maxJournalResolves {
		task, head, again, err := catchUpTaskOnce(ctx, repo, j, index, restoreLeases)
		if err != nil || !again {
			return task, head, err
		}
	}
	return nil, "", errAgentsBusy
}

// catchUpTaskOnce is one pass of catchUpTask; again is j resolved anew, after which the pass is redone.
func catchUpTaskOnce(ctx context.Context, repo *repo_model.Repository, j *agentJournal, index int64, restoreLeases bool) (*anorak_model.AgentTask, string, bool, error) {
	start := j.token
	head, err := j.head(ctx, index)
	agentJournalStep("head")
	if err != nil && !errors.Is(err, journal.ErrDamaged) {
		return nil, "", false, err
	}
	damaged := err != nil
	task, has, err := anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, "", false, err
	}
	if has && j.git == nil { // a first write landed since j was resolved
		return nil, "", true, j.sync(ctx)
	}
	if !damaged && (head == "" && !has || has && task.HeadCommit == head) {
		if !has { // no trace here, unless the journals moved since the pass began
			changed, err := j.changedSince(ctx, start)
			return nil, "", changed, err
		}
		return task, head, false, nil
	}
	since, sinceSeq := "", int64(0)
	if has {
		since, sinceSeq = task.HeadCommit, task.HeadSeq
	}
	commits, readErr := j.read(ctx, index, since, sinceSeq)
	parent := since
	for i := range commits {
		if err := projectCommit(ctx, repo, parent, &commits[i], restoreLeases); err != nil {
			if !errors.Is(err, agent.ErrDamaged) {
				return nil, "", false, err
			}
			readErr = err
			break
		}
		parent = commits[i].ID
	}
	task, has, err = anorak_model.GetAgentTask(ctx, repo.ID, index)
	if err != nil {
		return nil, "", false, err
	}
	if !has { // its journal went between the reads, unless the journals moved
		changed, err := j.changedSince(ctx, start)
		return nil, "", changed, err
	}
	if damaged || readErr != nil {
		if !errors.Is(readErr, agent.ErrDamaged) && readErr != nil {
			return nil, "", false, readErr
		}
		if moved, err := j.moved(ctx); err != nil || moved {
			return nil, "", moved, err
		}
		if !task.Damaged {
			task.Damaged = true
			if err := anorak_model.UpdateAgentTaskCols(ctx, task, "damaged"); err != nil {
				return nil, "", false, err
			}
		}
	}
	return task, task.HeadCommit, false, nil
}

// writePlan is what one pass of the write path decided: the events to append, or a result when the work was
// already done or changes nothing.
type writePlan struct {
	events  []agent.Envelope
	private []*anorak_model.AgentPrivateEvent // what events held that the journal leaves out, by event ID
	done    bool
}

// writeResult is the task after the write, and what the write itself committed, which a later writer's commit
// cannot change. committed is nil when the plan wrote nothing.
type writeResult struct {
	task      *anorak_model.AgentTask
	committed *journal.Meta
}

// appendAgentTask runs the write path of docs/anorak/agents.md for one task. plan runs on every pass, against the
// task caught up to the journal head (nil for a task that does not exist yet), and must re-check everything, since a
// retry happens only when another writer moved the journal. Sequence numbers and times are set here.
//
// It holds the repo's agent lock for the whole write, which serializes it with archive, transfer and branch creation,
// and reloads the repo under it, so a write sees an archive or transfer that just committed. The plan must not write
// another task of the repo itself.
func appendAgentTask(ctx context.Context, repo *repo_model.Repository, index int64, plan func(task *anorak_model.AgentTask) (*writePlan, error)) (*writeResult, error) {
	release, err := globallock.Lock(ctx, anorak_model.AgentRepoLockKey(repo.ID))
	if err != nil {
		return nil, err
	}
	defer release()
	return appendAgentTaskLocked(ctx, repo, index, plan)
}

// appendAgentTaskLocked is appendAgentTask for a caller that holds the repo's agent lock already.
func appendAgentTaskLocked(ctx context.Context, repo *repo_model.Repository, index int64, plan func(task *anorak_model.AgentTask) (*writePlan, error)) (*writeResult, error) {
	return appendAgentTaskAs(ctx, repo, index, "", plan)
}

// appendAgentTaskAs is appendAgentTaskLocked for a write of the project operation own, which every other write settles
// before it plans.
func appendAgentTaskAs(ctx context.Context, repo *repo_model.Repository, index int64, own string, plan func(task *anorak_model.AgentTask) (*writePlan, error)) (*writeResult, error) {
	fresh, err := repo_model.GetRepositoryByID(ctx, repo.ID)
	if err != nil {
		return nil, err
	}
	*repo = *fresh
	j, err := resolveAgentJournal(ctx, repo)
	if err != nil {
		return nil, err
	}
	if err := recordAgentJournal(ctx, repo, j); err != nil {
		return nil, err
	}
	for range maxAppendTries {
		task, head, err := catchUpTask(ctx, repo, j, index)
		if err != nil {
			return nil, err
		}
		if task != nil && task.Damaged {
			return nil, errAgentsDamaged
		}
		if task != nil { // after the head was read: a row of an event written since makes this pass lose the append
			if wrote, err := settleProjectOp(ctx, repo, task, own); err != nil {
				return nil, err
			} else if wrote {
				continue
			}
		}
		p, err := plan(task)
		if err != nil {
			return nil, err
		}
		if p.done || len(p.events) == 0 {
			return &writeResult{task: task}, nil
		}
		next := &anorak_model.AgentTask{OwnerID: repo.OwnerID, RepoID: repo.ID, Index: index}
		if task != nil {
			copied := *task
			next = &copied
		}
		now := agentNow()
		var repos repoRowsCheck
		apply := func(events []agent.Envelope) error {
			for i := range events {
				e := &events[i]
				e.V, e.Task, e.Seq, e.Time = agent.EnvelopeVersion, index, next.HeadSeq+1, now
				if e.ID == "" {
					e.ID = newAgentID()
				}
				if err := applyEventState(next, e); err != nil {
					return err
				}
				if err := repos.follow(ctx, next, e); err != nil {
					return err
				}
			}
			return nil
		}
		if err := apply(p.events); err != nil {
			return nil, err
		}
		if task != nil && next.PullID != 0 { // a pull request's round moves on however its review turn ended
			more, err := pullRoundNext(ctx, repo, task, next, p.events)
			if err != nil {
				return nil, err
			}
			if err := apply(more); err != nil {
				return nil, err
			}
			p.events = append(p.events, more...)
		}
		if j.git == nil {
			if j, err = activateAgentStore(ctx, repo); err != nil {
				return nil, err
			}
			if err := recordAgentJournal(ctx, repo, j); err != nil {
				return nil, err
			}
		}
		for _, row := range p.private { // before the journal, which never holds them: lost after it, they would be for good
			row.OwnerID, row.RepoID, row.TaskID = repo.OwnerID, repo.ID, next.ID
		}
		if err := anorak_model.SaveAgentPrivateEvents(ctx, p.private); err != nil {
			return nil, err
		}
		commit, err := journal.Append(ctx, j.git, git.ObjectFormatFromName(repo.ObjectFormatName), head, p.events, metaOf(next), agentSig())
		if errors.Is(err, journal.ErrConflict) {
			continue
		}
		if err != nil {
			return nil, err
		}
		// durable from here: a failure to project or publish is repaired by catch-up and reconciliation
		pushTaskWrite(repo, next, p.events) // here, once per write: a rebuilt projection publishes its history again
		c := &journal.Commit{ID: commit, Events: p.events, Meta: metaOf(next)}
		if err := projectCommit(ctx, repo, head, c, true); err != nil {
			logAgentError("project", repo, index, err)
		}
		if afterAgentProjection != nil {
			afterAgentProjection(ctx, repo, index)
		}
		if task != nil && next.PullID != 0 && pullWriteSettles(task, next, p.events) {
			pushPullReview(next.PullID)
		}
		if task != nil && next.FixCommentID != 0 && task.Status.IsActive() && !next.Status.IsActive() {
			pushPullFix(next.ID) // its loop ended: land it, outside this write
		}
		if task != nil && next.PublishAttempt != "" && task.Status.IsActive() && !next.Status.IsActive() {
			pushPublishLand(next.ID) // its turn ended: land or hold it, outside this write
		}
		task, _, err = catchUpTask(ctx, repo, j, index)
		if err != nil {
			return nil, err
		}
		logAgentError("publish", repo, index, publishAgentTask(ctx, repo, j, task))
		return &writeResult{task: task, committed: &c.Meta}, nil
	}
	return nil, errAgentsBusy
}
