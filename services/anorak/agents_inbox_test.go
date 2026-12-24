// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"cmp"
	"strconv"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInboxGroup(t *testing.T) {
	now := time.Now()
	recent, old := timeutil.TimeStamp(now.Add(-time.Hour).Unix()), timeutil.TimeStamp(now.Add(-4*24*time.Hour).Unix())
	const me, other = 2, 5
	for name, c := range map[string]struct {
		task anorak_model.AgentTask
		pull bool
		want InboxGroup
	}{
		"running":                    {anorak_model.AgentTask{Status: agent.StatusRunning, DriverID: other}, false, InboxRunning},
		"queued":                     {anorak_model.AgentTask{Status: agent.StatusQueued, DriverID: me}, false, InboxRunning},
		"my approval":                {anorak_model.AgentTask{Status: agent.StatusNeedsYou, DriverID: me}, false, InboxNeedsYou},
		"someone else's approval":    {anorak_model.AgentTask{Status: agent.StatusNeedsYou, DriverID: other}, false, InboxRunning},
		"my plan":                    {anorak_model.AgentTask{Status: agent.StatusPlanReady, DriverID: me}, false, InboxNeedsYou},
		"someone else's plan":        {anorak_model.AgentTask{Status: agent.StatusPlanReady, DriverID: other}, false, InboxQuiet},
		"a question":                 {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me, Replies: []string{"Yes"}, RepliesLive: true}, false, InboxNeedsYou},
		"replies not shown yet":      {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me, Replies: []string{"Yes"}}, false, InboxQuiet},
		"a stalled review loop":      {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me, ReviewStalled: "rounds"}, false, InboxNeedsYou},
		"an open pull request":       {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me}, true, InboxReview},
		"a finished chat":            {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me}, false, InboxQuiet},
		"someone else's pull":        {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: other}, true, InboxQuiet},
		"a recent failure":           {anorak_model.AgentTask{Status: agent.StatusFailed, DriverID: me, StatusSince: recent}, false, InboxNeedsYou},
		"an old failure":             {anorak_model.AgentTask{Status: agent.StatusFailed, DriverID: me, StatusSince: old}, false, InboxQuiet},
		"someone else's failure":     {anorak_model.AgentTask{Status: agent.StatusFailed, DriverID: other, StatusSince: recent}, false, InboxQuiet},
		"stopped":                    {anorak_model.AgentTask{Status: agent.StatusStopped, DriverID: me}, false, InboxQuiet},
		"stopped, a message held":    {anorak_model.AgentTask{Status: agent.StatusStopped, DriverID: me, QueuedID: "q"}, false, InboxNeedsYou},
		"old failure, one held":      {anorak_model.AgentTask{Status: agent.StatusFailed, DriverID: me, StatusSince: old, QueuedID: "q"}, false, InboxNeedsYou},
		"someone else's held":        {anorak_model.AgentTask{Status: agent.StatusStopped, DriverID: other, QueuedID: "q"}, false, InboxQuiet},
		"running, a message waiting": {anorak_model.AgentTask{Status: agent.StatusRunning, DriverID: me, QueuedID: "q"}, false, InboxRunning},
		"a question waits for weeks": {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me, Replies: []string{"Yes"}, RepliesLive: true, StatusSince: old}, false, InboxNeedsYou},
	} {
		assert.Equal(t, c.want, inboxGroup(&c.task, me, c.pull, now), name)
	}
}

// TestOpenTasksByRepo: Home's picker counts the running tasks, anyone's but no node's, and its order takes the open
// tasks' latest change; the task list finds an idle task's open pull request, and none for a merged one.
func TestOpenTasksByRepo(t *testing.T) {
	f := newAgentsFixture(t)
	now := time.Now()
	add := func(index int64, task anorak_model.AgentTask) *anorak_model.AgentTask {
		task.OwnerID, task.RepoID, task.Index, task.Phase, task.CreatorID, task.Engine = f.repo.OwnerID, f.repo.ID, index, agent.PhasePlan, f.user.ID, "claude"
		task.DriverID = cmp.Or(task.DriverID, f.user.ID)
		require.NoError(t, db.Insert(f.ctx, &task))
		_, err := db.GetEngine(f.ctx).Table(&task).ID(task.ID).NoAutoTime().Update(map[string]any{"updated_unix": now.Add(-time.Duration(index) * time.Hour).Unix()})
		require.NoError(t, err)
		return &task
	}
	add(1, anorak_model.AgentTask{Title: "running", Status: agent.StatusRunning, DriverID: 5})
	add(2, anorak_model.AgentTask{Title: "queued", Status: agent.StatusQueued})
	review := add(3, anorak_model.AgentTask{Title: "to review", Status: agent.StatusIdle, PRIndex: 3})
	merged := add(4, anorak_model.AgentTask{Title: "merged", Status: agent.StatusIdle, PRIndex: 2})
	add(5, anorak_model.AgentTask{Title: "node", Status: agent.StatusRunning, NodeRunID: 7})
	running, updated, err := openTasksByRepo(f.ctx, []int64{f.repo.ID})
	require.NoError(t, err)
	assert.Equal(t, 2, running[f.repo.ID], "no node task")
	assert.Equal(t, timeutil.TimeStamp(now.Add(-time.Hour).Unix()), updated[f.repo.ID])
	pulls := TaskPulls(f.ctx, []*anorak_model.AgentTask{review, merged}, f.user.ID, map[int64]*repo_model.Repository{f.repo.ID: f.repo}, map[int64]bool{f.repo.ID: true})
	require.Contains(t, pulls, review.ID)
	assert.Equal(t, "/user2/repo1/pulls/3", pulls[review.ID].Link)
	assert.NotContains(t, pulls, merged.ID)
}

// TestInboxFailReasonProjectsAndBackfills: a failed turn's reason reaches the row, and comes back from the journal.
func TestInboxFailReasonProjectsAndBackfills(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	turn := f.task(index).TurnID
	attempt, gen := f.lease(index)
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindTurnFailed, turn, agent.TurnFailed{Reason: "engine_failed"}),
	})
	require.NoError(t, err)
	task := f.task(index)
	assert.Equal(t, agent.StatusFailed, task.Status)
	assert.Equal(t, "engine_failed", task.FailReason)

	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols(inboxCols...).Update(&anorak_model.AgentTask{})
	require.NoError(t, err)
	inboxBackfillCursor.Store(0)
	require.NoError(t, BackfillAgentInbox(f.ctx))
	assert.Equal(t, "engine_failed", f.task(index).FailReason)
}

func TestLocalDiffCacheDropsExpiredFirst(t *testing.T) {
	c := &localDiffCache{entries: map[string]localDiff{}}
	for i := range inboxLocalDiffs - 1 {
		c.entries[strconv.Itoa(i)] = localDiff{value: "1,1", expires: time.Now().Add(time.Hour)}
	}
	c.entries["old"] = localDiff{value: "2,2", expires: time.Now().Add(-time.Second)}
	require.NoError(t, c.Put("new", "3,3", 60))
	assert.Len(t, c.entries, inboxLocalDiffs, "the expired one made room")
	for i := range inboxLocalDiffs - 1 {
		_, has := c.Get(strconv.Itoa(i))
		assert.True(t, has, "no live one was dropped")
	}
}
