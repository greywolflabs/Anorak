// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strings"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMemoryHider: memory an old journal still holds shows to the instance owner, whose it was then; anyone else sees a
// memory call's note and action, its answer's usage and a review's change without the entries, other tools' calls and
// results as they are.
func TestMemoryHider(t *testing.T) {
	ev := func(kind agent.Kind, data any) agent.Envelope {
		b, _ := json.Marshal(data)
		return agent.Envelope{Kind: kind, Data: b}
	}
	answer := `{"changed":true,"entries":["TJ works at Example Corp."],"gauge":"USER 2% — 26/1,375","commit":"4b825dc642cb6eb9a060e54bf8d69288fbee4904"}`
	events := func() []agent.Envelope {
		return []agent.Envelope{
			ev(agent.KindToolCall, agent.ToolCall{CallID: "m", Tool: agent.MCPMemoryTool, Title: "memory", Input: json.Value(`{"action":"add","note":"user","content":"TJ works at Example Corp."}`)}),
			ev(agent.KindToolResult, agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: answer}),
			ev(agent.KindToolCall, agent.ToolCall{CallID: "c", Tool: agent.MemoryTool, Input: json.Value(`{"action":"remove","note":"repo","old_text":"secret plan"}`)}),
			ev(agent.KindMemoryReviewed, agent.MemoryReviewed{Note: "user", Action: "replace", Entry: "new", Match: "old", Commit: "4b825dc642cb6eb9a060e54bf8d69288fbee4904"}),
			ev(agent.KindToolCall, agent.ToolCall{CallID: "b", Tool: "Bash", Input: json.Value(`{"command":"ls"}`)}),
			ev(agent.KindToolResult, agent.ToolResult{CallID: "b", Status: agent.ToolOK, Output: "README.md"}),
		}
	}
	ctx := t.Context()
	owner := events()
	require.NoError(t, MemoryHider{}.Events(ctx, owner))
	assert.Equal(t, events(), owner, "the instance owner sees it all")

	hidden := events()
	require.NoError(t, MemoryHider{legacy: true}.Events(ctx, hidden))
	data := func(i int) string { return string(hidden[i].Data) }
	assert.NotContains(t, data(0), "Example Corp")
	assert.Contains(t, data(0), `"input":{"action":"add","note":"user"}`)
	assert.NotContains(t, data(1), "Example Corp")
	assert.NotContains(t, data(1), "4b825dc6", "nor the change's commit")
	assert.Contains(t, data(1), `USER 2% — 26/1,375`)
	assert.NotContains(t, data(2), "secret plan")
	assert.JSONEq(t, `{"note":"user","action":"replace"}`, data(3))
	assert.Equal(t, events()[4:], hidden[4:], "other tools as they are")

	wrapped := []agent.Envelope{ev(agent.KindToolResult, agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: "result:\n" + answer})}
	require.NoError(t, MemoryHider{legacy: true}.Events(ctx, wrapped))
	assert.NotContains(t, string(wrapped[0].Data), "Example Corp", "an answer an engine wrapped is blanked")
	escaped, _ := json.Marshal(map[string]string{"text": answer})
	ascii := `{"changed":true,"entries":["TJ works at Example Corp."],"gauge":"USER 2% \u2014 26/1,375"}`
	for _, out := range []string{string(escaped), ascii} {
		e := []agent.Envelope{ev(agent.KindToolResult, agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: out})}
		require.NoError(t, MemoryHider{legacy: true}.Events(ctx, e))
		assert.NotContains(t, string(e[0].Data), "Example Corp", out)
	}
	refused := []agent.Envelope{ev(agent.KindToolResult, agent.ToolResult{CallID: "m", Status: agent.ToolError, Output: "the entry holds what looks like a secret"})}
	require.NoError(t, MemoryHider{legacy: true}.Events(ctx, refused))
	assert.Contains(t, string(refused[0].Data), "looks like a secret", "a refusal holds no entry")

	for _, e := range events()[1:4] {
		live, _ := json.Marshal(e)
		hiddenLive := string(MemoryHider{legacy: true}.Payload(ctx, live))
		assert.NotContains(t, hiddenLive, "Example Corp")
		assert.NotContains(t, hiddenLive, "secret plan")
		assert.NotContains(t, hiddenLive, `"entry"`)
	}
	live, _ := json.Marshal(events()[0])
	assert.NotContains(t, string(MemoryHider{legacy: true}.Payload(ctx, live)), "Example Corp")
	assert.Equal(t, live, MemoryHider{}.Payload(ctx, live))
	assert.JSONEq(t, `{"type":"head","seq":3}`, string(MemoryHider{legacy: true}.Payload(ctx, []byte(`{"type":"head","seq":3}`))), "other messages as they came")
}

