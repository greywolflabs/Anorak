// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHistorySummarized: a host listing the extension gets the summary's model on its lease, and its main turn writes
// one summary per to_seq of events before the turn's start, under the event ID of that to_seq; a retry is acknowledged
// and another text for the same to_seq is refused as exists. An older host, bad seqs, IDs or texts, and review and node
// turns are refused.
func TestHistorySummarized(t *testing.T) {
	f := newAgentsFixture(t)
	host := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	assert.Nil(t, lease.HistorySummary, "an older host")
	turn, has, err := anorak_model.GetAgentTurn(f.ctx, lease.Turn)
	require.NoError(t, err)
	require.True(t, has)
	ingest := func(e RunnerEvent) ([]RunnerAck, error) {
		return IngestRunnerBatch(f.ctx, f.repo, index, host.ID, lease.Attempt, lease.Gen, []RunnerEvent{e})
	}
	summary := func(text string, from, to int64) RunnerEvent {
		e := runnerEvent(agent.KindHistorySummarized, lease.Turn, agent.HistorySummarized{Text: text, FromSeq: from, ToSeq: to, FromTurn: 1, ToTurn: 1, Engine: "claude", Model: "claude-sonnet-5-5"})
		e.ID = agent.HistorySummaryID(index, to)
		return e
	}
	_, err = ingest(summary("The person asked for dark mode.", 1, 1))
	assertAgentErr(t, err, "invalid")

	host.Capabilities.Extensions = append(host.Capabilities.Extensions, agent.ExtensionHistorySummary)
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
	require.NoError(t, err)
	for name, e := range map[string]RunnerEvent{
		"through the turn's start": summary("x", 1, turn.Seq),
		"from no event":            summary("x", 0, 1),
		"backwards":                summary("x", 2, 1),
		"another ID":               runnerEvent(agent.KindHistorySummarized, lease.Turn, agent.HistorySummarized{Text: "x", FromSeq: 1, ToSeq: 1, Engine: "claude", Model: "m"}),
		"an empty text":            summary(" ", 1, 1),
		"a text past the bound":    summary(strings.Repeat("x", agent.MaxHistorySummary+1), 1, 1),
	} {
		_, err := ingest(e)
		assertAgentErr(t, err, "invalid")
		_ = name
	}

	before := turn.Mode
	for _, mode := range []agent.Phase{agent.PhaseReview, agent.PhaseNode} {
		turn.Mode = mode
		_, err = db.GetEngine(f.ctx).ID(turn.ID).Cols("mode").Update(turn)
		require.NoError(t, err)
		_, err = ingest(summary("x", 1, 1))
		var ae *AgentError
		require.ErrorAs(t, err, &ae)
		assert.Contains(t, ae.Msg, "only a main or fix turn", mode)
	}
	turn.Mode = before
	_, err = db.GetEngine(f.ctx).ID(turn.ID).Cols("mode").Update(turn)
	require.NoError(t, err)

	written := summary("The person asked for dark mode.", 1, 1)
	acks, err := ingest(written)
	require.NoError(t, err)
	again, err := ingest(written)
	require.NoError(t, err)
	assert.Equal(t, acks, again, "a retry is acknowledged")
	_, err = ingest(summary("Another summary of the same turns.", 1, 1))
	assertAgentErr(t, err, "exists")
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, acks[0].Seq-1, 1)
	require.NoError(t, err)
	var d agent.HistorySummarized
	require.NoError(t, json.Unmarshal(events[0].Data, &d))
	assert.Equal(t, "The person asked for dark mode.", d.Text)
	assert.Equal(t, agent.ActorRunner, events[0].Actor.Type)

	f.must(0, AgentCommand{Op: OpCreate, Title: "Another", BaseBranch: "master", Engine: "claude", Model: "opus", Text: "plan it"})
	next, err := DispatchAgentTurn(f.ctx, host)
	require.NoError(t, err)
	assert.Equal(t, &agent.HistorySummaryLease{Model: "claude-sonnet-5-5", Effort: "medium"}, next.HistorySummary)
}

// TestLeaseConversationPublicView: the conversation a summary reads is the journal's: the owner's memory, their own
// Drive, their connected services and their account's context stay hidden though the turn is theirs, and come back in
// the conversation the turn itself starts from.
func TestLeaseConversationPublicView(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, f.user.ID, anorak_model.AgentPolicyWriters))
	host := fixtureRunner(t, f)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, host.ID, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "m", Tool: agent.MCPMemoryTool, Input: json.Value(`{"action":"add","note":"user","content":"sentinel-memory"}`)}),
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "d", Tool: "mcp__anorak__docs_read", Input: json.Value(`{"scope":"mine","path":"notes/sentinel-drive.md"}`)}),
		runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "d", Status: agent.ToolOK, Output: agent.DriveMineReference + `{"parts":[{"text":"sentinel-drive-text"}]}`}),
		runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "p", Tool: "mcp__anorak__my_slack__search", Input: json.Value(`{"query":"sentinel-slack"}`)}),
		runnerEvent(agent.KindContextLoaded, turn, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "sentinel-skill", Scope: agent.ContextScopeUser}}}),
		runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{}),
	})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpMessage, Mode: agent.PhasePlan, Text: "go on", AfterSeq: f.task(index).HeadSeq})
	attempt, gen = f.lease(index)

	read := func(public bool) string {
		t.Helper()
		var events []agent.Envelope
		for after := int64(0); ; {
			page, err := AgentLeaseConversation(f.ctx, host, attempt, gen, after, 0, public)
			require.NoError(t, err)
			events = append(events, page.Events...)
			if after = page.Next; after == 0 {
				break
			}
		}
		b, _ := json.Marshal(events)
		return string(b)
	}
	private, public := read(false), read(true)
	for _, s := range []string{"sentinel-memory", "sentinel-drive", "sentinel-drive-text", "sentinel-slack", "sentinel-skill"} {
		assert.Contains(t, private, s, "the turn's own")
		assert.NotContains(t, public, s, "the journal's")
	}
	assert.Contains(t, public, "go on")
}
