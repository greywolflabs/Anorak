// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"sync/atomic"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/journal"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"
)

// Turns that finished before usage rows were kept get theirs from their journals in the background, through the same
// recordTurnUsage as live turns. Only those lack a row, so once they are done a pass finds nothing.

var registerFillAgentTokenUsageTask = func() error {
	return cron.RegisterTask("anorak_fill_agent_token_usage", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 1h"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return FillAgentTokenUsage(ctx, time.Now())
		})
}

var (
	tokenFillBatch = 100
	tokenFillFor   = 2 * time.Minute
	// a day more than the longest range on each side, so its first local day is covered in any time zone
	tokenFillDays = 32
	// the last turn row looked at, kept across runs, so turns that keep failing never hold up those after them
	tokenFillCursor atomic.Int64
)

// journalRead is a repo's journals as the fill resolved them, or why it couldn't.
type journalRead struct {
	j   *agentJournal
	err error
}

type tokenFillTurn struct {
	ID        int64
	TurnID    string
	TaskID    int64
	EndedUnix int64
	Seq       int64 // its turn.completed's
}

// FillAgentTokenUsage gives the finished turns of the last tokenFillDays without a usage row theirs, for up to
// tokenFillFor, going on from where the last run stopped; one that fails to read is retried once a run reaches the end.
func FillAgentTokenUsage(ctx context.Context, now time.Time) error {
	deadline := time.Now().Add(tokenFillFor)
	cutoff := now.AddDate(0, 0, -tokenFillDays).Unix()
	journals := map[int64]journalRead{}
	for time.Now().Before(deadline) {
		var turns []*tokenFillTurn
		if err := db.GetEngine(ctx).Table("anorak_agent_turn").Alias("t").
			Join("INNER", []string{"anorak_agent_event", "e"}, "e.turn_id = t.turn_id AND e.task_id = t.task_id AND e.kind = ?", string(agent.KindTurnCompleted)).
			Where("t.id > ? AND t.ended_unix >= ?", tokenFillCursor.Load(), cutoff).
			And("NOT EXISTS (SELECT 1 FROM anorak_agent_token_usage u WHERE u.turn_id = t.turn_id)").
			Select("t.id, t.turn_id, t.task_id, t.ended_unix, e.seq").OrderBy("t.id").Limit(tokenFillBatch).Find(&turns); err != nil {
			return err
		}
		for _, t := range turns {
			tokenFillCursor.Store(t.ID)
			if err := fillTurnUsage(ctx, journals, t); err != nil {
				log.Error("%s agents fill token usage of turn %s: %v", logPrefix, t.TurnID, err)
			}
		}
		if len(turns) < tokenFillBatch {
			tokenFillCursor.Store(0) // the next run starts over, retrying the turns that failed
			return nil
		}
	}
	return nil
}

// fillTurnUsage records one earlier turn's usage from its turn.completed, zero when the journal lost it or the repo's journals are missing, unless the
// turn got its row meanwhile: a live write is never replaced by an older read.
func fillTurnUsage(ctx context.Context, journals map[int64]journalRead, t *tokenFillTurn) error {
	task, has, err := anorak_model.GetAgentTaskByID(ctx, t.TaskID)
	if err != nil || !has {
		return err
	}
	read, has := journals[task.RepoID]
	if !has {
		repo, err := repo_model.GetRepositoryByID(ctx, task.RepoID)
		if err == nil {
			read.j, err = resolveAgentJournal(ctx, repo)
		}
		read.err = err
		journals[task.RepoID] = read
	}
	ended, done := time.Unix(t.EndedUnix, 0), (*agent.TurnCompleted)(nil)
	switch {
	case errors.Is(read.err, errJournalMissing): // as lost as a damaged one
	case read.err != nil:
		return read.err
	default:
		events, _, err := listAgentEventsUntil(ctx, read.j, task, t.Seq-1, t.Seq, 1)
		switch {
		case errors.Is(err, journal.ErrDamaged):
		case err != nil:
			return err
		case len(events) == 1 && events[0].Kind == agent.KindTurnCompleted && events[0].Turn == t.TurnID:
			ended = events[0].Time
			var d agent.TurnCompleted
			if json.Unmarshal(events[0].Data, &d) == nil {
				done = &d
			}
		}
	}
	return db.WithTx(ctx, func(ctx context.Context) error {
		// the task's row first, as projectCommit takes it, so a live projection of the turn is either done or waits
		if _, err := db.Exec(ctx, "UPDATE `anorak_agent_task` SET head_seq = head_seq WHERE id = ?", task.ID); err != nil {
			return err
		}
		task, has, err := anorak_model.GetAgentTaskByID(ctx, t.TaskID)
		if err != nil || !has {
			return err
		}
		if has, err := anorak_model.HasAgentTokenUsage(ctx, t.TurnID); err != nil || has {
			return err
		}
		return recordTurnUsage(ctx, task, t.TurnID, ended, done)
	})
}
