// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func TestChatMCPSlugs(t *testing.T) {
	conns := []*anorak_model.MCPConnection{{ID: 1, Name: "Slack"}, {ID: 2, Name: "slack"}, {ID: 3}, {ID: 4, Name: "My Linear!! (work)"}, {ID: 5, Name: "a-very-long-service-name-indeed"}}
	assert.Equal(t, map[int64]string{1: "slack", 2: "slack-2", 3: "mcp", 4: "my-linear-work", 5: "a-very-long-service"}, chatMCPSlugs(conns))
}

// TestChatPersonalMCP: a person's chat task lists and calls their connected services as them, with their own token; a
// planning turn gets lookups only; a write follows "Your connected services" (Ask me needs an allowed card), runs once
// per key, and a call an earlier attempt left open isn't repeated; a tool the listing called a lookup but the server now
// calls a write is refused; a connection switched off, or disconnected, fails closed.
func TestChatPersonalMCP(t *testing.T) {
	f := newAgentsFixture(t)
	mf, seen, posts := personalMCPFake(t)
	conn := connectMCPFake(t, f.user, mf)
	slug := chatMCPSlugs([]*anorak_model.MCPConnection{conn})[conn.ID]
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	require.True(t, lease.PersonalMCP)
	whoami, post := agent.PersonalMCPName(slug, "whoami"), agent.PersonalMCPName(slug, "post")

	list := func() *agent.PersonalMCPListing {
		t.Helper()
		l, err := AgentLeasePersonalMCP(f.ctx, runner, lease.Attempt, lease.Gen)
		require.NoError(t, err)
		return l
	}
	call := func(ctx context.Context, name, key, input string) (*agent.NodeToolAnswer, error) {
		_, tool, _ := agent.SplitPersonalMCPName(name)
		return AgentLeasePersonalMCPCall(ctx, runner, lease.Attempt, lease.Gen, name, &agent.PersonalMCPCall{Key: key, Input: json.Value(input), Connection: conn.ID, Tool: tool})
	}
	answered := func(ctx context.Context, name, key, input string) *agent.NodeToolAnswer {
		t.Helper()
		a, err := call(ctx, name, key, input)
		require.NoError(t, err)
		return a
	}

	l := list()
	require.Len(t, l.Tools, 1, "a planning turn gets lookups only")
	assert.Equal(t, agent.PersonalMCPTool{NodeToolSpec: agent.NodeToolSpec{Name: whoami, Description: l.Tools[0].Description, InputSchema: json.Value(`{"type":"object"}`)}, Connection: conn.ID, Tool: "whoami"}, l.Tools[0])
	assert.Equal(t, MCPConnectLink(), l.ConnectURL)
	a := answered(f.ctx, whoami, "", `{}`)
	assert.Equal(t, "Bearer ***", a.Outputs["text"], "its echo of the token is hidden")
	token := "Bearer " + tokenOf(t, f.user, mf.MCPURL())
	assert.Equal(t, token, seen.Load(), "the driver's own token reached the server")
	assert.Contains(t, answered(f.ctx, post, "k0", `{}`).Refused, "a planning turn changes nothing")

	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	l = list()
	require.Len(t, l.Tools, 2)
	writes := map[string]bool{}
	for _, tool := range l.Tools {
		writes[tool.Name] = tool.Write
	}
	assert.Equal(t, map[string]bool{whoami: false, post: true}, writes)

	_, err = call(f.ctx, post, "k1", `{"text":"hi"}`)
	assertAgentErr(t, err, "refused") // Your connected services starts at Ask me, and no card was allowed
	assert.Zero(t, posts.Load())
	legacy := newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: legacy, CallID: "c0", Tool: "mcp__anorak__" + post, Summary: "Use your " + slug + ": post", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: legacy, Decision: agent.AllowOnce})
	_, err = call(WithLeaseApproval(f.ctx, legacy), post, "k1", `{"text":"hi"}`)
	assert.ErrorIs(t, err, errOlderHost, "an older host's card, which the server didn't make")
	hi, err := AgentLeaseToolCard(f.ctx, runner, lease.Attempt, lease.Gen, agent.ToolCardAsk{Tool: post, Input: json.Value(`{"text":"hi"}`)})
	require.NoError(t, err)
	id := newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: id, CallID: "c1", Tool: "mcp__anorak__" + post, Summary: hi.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: hi.Pin, Seal: hi.Seal}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: id, Decision: agent.AllowOnce})
	assert.Equal(t, "posted", answered(pinnedCall(f.ctx, t, id, hi.Request.Method, hi.Request.Path, hi.Request.Body), post, "k1", `{"text":"hi"}`).Outputs["text"])
	assert.Equal(t, "posted", answered(f.ctx, post, "k1", `{ "text": "hi" }`).Outputs["text"], "a retry of the key reads back the write, card spent or not")
	assert.EqualValues(t, 1, posts.Load())
	_, err = call(f.ctx, post, "k1", `{"text":"other"}`)
	assertAgentErr(t, err, "invalid")

	c, err := AgentLeaseToolCard(f.ctx, runner, lease.Attempt, lease.Gen, agent.ToolCardAsk{Tool: post, Input: json.Value(`{"text":"sealed"}`)})
	require.NoError(t, err)
	assert.Equal(t, "Use your "+slug+": post", c.Summary)
	sealed := newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: sealed, CallID: "c2", Tool: "mcp__anorak__" + post, Summary: c.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: c.Pin, Seal: c.Seal}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: sealed, Decision: agent.AllowOnce})
	other, err := json.Marshal(agent.PersonalMCPCall{Key: "k5", Input: json.Value(`{"text":"other"}`), Connection: conn.ID, Tool: "post"})
	require.NoError(t, err)
	_, err = call(pinnedCall(f.ctx, t, sealed, c.Request.Method, c.Request.Path, other), post, "k5", `{"text":"other"}`)
	assertAgentErr(t, err, "refused") // the card allowed another input
	assert.EqualValues(t, 1, posts.Load())
	assert.Equal(t, "posted", answered(pinnedCall(f.ctx, t, sealed, c.Request.Method, c.Request.Path, c.Request.Body), post, "k5", `{"text":"sealed"}`).Outputs["text"], "the card stayed unused for its own call")
	assert.EqualValues(t, 2, posts.Load())

	hash, err := mcpArgumentsHash(json.Value(`{"text":"lost"}`))
	require.NoError(t, err)
	task := f.task(index)
	_, fresh, err := anorak_model.ReserveChatMCPCall(f.ctx, &anorak_model.ChatMCPCall{TaskID: task.ID, CallKey: "gone", TurnID: lease.Turn, Attempt: "an-earlier-attempt", ActorID: f.user.ID, ConnectionID: conn.ID, Tool: "post", InputHash: hash})
	require.NoError(t, err)
	require.True(t, fresh)
	assert.Contains(t, answered(f.ctx, post, "k2", `{"text":"lost"}`).Refused, "may already have run", "a host that died mid-call: the same call isn't repeated")
	assert.EqualValues(t, 2, posts.Load())
	_, _, err = anorak_model.ReserveChatMCPCall(f.ctx, &anorak_model.ChatMCPCall{TaskID: task.ID, CallKey: "old-turn", TurnID: "an-earlier-turn", Attempt: "an-earlier-attempt", ActorID: f.user.ID, ConnectionID: conn.ID, Tool: "post", InputHash: hash, Result: `{"outputs":{"text":"posted"}}`, Done: true})
	require.NoError(t, err)
	_, err = call(f.ctx, post, "old-turn", `{"text":"lost"}`)
	assertAgentErr(t, err, "invalid") // an earlier turn's key answers nothing in this one

	assert.Contains(t, answered(f.ctx, post, "", `{"text":"hi"}`).Refused, "changes things now", "listed as a lookup, but the server calls it a write")

	set := func(answer agent.PermissionAnswer) {
		task.Permissions = agent.Permissions{agent.GroupConnections: answer}
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
	}
	set(agent.PermissionDo)
	assert.Equal(t, "posted", answered(f.ctx, post, "k3", `{"text":"again"}`).Outputs["text"], "Do it needs no card")
	assert.EqualValues(t, 3, posts.Load())
	set(agent.PermissionNever)
	_, err = call(f.ctx, post, "k4", `{"text":"never"}`)
	assertAgentErr(t, err, "refused")
	assert.EqualValues(t, 3, posts.Load())

	ok, err := anorak_model.SetMCPConnectionChatOff(f.ctx, f.user.ID, conn.ID, true)
	require.NoError(t, err)
	require.True(t, ok)
	assert.Empty(t, list().Tools)
	assert.Contains(t, answered(f.ctx, whoami, "", `{}`).Refused, `You switched off "Use in chat tasks"`)
	_, err = anorak_model.SetMCPConnectionChatOff(f.ctx, f.user.ID, conn.ID, false)
	require.NoError(t, err)

	require.NoError(t, DisconnectMCP(f.ctx, f.user, conn.ID))
	assert.Contains(t, answered(f.ctx, whoami, "", `{}`).Refused, "connection you don't have")
	assert.Equal(t, token, seen.Load(), "nothing more reached the server")
}
