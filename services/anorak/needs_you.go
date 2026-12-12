// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/log"
	websocket_service "gitea.dev/services/websocket"

	"xorm.io/builder"
)

// TasksNeedingByRepo counts, by repo, the doer's listed tasks in the repo (0: every repo) that ask them something
// (anorak_model.NeedsDriverCond), pins included and uncapped.
func TasksNeedingByRepo(ctx context.Context, doerID, repoID int64, now time.Time) (map[int64]int, error) {
	cond := builder.Eq{"driver_id": doerID, "unlisted": false}.And(anorak_model.NeedsDriverCond(doerID, now))
	if repoID != 0 {
		cond = cond.And(builder.Eq{"repo_id": repoID})
	}
	var rows []struct {
		RepoID int64
		N      int
	}
	if err := db.GetEngine(ctx).Table(new(anorak_model.AgentTask)).Select("repo_id, COUNT(*) AS n").Where(cond).GroupBy("repo_id").Find(&rows); err != nil {
		return nil, err
	}
	counts := make(map[int64]int, len(rows))
	for _, r := range rows {
		counts[r.RepoID] = r.N
	}
	return counts, nil
}

// NeedsYouCount is how many things wait for the doer across every repo, by the rule of the AI sidebar's Needs you
// (routers/web/shared/anorak.LoadSidebar): their tasks that ask them something where they may run agents, and the
// shared pipeline updates they're asked about.
func NeedsYouCount(ctx context.Context, doer *user_model.User) (int, error) {
	counts, err := TasksNeedingByRepo(ctx, doer.ID, 0, time.Now())
	if err != nil {
		return 0, err
	}
	total := 0
	if len(counts) > 0 {
		repos, err := repo_model.GetRepositoriesMapByIDs(ctx, slices.Collect(maps.Keys(counts)))
		if err != nil {
			return 0, err
		}
		for id, n := range counts {
			if repos[id] == nil {
				continue
			}
			r, err := homeRepoOf(ctx, doer, repos[id])
			if err != nil {
				return 0, err
			}
			if r != nil {
				total += n
			}
		}
	}
	updates, err := HomeUpdates(ctx, doer, 0)
	if err != nil {
		return 0, err
	}
	return total + len(updates), nil
}

var keptNeedsYou = userKept[int]{name: "needs-you", ttl: 30}

// NeedsYouCountOf is NeedsYouCount as the top bar of every page shows it: kept half a minute, and stale as soon as a
// task or an update the person may list changes (ForgetNeedsYouCount). It is 0 when it can't be read.
func NeedsYouCountOf(ctx context.Context, doer *user_model.User) int {
	c := diffCache()
	gen := keptNeedsYou.gen(c, doer.ID) // before the read, so a change during it leaves this read's count stale
	if n, ok := keptNeedsYou.get(c, doer.ID, gen); ok {
		return n
	}
	n, err := NeedsYouCount(ctx, doer)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Error("%s needs you count of user %d: %v", logPrefix, doer.ID, err)
		}
		return 0
	}
	keptNeedsYou.keep(c, doer.ID, gen, n)
	return n
}

// NeedsYouRead starts a read of the person's count by a caller that counts it itself, the sidebar, which hands the
// result to keep: the top bar of its page then shows the sidebar's own figure.
func NeedsYouRead(userID int64) (keep func(n int)) {
	c := diffCache()
	gen := keptNeedsYou.gen(c, userID)
	return func(n int) { keptNeedsYou.keep(c, userID, gen, n) }
}

// ForgetNeedsYouCount moves the people's count generation on, when a task or an update they may list changed.
func ForgetNeedsYouCount(userIDs ...int64) {
	c := diffCache()
	for _, id := range userIDs {
		keptNeedsYou.forget(c, id)
	}
}

// publishAgentTasks tells the people's pages that a task or an update they may list changed, their kept counts
// forgotten first, so what the pages read next is fresh.
func publishAgentTasks(userIDs ...int64) {
	ForgetNeedsYouCount(userIDs...)
	websocket_service.PublishAgentTasks(userIDs...)
}
