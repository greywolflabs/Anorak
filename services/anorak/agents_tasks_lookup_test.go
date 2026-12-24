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

// TestAgentLeaseTaskConversationSteps: read_task leaves a sub-agent's steps and their approvals out, as the main agent
// saw its turn, also on a page that starts after the step's call.
func TestAgentLeaseTaskConversationSteps(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	requestID := newAgentID()
	ask := runnerEvent(agent.KindApprovalRequested, turn, agent.ApprovalRequested{RequestID: requestID, CallID: "s2", Tool: "Bash", Summary: "ls", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Parent: "c1"})
	events := []RunnerEvent{
		subAgentCallEvent(turn, "c1", "", "Reader"),
		stepEvent(turn, "s1", "c1", "step one"),
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "m1", Tool: "Read", Title: "main read"}),
		resultEvent(turn, "s1", agent.ToolOK),
		stepEvent(turn, "s2", "c1", "step two"),
		ask,
		resultEvent(turn, "m1", agent.ToolOK),
		resultEvent(turn, "c1", agent.ToolOK),
	}
	f.ingest(index, attempt, gen, events...)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
	ids := func(page *agent.TaskConversationPage) []string {
		var out []string
		for _, e := range page.Events {
			out = append(out, e.ID)
		}
		return out
	}
	host := fixtureRunner(t, f)
	all, err := AgentLeaseTaskConversation(f.ctx, host, attempt, gen, index, 0, 0, 0)
	require.NoError(t, err)
	kept := ids(all)
	for _, i := range []int{0, 2, 6, 7} {
		assert.Contains(t, kept, events[i].ID, i)
	}
	for _, i := range []int{1, 3, 4, 5} {
		assert.NotContains(t, kept, events[i].ID, i)
	}

	journal, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	seq := map[string]int64{}
	for _, e := range journal {
		seq[e.ID] = e.Seq
	}
	s1Result, answered := seq[events[3].ID], journal[len(journal)-1]
	require.Positive(t, s1Result)
	require.Equal(t, agent.KindApprovalAnswered, answered.Kind)
	page, err := AgentLeaseTaskConversation(f.ctx, host, attempt, gen, index, 0, s1Result-1, 4)
	require.NoError(t, err)
	assert.Equal(t, []string{events[6].ID}, ids(page), "the step's result and approval whose calls were on an earlier page")
	page, err = AgentLeaseTaskConversation(f.ctx, host, attempt, gen, index, 0, answered.Seq-1, 1)
	require.NoError(t, err)
	assert.Empty(t, ids(page), "the person's answer to a step, which carries no turn")

	defer func(n int64) { stepPriming = n }(stepPriming)
	stepPriming = 2 // the sub-agent started before the events read again comes from the list of sub-agents
	page, err = AgentLeaseTaskConversation(f.ctx, host, attempt, gen, index, 0, seq[events[4].ID]-1, 1)
	require.NoError(t, err)
	assert.Empty(t, ids(page), "a step on a page far from its sub-agent's call")
}
