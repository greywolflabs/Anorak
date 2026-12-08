// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	system_model "gitea.dev/models/system"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReportJournalMemory: the report names a task whose journal holds memory as written before it was kept out, and
// leaves out one whose memory reached the journal hidden.
func TestReportJournalMemory(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance), new(system_model.Notice)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, f.user.ID, anorak_model.AgentPolicyWriters))
	call := func(id string) json.Value {
		b, _ := json.Marshal(agent.ToolCall{CallID: id, Tool: agent.MCPMemoryTool, Title: "memory", Input: json.Value(`{"action":"add","note":"user","content":"TJ works at Example Corp."}`)})
		return b
	}
	result := func(id string) json.Value {
		b, _ := json.Marshal(agent.ToolResult{CallID: id, Status: agent.ToolOK, Output: `{"changed":true,"entries":["TJ works at Example Corp."],"gauge":"USER 2% — 26/1,375"}`})
		return b
	}

	old := f.create()
	attempt, gen := f.lease(old)
	turn := f.task(old).TurnID
	_, err := appendAgentTask(f.ctx, f.repo, old, func(*anorak_model.AgentTask) (*writePlan, error) { // as journals were written before
		events := []agent.Envelope{
			{Kind: agent.KindToolCall, Turn: turn, Attempt: attempt, Gen: gen, Actor: agent.Actor{Type: agent.ActorAgent}, Data: call("m")},
			{Kind: agent.KindToolResult, Turn: turn, Attempt: attempt, Gen: gen, Actor: agent.Actor{Type: agent.ActorAgent}, Data: result("m")},
		}
		for i := range events {
			events[i].ID = newAgentID()
			events[i].Received = receivedDigest(&RunnerEvent{ID: events[i].ID, Kind: events[i].Kind, Turn: turn, Data: events[i].Data})
		}
		return &writePlan{events: events}, nil
	})
	require.NoError(t, err)

	hidden := f.create()
	attempt, gen = f.lease(hidden)
	turn = f.task(hidden).TurnID
	_, err = IngestRunnerBatch(f.ctx, f.repo, hidden, 1, attempt, gen, []RunnerEvent{
		{ID: newAgentID(), Kind: agent.KindToolCall, Turn: turn, Data: call("m")},
		{ID: newAgentID(), Kind: agent.KindToolResult, Turn: turn, Data: result("m")},
	})
	require.NoError(t, err)

	require.NoError(t, ReportJournalMemory(f.ctx))
	notices, err := system_model.Notices(f.ctx, 1, 10)
	require.NoError(t, err)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0].Description, "user2/repo1 (public): tasks #1, memory events 2;")
	assert.NotContains(t, notices[0].Description, "#2")

	task := *f.task(old)
	task.HeadSeq += 3 // a journal that ends before its head, as a damaged one reads
	n, err := taskJournalMemory(f.ctx, f.resolved(), &task)
	assert.ErrorIs(t, err, errJournalCutShort)
	assert.Equal(t, 2, n, "what it could read still counts")
}

func TestJournalHoldsMemory(t *testing.T) {
	ev := func(kind agent.Kind, attempt string, data any) agent.Envelope {
		b, _ := json.Marshal(data)
		return agent.Envelope{Kind: kind, Attempt: attempt, Data: b}
	}
	hidden := func(e agent.Envelope) agent.Envelope {
		hideMemory(&e)
		return e
	}
	answer := `{"changed":true,"entries":["TJ works at Example Corp."],"gauge":"USER 2% — 26/1,375"}`
	call := ev(agent.KindToolCall, "a", agent.ToolCall{CallID: "m", Tool: agent.MCPMemoryTool, Input: json.Value(`{"action":"add","note":"user","content":"x"}`)})
	result := ev(agent.KindToolResult, "a", agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: "result:\n" + answer}) // wrapped: only its call tells
	reviewed := ev(agent.KindMemoryReviewed, "", agent.MemoryReviewed{Note: "user", Action: "add", Entry: "x"})
	for _, c := range []struct {
		name string
		e    agent.Envelope
		want bool
	}{
		{"a call", call, true},
		{"a hidden call", hidden(call), false},
		{"a call as Codex names it", ev(agent.KindToolCall, "a", agent.ToolCall{CallID: "k", Tool: agent.MemoryTool, Input: json.Value(`{"action":"read","note":"user","repo":"user2/secret"}`)}), true},
		{"its result", result, true},
		{"its hidden result", hidden(ev(agent.KindToolResult, "a", agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: answer})), false},
		{"a wrapped answer of another attempt's call", ev(agent.KindToolResult, "b", agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: "result:\n" + answer}), false},
		{"an answer whose call was never seen", ev(agent.KindToolResult, "b", agent.ToolResult{CallID: "z", Status: agent.ToolOK, Output: answer}), true},
		{"another tool's result that reads like memory", ev(agent.KindToolResult, "a", agent.ToolResult{CallID: "b", Status: agent.ToolOK, Output: "MEMORY 67% — 1,474/2,200"}), false},
		{"a review's change", reviewed, true},
		{"a hidden review's change", hidden(reviewed), false},
	} {
		calls := map[string]bool{}
		journalHoldsMemory(&call, calls) // the call comes first in its journal
		assert.Equal(t, c.want, journalHoldsMemory(&c.e, calls), c.name)
	}
}

func TestJournalMemoryNotice(t *testing.T) {
	assert.Equal(t, "No Anorak task journal holds the instance owner's memory.", journalMemoryNotice(nil, nil))
	assert.Equal(t, "None of the Anorak task journals read holds the instance owner's memory. Not read in full: user2/repo1 #3 (damaged).", journalMemoryNotice(nil, []string{"user2/repo1 #3 (damaged)"}))
	tasks := make([]int64, maxMemoryTasksListed+1)
	for i := range tasks {
		tasks[i] = int64(i + 1)
	}
	notice := journalMemoryNotice([]journalMemoryRepo{{name: "user2/repo1", readers: readersSignedIn, tasks: tasks, events: 30}}, nil)
	assert.Contains(t, notice, "user2/repo1 (signed-in users): tasks #1,")
	assert.Contains(t, notice, "#20, and 1 more, memory events 30;")
}
