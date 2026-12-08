// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"
	"unicode/utf8"

	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAgentTaskSnapshot: an attempt's lease carries the repo's other tasks as it was granted, unfinished ones first,
// never its own; while its lease holds, it looks the tasks up page by page and reads another's conversation without its
// comments.
func TestAgentTaskSnapshot(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	stopped := f.create()
	f.must(stopped, AgentCommand{Op: OpComment, Text: "a reader's note"})
	f.must(stopped, AgentCommand{Op: OpStop})
	closed := f.must(0, AgentCommand{Op: OpCreate, Title: strings.Repeat("long title ", 40), BaseBranch: "master", Engine: "claude", Model: "opus", Text: "x"}).Index
	f.must(closed, AgentCommand{Op: OpClose})
	self := f.create()

	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	require.Equal(t, self, lease.Task)
	require.NotNil(t, lease.Tasks)
	require.Len(t, lease.Tasks.Tasks, 2, "not its own")
	assert.Equal(t, stopped, lease.Tasks.Tasks[0].Index, "unfinished first")
	assert.Equal(t, agent.StatusStopped, lease.Tasks.Tasks[0].Status)
	assert.Equal(t, f.user.Name, lease.Tasks.Tasks[0].Driver)
	assert.Equal(t, closed, lease.Tasks.Tasks[1].Index)
	assert.LessOrEqual(t, len(lease.Tasks.Tasks[1].Title), snapshotTitleMax)
	assert.True(t, strings.HasSuffix(lease.Tasks.Tasks[1].Title, agent.CutMarker), "a long title is cut, and says so")
	assert.Zero(t, lease.Tasks.LeftOut)
	again, err := leaseOf(f.ctx, f.repo, lease.Attempt, lease.Gen, lease.ExpiresAt, lease.Author)
	require.NoError(t, err)
	assert.Equal(t, lease.Tasks, again.Tasks, "the attempt keeps the snapshot it was granted with")

	page, err := AgentLeaseTasks(f.ctx, host, lease.Attempt, lease.Gen, 0, 1)
	require.NoError(t, err)
	require.Len(t, page.Tasks, 1)
	assert.Equal(t, closed, page.Tasks[0].Index, "newest first")
	assert.Equal(t, closed, page.Next)
	page, err = AgentLeaseTasks(f.ctx, host, lease.Attempt, lease.Gen, page.Next, 1)
	require.NoError(t, err)
	require.Len(t, page.Tasks, 1)
	assert.Equal(t, stopped, page.Tasks[0].Index)
	assert.Zero(t, page.Next)

	conv, err := AgentLeaseTaskConversation(f.ctx, host, lease.Attempt, lease.Gen, stopped, 0, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, f.task(stopped).HeadSeq, conv.Head)
	var kinds []agent.Kind
	for _, e := range conv.Events {
		kinds = append(kinds, e.Kind)
	}
	assert.Contains(t, kinds, agent.KindTaskCreated)
	assert.Contains(t, kinds, agent.KindTaskStopped)
	assert.NotContains(t, kinds, agent.KindComment)
	pinned, err := AgentLeaseTaskConversation(f.ctx, host, lease.Attempt, lease.Gen, stopped, 1, 0, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(1), pinned.Head)
	require.Len(t, pinned.Events, 1, "read as of the head given")
	assert.Equal(t, agent.KindTaskCreated, pinned.Events[0].Kind)
	own, err := AgentLeaseTaskConversation(f.ctx, host, lease.Attempt, lease.Gen, self, 0, 0, 0)
	require.NoError(t, err, "its own earlier turns, which a long task's replay leaves out")
	require.NotEmpty(t, own.Events)
	assert.Equal(t, agent.KindTaskCreated, own.Events[0].Kind)
	_, err = AgentLeaseTaskConversation(f.ctx, host, lease.Attempt, lease.Gen, 99, 0, 0, 0)
	assertAgentErr(t, err, "not_found")

	other := *host
	other.ID = 99
	_, err = AgentLeaseTasks(f.ctx, &other, lease.Attempt, lease.Gen, 0, 0)
	assertAgentErr(t, err, "fenced")
	_, err = AgentLeaseTasks(f.ctx, host, lease.Attempt, lease.Gen+1, 0, 0)
	assertAgentErr(t, err, "fenced")
}

func TestCutTaskText(t *testing.T) {
	assert.Equal(t, "short", cut("short", 16))
	cutted := cut(strings.Repeat("é", 20), 16) // two bytes each
	assert.LessOrEqual(t, len(cutted), 16)
	assert.True(t, utf8.ValidString(cutted), "cut on a character's boundary")
	assert.True(t, strings.HasSuffix(cutted, agent.CutMarker))
}