// TestTurnMemoryHider: a turn's engine reads its own person's private events back, and memory an old journal holds only
// when that person owns the instance; a turn on an account that isn't its driver's reads nothing private back.
func TestTurnMemoryHider(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	turn := f.task(f.create()).TurnID
	h, err := turnMemoryHider(f.ctx, f.repo.ID, turn)
	require.NoError(t, err)
	assert.Equal(t, MemoryHider{legacy: true, repoID: f.repo.ID, userID: f.user.ID}, h, "no owner yet")
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, f.user.ID, anorak_model.AgentPolicyWriters))
	h, err = turnMemoryHider(f.ctx, f.repo.ID, turn)
	require.NoError(t, err)
	assert.Equal(t, MemoryHider{repoID: f.repo.ID, userID: f.user.ID}, h, "the owner's turn")
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, f.user.ID, 4, anorak_model.AgentPolicyWriters))
	h, err = turnMemoryHider(f.ctx, f.repo.ID, turn)
	require.NoError(t, err)
	assert.Equal(t, MemoryHider{legacy: true, repoID: f.repo.ID, userID: f.user.ID}, h, "someone else owns the instance")
	tr, has, err := anorak_model.GetAgentTurn(f.ctx, turn)
	require.NoError(t, err)
	require.True(t, has)
	tr.Identity.CredentialOwnerID = 4 // the instance owner's account, though f.user drives it
	_, err = db.GetEngine(f.ctx).ID(tr.ID).Cols("identity").Update(tr)
	require.NoError(t, err)
	h, err = turnMemoryHider(f.ctx, f.repo.ID, turn)
	require.NoError(t, err)
	assert.Equal(t, MemoryHider{legacy: true}, h, "a turn on an account that isn't its driver's")
	h, err = turnMemoryHider(f.ctx, f.repo.ID, "0190a9c2-0000-7000-8000-000000000000")
	require.NoError(t, err)
	assert.Equal(t, MemoryHider{legacy: true}, h, "no such turn")
}

