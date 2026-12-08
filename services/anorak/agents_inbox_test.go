// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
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
		"a question waits for weeks": {anorak_model.AgentTask{Status: agent.StatusIdle, DriverID: me, Replies: []string{"Yes"}, RepliesLive: true, StatusSince: old}, false, InboxNeedsYou},
	} {
		assert.Equal(t, c.want, inboxGroup(&c.task, me, c.pull, now), name)
	}
}

// TestAgentInboxReads: the actionable tasks come whole, however old, and Quiet is capped.
func TestAgentInboxReads(t *testing.T) {
	f := newAgentsFixture(t)
	now := time.Now()
	add := func(index int64, task anorak_model.AgentTask) {
		task.OwnerID, task.RepoID, task.Index, task.Phase, task.CreatorID, task.Engine = f.repo.OwnerID, f.repo.ID, index, agent.PhasePlan, f.user.ID, "claude"
		if task.DriverID == 0 {
			task.DriverID = f.user.ID
		}
		require.NoError(t, db.Insert(f.ctx, &task))
		_, err := db.GetEngine(f.ctx).Table(&task).ID(task.ID).Update(map[string]any{"updated_unix": now.Add(-time.Duration(index) * time.Hour).Unix()})
		require.NoError(t, err)
	}
	add(1, anorak_model.AgentTask{Title: "old question", Status: agent.StatusIdle, Replies: []string{"Yes"}, RepliesLive: true})
	add(2, anorak_model.AgentTask{Title: "recent failure", Status: agent.StatusFailed, FailReason: "engine_failed", StatusSince: timeutil.TimeStamp(now.Add(-time.Hour).Unix())})
	add(3, anorak_model.AgentTask{Title: "running", Status: agent.StatusRunning, DriverID: 5})
	// repo1's pull request 3 is open and 2 merged: the merged one's task is read as actionable but sorts as Quiet
	add(4, anorak_model.AgentTask{Title: "to review", Status: agent.StatusIdle, PRIndex: 3})
	add(5, anorak_model.AgentTask{Title: "merged", Status: agent.StatusIdle, PRIndex: 2, StatusSince: timeutil.TimeStamp(now.Add(-30 * 24 * time.Hour).Unix())})
	for i := range int64(inboxQuietRows + 2) {
		add(10+i, anorak_model.AgentTask{Title: "chat", Status: agent.StatusIdle, StatusSince: timeutil.TimeStamp(now.Add(-time.Duration(i) * time.Hour).Unix())})
	}
	add(6, anorak_model.AgentTask{Title: "node", Status: agent.StatusRunning, NodeRunID: 7})
	add(7, anorak_model.AgentTask{Title: "quiet node", Status: agent.StatusIdle, NodeRunID: 7, StatusSince: timeutil.TimeStamp(now.Unix())})
	add(8, anorak_model.AgentTask{Title: "old failure", Status: agent.StatusFailed, StatusSince: timeutil.TimeStamp(now.Add(-4 * 24 * time.Hour).Unix())})
	add(9, anorak_model.AgentTask{Title: "empty replies", Status: agent.StatusIdle, Replies: []string{}, RepliesSeq: 1, RepliesLive: true})
	repos := map[int64]*repo_model.Repository{f.repo.ID: f.repo}
	inbox, err := readAgentInbox(f.ctx, f.user, repos, map[int64]bool{f.repo.ID: true}, map[int64]bool{}, now)
	require.NoError(t, err)
	titles := func(g InboxGroup) (out []string) {
		for _, r := range inbox.Groups[g] {
			out = append(out, r.Task.Title)
		}
		return out
	}
	assert.ElementsMatch(t, []string{"old question", "recent failure"}, titles(InboxNeedsYou))
	count, err := anorak_model.CountAgentTasksNeedingDriver(f.ctx, f.repo.ID, f.user.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 2, count, "the AI tab counts the same tasks")
	assert.Equal(t, []string{"running"}, titles(InboxRunning), "no node task, also not counted")
	require.Equal(t, []string{"to review"}, titles(InboxReview))
	assert.Equal(t, "/user2/repo1/pulls/3", inbox.Groups[InboxReview][0].Pull.Link)
	pull := inbox.Groups[InboxReview][0].Pull
	assert.True(t, pull.HasDiff, "its merge base...head counts")
	assert.Equal(t, [2]int{4, 2}, [2]int{pull.Additions, pull.Deletions}, "branch2 against its merge base")
	assert.False(t, inbox.Groups[InboxRunning][0].Manages, "someone else's task in a repo the doer doesn't administer")
	assert.Len(t, inbox.Groups[InboxQuiet], inboxQuietRows, "the cap holds for Quiet rows the actionable read found")
	assert.True(t, inbox.QuietMore)
	assert.NotContains(t, titles(InboxQuiet), "merged", "the oldest falls past the cap")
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
