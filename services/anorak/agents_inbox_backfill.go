// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"sync/atomic"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"
)

// Tasks projected before the inbox fold get its columns from their journals in the background, a batch at a time,
// also while agents are off.

var registerBackfillAgentInboxTask = func() error {
	return cron.RegisterTask("anorak_backfill_agent_inbox", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return BackfillAgentInbox(ctx)
		})
}

var (
	inboxBackfillBatch  = 100
	inboxBackfillCursor atomic.Int64 // the last task ID looked at, so a task that keeps failing doesn't hold up the rest
)

// BackfillAgentInbox refolds one batch of open tasks projected with an older inbox fold, or advanced since by a process
// running one; a completed one waits until it is reopened, unless it changed since unread marks began, which may have
// marked it.
func BackfillAgentInbox(ctx context.Context) error {
	var tasks []*anorak_model.AgentTask
	// fold_seq alone catches rows from before fold_seq; fold_version also catches a fold change on a current row
	if err := db.GetEngine(ctx).Where("id > ? AND (fold_version < ? OR fold_seq <> head_seq) AND damaged = ? AND (status <> ? OR updated_unix >= ?)", inboxBackfillCursor.Load(), inboxFoldVersion, false, agent.StatusDone, unreadSince.Unix()).
		OrderBy("id").Limit(inboxBackfillBatch).Find(&tasks); err != nil {
		return err
	}
	if len(tasks) < inboxBackfillBatch {
		inboxBackfillCursor.Store(0)
	} else {
		inboxBackfillCursor.Store(tasks[len(tasks)-1].ID)
	}
	journals := map[int64]*agentJournal{}
	for _, task := range tasks {
		j, has := journals[task.RepoID]
		if !has {
			repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
			if err == nil {
				j, err = resolveAgentJournal(ctx, repo)
			}
			if err != nil {
				log.Error("%s agents backfill inbox of repo %d: %v", logPrefix, task.RepoID, err)
			}
			journals[task.RepoID] = j
		}
		if j == nil {
			continue
		}
		if err := backfillInboxTask(ctx, j, task); err != nil {
			logAgentError("backfill inbox", j.code, task.Index, err)
		}
	}
	return nil
}

// backfillInboxTask replays the task's journal into a scratch projection and keeps its inbox columns, unless the
// task moved on meanwhile, which the next pass retries.
func backfillInboxTask(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask) error {
	commits, err := j.read(ctx, task.Index, "", 0)
	if err != nil {
		return err
	}
	scratch := &anorak_model.AgentTask{}
	for _, c := range commits {
		for i := range c.Events {
			if c.Events[i].Seq > task.HeadSeq {
				break
			}
			if err := applyEventState(scratch, &c.Events[i]); err != nil {
				return err
			}
		}
	}
	if scratch.HeadSeq != task.HeadSeq || scratch.Status != task.Status {
		return nil
	}
	scratch.ID, scratch.FoldVersion = task.ID, inboxFoldVersion
	_, err = db.GetEngine(ctx).ID(task.ID).Where("head_seq = ?", task.HeadSeq).Cols(inboxCols...).NoAutoTime().Update(scratch)
	return err
}
