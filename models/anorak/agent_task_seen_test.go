// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	"gitea.dev/models/db"
	"gitea.dev/models/unittest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func TestAgentTaskSeen(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()

	tasks := []*AgentTask{
		{OwnerID: 2, RepoID: 1, Index: 1, DriverID: 2, HeadSeq: 9, NoticeSeq: 8, Status: "idle", Phase: "plan"},                 // unread
		{OwnerID: 2, RepoID: 1, Index: 2, DriverID: 2, HeadSeq: 4, Status: "idle", Phase: "plan"},                               // nothing happened
		{OwnerID: 2, RepoID: 3, Index: 1, DriverID: 2, HeadSeq: 6, NoticeSeq: 6, Status: "idle", Phase: "plan", Archived: true}, // unread, archived
		{OwnerID: 2, RepoID: 3, Index: 2, DriverID: 5, HeadSeq: 6, NoticeSeq: 6, Status: "idle", Phase: "plan"},                 // someone else's
	}
	for _, task := range tasks {
		require.NoError(t, db.Insert(ctx, task))
	}
	unread, err := AgentTasksUnread(ctx, 2, tasks)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{tasks[0].ID: true, tasks[2].ID: true}, unread, "only the tasks they drive")
	repos, err := UnreadAgentRepos(ctx, 2, []int64{1, 3}, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{1: true}, repos, "an archived task doesn't show")
	repos, err = UnreadAgentRepos(ctx, 2, []int64{1, 3}, 1, 1)
	require.NoError(t, err)
	assert.Empty(t, repos, "nor the one open on the page")

	cleared, err := MarkAgentTaskSeen(ctx, 2, tasks[0], 7)
	require.NoError(t, err)
	assert.False(t, cleared, "seen before its latest activity")
	cleared, err = MarkAgentTaskSeen(ctx, 2, tasks[0], 99)
	require.NoError(t, err)
	assert.True(t, cleared, "up to the head, never past it")
	cleared, err = MarkAgentTaskSeen(ctx, 2, tasks[0], 3)
	require.NoError(t, err)
	assert.False(t, cleared)
	seen, has, err := db.Get[AgentTaskSeen](ctx, builder.Eq{"user_id": 2, "repo_id": 1, "task_index": 1})
	require.NoError(t, err)
	require.True(t, has)
	assert.EqualValues(t, 9, seen.Seq, "never back")
	unread, err = AgentTasksUnread(ctx, 2, tasks)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{tasks[2].ID: true}, unread)

	tasks[0].NoticeSeq, tasks[0].HeadSeq = 10, 10 // the agent answered again
	_, err = db.GetEngine(ctx).ID(tasks[0].ID).Cols("notice_seq", "head_seq").Update(tasks[0])
	require.NoError(t, err)
	repos, err = UnreadAgentRepos(ctx, 2, []int64{1, 3}, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, map[int64]bool{1: true}, repos)

	_, err = DeleteAgentTaskRows(ctx, tasks[0])
	require.NoError(t, err)
	n, err := db.GetEngine(ctx).Count(new(AgentTaskSeen))
	require.NoError(t, err)
	assert.Zero(t, n, "gone with its task")
}