// TestMemoryKeptOutOfJournal: the journal, which every code reader can fetch, holds a memory call and its answer hidden,
// also when they come in separate batches; the turn's person reads them whole, anyone else hidden, the instance owner
// too, and they go with the task and with their user.
func TestMemoryKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters)) // the turn's person isn't the instance owner
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	spec := "the spec says MEMORY 67% — 1,474/2,200" // a result that only reads like memory, kept for the owner as one
	ingest := func(events ...RunnerEvent) {
		t.Helper()
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
		require.NoError(t, err)
	}
	call := runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "m", Tool: agent.MCPMemoryTool, Title: "add sentinel-entry", Input: json.Value(`{"action":"add","note":"repo","repo":"user2/secret","content":"sentinel-entry"}`)})
	ingest(call, runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "b", Tool: "Bash", Title: "cat"}),
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "k", Tool: agent.MemoryTool, Input: json.Value(`{"action":"read","note":"user"}`)}), // as Codex names it
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "k", Status: agent.ToolOK, Output: `{"changed":false,"entries":["sentinel-codex"],"gauge":"USER 1% — 14/1,375"}`}))
	results := []RunnerEvent{
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: `{"changed":true,"entries":["sentinel-note"],"gauge":"REPO MEMORY 1% — 13/2,200"}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "b", Status: agent.ToolOK, Output: spec}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "w", Status: agent.ToolOK, Output: `result: {"changed":true,"entries":["sentinel-wrapped"],"gauge":"USER 1% — 16/5,000","commit":"4b825dc642cb6eb9a060e54bf8d69288fbee4904"}`}), // its call never recorded
	}
	ingest(results...)
	ingest(results...) // a retry

	read := func(hider MemoryHider) string {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		b, _ := json.Marshal(events)
		return string(b)
	}
	journal := read(MemoryHider{repoID: f.repo.ID}) // as the journal holds it: no rows are anyone's
	assert.NotContains(t, journal, "sentinel")
	assert.NotContains(t, journal, "user2/secret")
	assert.Contains(t, journal, "REPO MEMORY 1%", "the usage stays")
	assert.NotContains(t, journal, "1,474/2,200", "what reads like memory is kept apart")
	assert.NotContains(t, journal, "4b825dc6")

	owner, err := NewMemoryHider(f.ctx, f.repo.ID, f.user)
	require.NoError(t, err)
	whole := read(owner)
	assert.Contains(t, whole, "sentinel-entry")
	assert.Contains(t, whole, "sentinel-note")
	assert.Contains(t, whole, "sentinel-codex")
	assert.Contains(t, whole, "sentinel-wrapped")
	assert.Contains(t, whole, "1,474/2,200")
	assert.NotContains(t, read(MemoryHider{repoID: f.repo.ID, userID: 4}), "sentinel", "rows are their user's alone")
	other, err := NewMemoryHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
	require.NoError(t, err)
	assert.False(t, other.legacy)
	assert.NotContains(t, read(other), "sentinel", "nor the instance owner's")
	tr, has, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	require.True(t, has)
	tr.Identity.DriverID, tr.Identity.CredentialOwnerID = 4, 4 // as a later turn after user 4 took the task over
	_, err = db.GetEngine(f.ctx).ID(tr.ID).Cols("identity").Update(tr)
	require.NoError(t, err)
	next, err := turnMemoryHider(f.ctx, f.repo.ID, task.TurnID)
	require.NoError(t, err)
	assert.NotContains(t, read(next), "sentinel", "the new driver's turns read the earlier driver's memory hidden")
	live, _ := json.Marshal(agent.Envelope{ID: call.ID, Task: index, Kind: agent.KindToolCall, Data: json.Value(`{"call_id":"m","tool":"mcp__anorak__memory","title":"mcp__anorak__memory","input":{"action":"add","note":"repo"}}`)})
	assert.Contains(t, string(owner.Payload(f.ctx, live)), "sentinel-entry", "live too")

	rows, err := db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Count(new(anorak_model.AgentPrivateEvent))
	require.NoError(t, err)
	assert.EqualValues(t, 6, rows, "one per event, whatever the retries")
	require.NoError(t, anorak_model.DeleteAgentPrivateEventsByUser(f.ctx, 4))
	assert.Contains(t, read(owner), "sentinel-entry", "another user's deletion leaves them")
	_, err = anorak_model.DeleteAgentTaskRows(f.ctx, task)
	require.NoError(t, err)
	rows, err = db.GetEngine(f.ctx).Where("task_id = ?", task.ID).Count(new(anorak_model.AgentPrivateEvent))
	require.NoError(t, err)
	assert.Zero(t, rows)
}

func TestDeleteAgentPrivateEventsByUser(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, anorak_model.SaveAgentPrivateEvents(f.ctx, []*anorak_model.AgentPrivateEvent{
		{RepoID: f.repo.ID, TaskID: 1, EventID: newAgentID(), UserID: 2, Data: "{}"},
		{RepoID: f.repo.ID, TaskID: 1, EventID: newAgentID(), UserID: 4, Data: "{}"},
	}))
	require.NoError(t, anorak_model.DeleteAgentPrivateEventsByUser(f.ctx, 2))
	unittest.AssertNotExistsBean(t, &anorak_model.AgentPrivateEvent{UserID: 2})
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentPrivateEvent{UserID: 4})
}

// TestAccountContextKeptOutOfJournal: what an engine loaded from the account reaches the journal as counts by kind and
// scope, the repo's own as it came; the turn's account reads the names, also when it doesn't own the instance, and
// nobody else does.
func TestAccountContextKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	loaded := runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{
		{Kind: "instructions", Path: "AGENTS.md", Scope: agent.ContextScopeRepo, Confirmed: true},
		{Kind: "instructions", Path: "~/.claude/CLAUDE.md", Scope: agent.ContextScopeUser, Confirmed: true},
		{Kind: "skill", Name: "sentinel-skill", Scope: agent.ContextScopeUser},
		{Kind: "skill", Name: "sentinel-two", Scope: agent.ContextScopeUser},
		{Kind: "skill", Count: 5, Scope: agent.ContextScopeUser}, // past the engine's cap
		{Kind: "mcp", Name: "sentinel-mcp", Scope: agent.ContextScopePlugin, Status: "connected"},
		{Kind: "skill", Count: 3, Scope: agent.ContextScopeSystem},
	}})
	repoOnly := runnerEvent(agent.KindContextLoaded, task.TurnID, agent.ContextLoaded{Items: []agent.ContextItem{{Kind: "skill", Name: "repo-skill", Scope: agent.ContextScopeRepo}}})
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{loaded, repoOnly})
	require.NoError(t, err)

	read := func(hider MemoryHider) []agent.Envelope {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		var out []agent.Envelope
		for _, e := range events {
			if e.Kind == agent.KindContextLoaded {
				out = append(out, e)
			}
		}
		require.Len(t, out, 2)
		return out
	}
	items := func(e agent.Envelope) []agent.ContextItem {
		var d agent.ContextLoaded
		require.NoError(t, json.Unmarshal(e.Data, &d))
		return d.Items
	}
	journal := read(MemoryHider{repoID: f.repo.ID})
	assert.Equal(t, []agent.ContextItem{
		{Kind: "instructions", Path: "AGENTS.md", Scope: agent.ContextScopeRepo, Confirmed: true},
		{Kind: "instructions", Scope: agent.ContextScopeUser, Count: 1},
		{Kind: "skill", Scope: agent.ContextScopeUser, Count: 7},
		{Kind: "mcp", Scope: agent.ContextScopePlugin, Count: 1},
		{Kind: "skill", Count: 3, Scope: agent.ContextScopeSystem},
	}, items(journal[0]))
	assert.Equal(t, "repo-skill", items(journal[1])[0].Name, "the repo's own as it came")

	driver, err := NewMemoryHider(f.ctx, f.repo.ID, f.user)
	require.NoError(t, err)
	require.True(t, driver.legacy, "the driver doesn't own the instance")
	whole := read(driver)
	assert.Equal(t, items(agent.Envelope{Data: loaded.Data}), items(whole[0]))
	other, err := NewMemoryHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
	require.NoError(t, err)
	assert.Equal(t, journal, read(other))
	anonymous, err := NewMemoryHider(f.ctx, f.repo.ID, nil)
	require.NoError(t, err)
	assert.Equal(t, journal, read(anonymous))

	live, _ := json.Marshal(journal[0])
	assert.Contains(t, string(driver.Payload(f.ctx, live)), "sentinel-mcp", "live too")
	assert.NotContains(t, string(other.Payload(f.ctx, live)), "sentinel")
}

// TestDriveMineKeptOutOfJournal: a docs call with scope mine and its answer reach the journal with only the tool and its
// scope, also in separate batches and for an answer whose call went unseen; the turn's credential owner reads them
// whole, live too, and nobody else does, not even the instance owner; so do calls of their own outside sources and
// the list naming them. A call of the repo's Drive stays as it came.
func TestDriveMineKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters))
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	ingest := func(events ...RunnerEvent) {
		t.Helper()
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
		require.NoError(t, err)
	}
	call := runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "d", Tool: "mcp__anorak__docs_read", Title: "notes/sentinel-path.md", Input: json.Value(`{"scope":"mine","path":"notes/sentinel-path.md"}`)})
	ingest(call,
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "s", Tool: "docs_search", Input: json.Value(`{"scope":"mine","query":"sentinel-words"}`)}), // as Codex names it
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "o", Tool: "mcp__anorak__docs_read", Title: "/sentinel-source-path", Input: json.Value(`{"scope":"mine","source":9,"path":"/sentinel-source-path"}`)}),
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "l", Tool: "mcp__anorak__docs_list", Input: json.Value(`{"scope":"mine"}`)}),
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "r", Tool: "mcp__anorak__docs_read", Input: json.Value(`{"path":"specs/open.md"}`)}))
	results := []RunnerEvent{
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "d", Status: agent.ToolOK, Output: agent.DriveMineReference + `{"parts":[{"text":"sentinel-text"}]}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "s", Status: agent.ToolError, Output: "no such file in your own Drive"}), // an error answers a hidden call too
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "o", Status: agent.ToolOK, Output: agent.DriveMineReference + `{"path":"/sentinel-source-path","source":9,"source_name":"sentinel-source-name","url":"https://sentinel-host/p","parts":[{"text":"sentinel-source-text"}]}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "l", Status: agent.ToolOK, Output: agent.DriveMineReference + `{"folder":"","sources":[{"source":9,"name":"sentinel-own-source","kind":"website","pages":2}],"folders":[],"files":[]}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "r", Status: agent.ToolOK, Output: "the repo's open spec"}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "u", Status: agent.ToolOK, Output: `[{"type":"text","text":"` + strings.TrimSuffix(agent.DriveMineReference, "\n") + `\n{\"parts\":[{\"text\":\"sentinel-unseen\"}]}"}]`}), // its call never recorded, its answer wrapped
	}
	ingest(results...)
	ingest(results...) // a retry

	read := func(hider MemoryHider) string {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		b, _ := json.Marshal(events)
		return string(b)
	}
	journal := read(MemoryHider{repoID: f.repo.ID})
	assert.NotContains(t, journal, "sentinel")
	assert.NotContains(t, journal, "your own Drive")
	assert.Contains(t, journal, `"input":{"scope":"mine"}`)
	assert.Contains(t, journal, "specs/open.md", "the repo's Drive as it came")
	assert.Contains(t, journal, "the repo's open spec")

	owner, err := NewMemoryHider(f.ctx, f.repo.ID, f.user)
	require.NoError(t, err)
	whole := read(owner)
	for _, s := range []string{"sentinel-path", "sentinel-words", "sentinel-text", "sentinel-unseen", "no such file in your own Drive", "sentinel-source-path", "sentinel-source-name", "sentinel-source-text", "sentinel-own-source"} {
		assert.Contains(t, whole, s)
	}
	instanceOwner, err := NewMemoryHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
	require.NoError(t, err)
	assert.NotContains(t, read(instanceOwner), "sentinel", "the instance owner reads memory, not another person's Drive")
	live, _ := json.Marshal(agent.Envelope{ID: call.ID, Task: index, Kind: agent.KindToolCall, Data: json.Value(`{"call_id":"d","tool":"mcp__anorak__docs_read","title":"mcp__anorak__docs_read","input":{"scope":"mine"}}`)})
	assert.Contains(t, string(owner.Payload(f.ctx, live)), "sentinel-path", "live too")
	assert.NotContains(t, string(instanceOwner.Payload(f.ctx, live)), "sentinel-path")
}

