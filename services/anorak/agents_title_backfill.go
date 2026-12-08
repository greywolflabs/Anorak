// Copyright 2026 The Anorak Authors. All rights reserved.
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
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// Tasks without a title job, those from before title jobs and any whose job a failed insert lost, each get one in the
// background, a batch at a time: pending while the task is still named after its first instruction, skipped otherwise.
// Every task gets one row, so each is looked at once and titled at most once.

var registerBackfillAgentTitlesTask = func() error {
	return cron.RegisterTask("anorak_title_agent_tasks", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 10m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return BackfillAgentTitles(ctx)
		})
}

var (
	titleBackfillBatch  = 100
	titleBackfillCursor atomic.Int64 // the last task ID looked at, so a task that keeps failing doesn't hold up the rest
)

// BackfillAgentTitles gives one batch of tasks without a title job theirs.
func BackfillAgentTitles(ctx context.Context) error {
	var tasks []*anorak_model.AgentTask
	if err := db.GetEngine(ctx).Where(builder.Gt{"id": titleBackfillCursor.Load()}).And(builder.Eq{"damaged": false}).
		And("NOT EXISTS (SELECT 1 FROM `anorak_agent_title_job` j WHERE j.task_id = `anorak_agent_task`.id)").
		OrderBy("id").Limit(titleBackfillBatch).Find(&tasks); err != nil {
		return err
	}
	if len(tasks) < titleBackfillBatch {
		titleBackfillCursor.Store(0)
	} else {
		titleBackfillCursor.Store(tasks[len(tasks)-1].ID)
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
				log.Error("%s agents backfill titles of repo %d: %v", logPrefix, task.RepoID, err)
			}
			journals[task.RepoID] = j
		}
		if j == nil {
			continue
		}
		if err := backfillTitleJob(ctx, j, task); err != nil {
			logAgentError("backfill title", j.code, task.Index, err)
		}
	}
	return nil
}

// backfillTitleJob gives the task its title job: pending when the task is named from its instruction, or, from before
// that was kept, when its title is still what its first instruction would name it (a legacy job); skipped otherwise.
func backfillTitleJob(ctx context.Context, j *agentJournal, task *anorak_model.AgentTask) error {
	job := &anorak_model.AgentTitleJob{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, FromTitle: task.Title, State: anorak_model.TitleJobSkipped}
	switch {
	case task.TitleLocked:
	case task.AutoTitle:
		job.State = anorak_model.TitleJobPending
	default:
		events, _, err := listAgentEventsUntil(ctx, j, task, 0, 1, 1)
		if err != nil {
			return err
		}
		var d agent.TaskCreated
		if len(events) == 1 && events[0].Kind == agent.KindTaskCreated && json.Unmarshal(events[0].Data, &d) == nil {
			if want := agent.TitleFromText(d.Text, ""); want != "" && task.Title == want {
				job.State, job.Legacy = anorak_model.TitleJobPending, true
			}
		}
	}
	return db.Insert(ctx, job) // a row made meanwhile refuses it, and the next pass skips the task
}
