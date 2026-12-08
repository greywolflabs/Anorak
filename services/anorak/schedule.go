// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
	"gitea.dev/modules/util"
	cron_service "gitea.dev/services/cron"

	"github.com/robfig/cron/v3"
)

// schedulesPerPass caps the triggers one pass starts; the rest stay due for the next minute.
const schedulesPerPass = 100

// registerScheduleTriggersTask is replaced in tests, which load no locale for the task's name.
var registerScheduleTriggersTask = func() error {
	return cron_service.RegisterTask("anorak_start_scheduled_triggers", &cron_service.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 1m"},
		func(ctx context.Context, _ *user_model.User, _ *cron_service.BaseConfig) error {
			return StartScheduledTriggers(ctx)
		})
}

// scheduleFloor is the shortest time between two runs of a schedule trigger, GitHub Actions' shortest interval.
const scheduleFloor = 5 * time.Minute

// parseCron reads a cron entry as Actions' own schedules do: in UTC unless it starts with TZ= or CRON_TZ=.
func parseCron(spec string) (cron.Schedule, error) {
	return (&actions_model.ActionScheduleSpec{Spec: spec}).Parse()
}

func parseCrons(specs []string) []cron.Schedule {
	scheds := make([]cron.Schedule, 0, len(specs))
	for _, spec := range specs {
		if s, err := parseCron(spec); err == nil {
			scheds = append(scheds, s)
		}
	}
	return scheds
}

// nextOf is the earliest time after base that any of scheds fires, zero for never.
func nextOf(scheds []cron.Schedule, base time.Time) time.Time {
	var next time.Time
	for _, s := range scheds {
		if n := s.Next(base); !n.IsZero() && (next.IsZero() || n.Before(next)) {
			next = n
		}
	}
	return next
}

// scheduleNext is when the schedule events fire next after base, 0 for never.
func scheduleNext(events []*anorak_model.EventConfig, base time.Time) timeutil.TimeStamp {
	var specs []string
	for _, ev := range events {
		if ev.Type == "schedule" {
			specs = append(specs, ev.Cron...)
		}
	}
	if next := nextOf(parseCrons(specs), base); !next.IsZero() {
		return timeutil.TimeStamp(next.Unix())
	}
	return 0
}

// cronTooOften reports whether specs together fire twice within scheduleFloor in the week after from. The run-time floor
// holds anyway; this is the save's feedback.
func cronTooOften(specs []string, from time.Time) bool {
	scheds := parseCrons(specs)
	end := from.Add(7 * 24 * time.Hour)
	for prev := nextOf(scheds, from); !prev.IsZero() && prev.Before(end); {
		next := nextOf(scheds, prev)
		if !next.IsZero() && next.Sub(prev) < scheduleFloor {
			return true
		}
		prev = next
	}
	return false
}

// BackfillScheduleNext sets when enabled schedule triggers saved before the next run was stored fire next.
func BackfillScheduleNext(ctx context.Context) error {
	triggers, err := anorak_model.ScheduleTriggersWithoutNext(ctx)
	if err != nil {
		return err
	}
	for _, t := range triggers {
		if next := scheduleNext(t.Events, time.Now()); next != 0 {
			if _, err := anorak_model.MoveScheduleNext(ctx, t, next); err != nil {
				return err
			}
		}
	}
	return nil
}

// StartScheduledTriggers runs each due schedule trigger once, on its repo's default branch head. A slot is claimed before
// it runs, so a failure after the claim loses that slot rather than running it twice, and an overdue trigger runs once
// however many slots it missed. While schedule is not active, due slots pass without running.
func StartScheduledTriggers(ctx context.Context) error {
	if !setting.Actions.Enabled {
		return nil
	}
	triggers, err := anorak_model.DueScheduleTriggers(ctx, timeutil.TimeStampNow(), schedulesPerPass)
	if err != nil {
		return err
	}
	active, failed := GetEventType("schedule").Active, 0
	for _, t := range triggers {
		slot := t.ScheduleNextUnix.AsTime()
		next := scheduleNext(t.Events, time.Now().Add(scheduleFloor-time.Second)) // from this claim, so a slow pass keeps the floor
		if ok, err := anorak_model.MoveScheduleNext(ctx, t, next); err != nil {
			log.Error("%s claim the scheduled run of trigger %d: %v", logPrefix, t.ID, err)
			failed++
			continue
		} else if !ok || !active {
			continue // edited, disabled or deleted since it was read, which set its next run
		}
		if err := startScheduledRun(ctx, t, slot); err != nil {
			log.Error("%s scheduled run of trigger %d: %v", logPrefix, t.ID, err)
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("%d scheduled triggers did not start, see the log", failed)
	}
	return nil
}

// startScheduledRun runs t on its repo's default branch head, as a push of it would. It skips a repo that can't run, and
// the slot while t's last scheduled run is still running, so a slow run never piles up behind it.
func startScheduledRun(ctx context.Context, t *anorak_model.Trigger, slot time.Time) error {
	if running, err := anorak_model.HasRunningScheduledRun(ctx, t.ID); err != nil || running {
		return err
	}
	repo, err := repo_model.GetRepositoryByID(ctx, t.RepoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	if ok, err := repoCanRun(ctx, repo, t); err != nil || !ok {
		if err == nil {
			log.Info("%s %s can't run Actions, so trigger %d skips its scheduled run", logPrefix, repo.FullName(), t.ID)
		}
		return err
	}
	ref := git.RefNameFromBranch(repo.DefaultBranch)
	commit, err := codeCommit(ctx, repo, ref)
	if errors.Is(err, util.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ciRepos, err := ListVisiblePipelineRepos(ctx, repo)
	if err != nil {
		return err
	}
	req := &RunRequest{Ref: ref, CommitSHA: commit.ID.String(), Payload: schedulePayloadFunc(ctx, repo, ref, commit, scheduleEntry(t.Events, slot))}
	if fillRequest(ctx, req, repo, t, "schedule", ciRepos) {
		return nil
	}
	return startScheduled(ctx, req)
}

// repoCanRun reports whether repo can run its trigger t now: not archived or empty, with Actions, and in a pipeline
// repo only a runs-here file's start rule.
func repoCanRun(ctx context.Context, repo *repo_model.Repository, t *anorak_model.Trigger) (bool, error) {
	if repo.IsArchived || repo.IsEmpty {
		return false, nil
	}
	if _, err := repo.GetUnit(ctx, unit_model.TypeActions); repo_model.IsErrUnitTypeNotExist(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	isCI, err := anorak_model.IsPipelineRepo(ctx, repo.ID)
	return err == nil && runnableIn(t, repo, isCI), err
}

// startScheduled is replaced in tests.
var startScheduled = func(ctx context.Context, req *RunRequest) error {
	if startRun(ctx, req) == nil {
		return ErrRunNotRecorded
	}
	return nil
}

// scheduleEntry is the cron entry that fires at slot: the first one that fires then, else the first @every one, which
// has no fixed times.
func scheduleEntry(events []*anorak_model.EventConfig, slot time.Time) string {
	var every string
	for _, ev := range events {
		if ev.Type != "schedule" {
			continue
		}
		for _, spec := range ev.Cron {
			s, err := parseCron(spec)
			if err != nil {
				continue
			}
			if _, ok := s.(cron.ConstantDelaySchedule); ok {
				every = cmp.Or(every, spec)
			} else if s.Next(slot.Add(-time.Second)).Equal(slot) {
				return spec
			}
		}
	}
	return every
}