// TestHistoryReposKeptOutOfJournal: a search or read of past tasks of the driver's other repos (scope repos, or a repo
// alone) and its answer reach the journal as the tool and scope alone, also an error and an answer whose call went
// unseen; the turn's person reads them whole and nobody else does, not even the instance owner.
func TestHistoryReposKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters))
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	ingest := func(events ...RunnerEvent) {
		t.Helper()
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
		require.NoError(t, err)
	}
	ingest(
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "s", Tool: "mcp__anorak__docs_search", Input: json.Value(`{"scope":"repos","query":"sentinel-words"}`)}),
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "r", Tool: "docs_read", Title: "sentinel-owner/sentinel-repo", Input: json.Value(`{"repo":"sentinel-owner/sentinel-repo","task":3}`)}), // as Codex names it, repo alone
		runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "e", Tool: "mcp__anorak__docs_search", Input: json.Value(`{"scope":"repos","repo":"sentinel-owner/sentinel-gone","query":"x"}`)}),
	)
	ingest(
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "s", Status: agent.ToolOK, Output: agent.HistoryReposReference + `{"files":[{"kind":"task","repo":"sentinel-owner/sentinel-repo","task":3}]}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "r", Status: agent.ToolOK, Output: agent.HistoryReposReference + `{"parts":[{"text":"sentinel-text"}]}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "e", Status: agent.ToolError, Output: "no such repository: sentinel-error"}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "u", Status: agent.ToolOK, Output: `[{"type":"text","text":"` + strings.TrimSuffix(agent.HistoryReposReference, "\n") + `\n{\"parts\":[{\"text\":\"sentinel-unseen\"}]}"}]`}), // its call never recorded, its answer wrapped
	)

	read := func(hider MemoryHider) string {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		b, _ := json.Marshal(events)
		return string(b)
	}
	journal := read(MemoryHider{repoID: f.repo.ID})
	assert.NotContains(t, journal, "sentinel")
	assert.Contains(t, journal, `"input":{"scope":"repos"}`)
	assert.Contains(t, journal, historyReposHidden)

	owner, err := NewMemoryHider(f.ctx, f.repo.ID, f.user)
	require.NoError(t, err)
	whole := read(owner)
	for _, s := range []string{"sentinel-words", "sentinel-owner/sentinel-repo", "sentinel-text", "sentinel-error", "sentinel-unseen"} {
		assert.Contains(t, whole, s)
	}
	instanceOwner, err := NewMemoryHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
	require.NoError(t, err)
	assert.NotContains(t, read(instanceOwner), "sentinel")
}

// TestPersonalMCPKeptOutOfJournal: a call of the driver's own connected service and its answer reach the journal as
// "Used their <service>: <tool>" alone, also an answer whose call went unseen; the turn's person reads them whole, live
// too, and nobody else does, not even the instance owner.
func TestPersonalMCPKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters))
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	ingest := func(events ...RunnerEvent) {
		t.Helper()
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
		require.NoError(t, err)
	}
	call := runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "p", Tool: "mcp__anorak__my_slack__post_message", Title: "sentinel-title", Input: json.Value(`{"channel":"#sentinel-channel","text":"sentinel-text"}`)})
	ingest(call, runnerEvent(agent.KindToolCall, task.TurnID, agent.ToolCall{CallID: "s", Tool: "my_slack__search", Input: json.Value(`{"query":"sentinel-query"}`)})) // as Codex names it
	ingest(
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "p", Status: agent.ToolOK, Output: agent.PersonalMCPReference + `{"text":"sentinel-posted"}`}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "s", Status: agent.ToolError, Output: "slack failed: sentinel-error"}),
		runnerEvent(agent.KindToolResult, task.TurnID, agent.ToolResult{CallID: "u", Status: agent.ToolOK, Output: `[{"type":"text","text":"` + strings.TrimSuffix(agent.PersonalMCPReference, "\n") + `\n{\"text\":\"sentinel-unseen\"}"}]`}),
	)

	read := func(hider MemoryHider) string {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		b, _ := json.Marshal(events)
		return string(b)
	}
	journal := read(MemoryHider{repoID: f.repo.ID})
	assert.NotContains(t, journal, "sentinel")
	assert.Contains(t, journal, "Used their slack: post_message")
	assert.Contains(t, journal, "Used their slack: search")

	driver, err := NewMemoryHider(f.ctx, f.repo.ID, f.user)
	require.NoError(t, err)
	whole := read(driver)
	for _, s := range []string{"sentinel-channel", "sentinel-text", "sentinel-query", "sentinel-posted", "sentinel-error", "sentinel-unseen"} {
		assert.Contains(t, whole, s)
	}
	instanceOwner, err := NewMemoryHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4}))
	require.NoError(t, err)
	assert.NotContains(t, read(instanceOwner), "sentinel")
	live, _ := json.Marshal(agent.Envelope{ID: call.ID, Task: index, Kind: agent.KindToolCall, Data: json.Value(`{"call_id":"p","tool":"mcp__anorak__my_slack__post_message","title":"Used their slack: post_message","input":{}}`)})
	assert.Contains(t, string(driver.Payload(f.ctx, live)), "sentinel-text", "live too")
	assert.NotContains(t, string(instanceOwner.Payload(f.ctx, live)), "sentinel")
}

// TestTurnFailureKeptOutOfJournal: why the agent host refused to start a turn's engine reaches the journal without its
// detail; a person reading the task sees it when the turn is theirs or they're a site admin, who still reads no one's
// memory, and no turn's conversation holds it, not even its person's.
func TestTurnFailureKeptOutOfJournal(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance)))
	defer func() { require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentInstance))) }() // before t.Context ends
	require.NoError(t, anorak_model.SetAgentInstance(f.ctx, 0, 4, anorak_model.AgentPolicyWriters))
	ingestFailed := func(failed agent.TurnFailed) (int64, RunnerEvent) {
		t.Helper()
		index := f.create()
		attempt, gen := f.lease(index)
		turn := f.task(index).TurnID
		e := runnerEvent(agent.KindTurnFailed, turn, failed)
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
			runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "m", Tool: agent.MCPMemoryTool, Input: json.Value(`{"action":"add","note":"user","content":"sentinel-memory"}`)}),
			runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "m", Status: agent.ToolOK, Output: `{"changed":true,"entries":["sentinel-memory"],"gauge":"USER 1% — 15/1,375"}`}),
			e,
		})
		require.NoError(t, err)
		return index, e
	}
	index, failed := ingestFailed(agent.TurnFailed{Reason: "engine_failed", Retryable: true, Detail: ".agents/sentinel-reason is empty"})
	read := func(index int64, hider MemoryHider) string {
		t.Helper()
		events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
		require.NoError(t, err)
		require.NoError(t, hider.Events(f.ctx, events))
		b, _ := json.Marshal(events)
		return string(b)
	}
	reader := func(id int64) MemoryHider {
		h, err := NewReaderHider(f.ctx, f.repo.ID, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}))
		require.NoError(t, err)
		return h
	}
	journal := read(index, MemoryHider{repoID: f.repo.ID})
	assert.NotContains(t, journal, "sentinel")
	assert.Contains(t, journal, "engine_failed")

	owner := read(index, reader(f.user.ID))
	assert.Contains(t, owner, "sentinel-reason")
	assert.Contains(t, owner, "sentinel-memory")
	admin := read(index, reader(1))
	assert.Contains(t, admin, "sentinel-reason", "a site admin sees why the host refused")
	assert.NotContains(t, admin, "sentinel-memory", "and no one's memory")
	assert.NotContains(t, read(index, reader(4)), "sentinel", "anyone else sees neither")
	assert.NotContains(t, read(index, MemoryHider{repoID: f.repo.ID, userID: 1}), "sentinel", "nor a site admin's turn")
	turn, err := turnMemoryHider(f.ctx, f.repo.ID, f.task(index).TurnID)
	require.NoError(t, err)
	assert.NotContains(t, read(index, turn), "sentinel-reason", "nor the person's own later turn")

	live, _ := json.Marshal(agent.Envelope{ID: failed.ID, Task: index, Kind: agent.KindTurnFailed, Data: json.Value(`{"reason":"engine_failed","retryable":true}`)})
	assert.Contains(t, string(reader(1).Payload(f.ctx, live)), "sentinel-reason", "live too")
	assert.NotContains(t, string(reader(4).Payload(f.ctx, live)), "sentinel-reason")

	index, _ = ingestFailed(agent.TurnFailed{Reason: "login_required", Detail: "sentinel-dropped"})
	assert.NotContains(t, read(index, reader(1)), "sentinel-dropped", "a detail only an engine that didn't start has")
}
