// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func subAgentCallEvent(turn, callID, parent, name string) RunnerEvent {
	input, _ := json.Marshal(map[string]string{"prompt": "look at " + name})
	return runnerEvent(agent.KindToolCall, turn, agent.ToolCall{
		CallID: callID, Tool: "Agent", Title: "Agent · " + name, Input: input,
		Parent: parent, SubAgent: &agent.SubAgentCall{Name: name, Type: "Explore", Model: "haiku", Effort: "low"},
	})
}

func stepEvent(turn, callID, parent, title string) RunnerEvent {
	return runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: callID, Tool: "Bash", Title: title, Parent: parent})
}

func resultEvent(turn, callID string, status agent.ToolStatus) RunnerEvent {
	return runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: callID, Status: status, Output: "done"})
}

// subAgents are the task's rows by call ID, the first of each.
func (f *agentsFixture) subAgents(index int64) map[string]*anorak_model.AgentSubAgent {
	rows, err := anorak_model.AgentSubAgentsOfTask(f.ctx, f.task(index).ID)
	require.NoError(f.t, err)
	byCall := map[string]*anorak_model.AgentSubAgent{}
	for _, row := range rows {
		if byCall[row.CallID] == nil {
			byCall[row.CallID] = row
		}
	}
	return byCall
}

func (f *agentsFixture) ingest(index int64, attempt string, gen int64, events ...RunnerEvent) {
	f.t.Helper()
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, events)
	require.NoError(f.t, err)
}

func TestAgentSubAgentFields(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID

	call := subAgentCallEvent(turn, "c1", "", "Reader")
	acks, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{call})
	require.NoError(t, err)
	again, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{call})
	require.NoError(t, err)
	assert.Equal(t, acks, again, "a re-sent event with the fields is acknowledged with its first seq")

	plain := runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "c2", Tool: "Bash", Title: "ls"})
	result := runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, Output: "found it", SubAgent: &agent.SubAgentResult{Model: "claude-haiku", Tokens: 1200, DurationMS: 3400, Steps: 2}})
	ask := runnerEvent(agent.KindApprovalRequested, turn, agent.ApprovalRequested{RequestID: newAgentID(), CallID: "c3", Tool: "Bash", Summary: "rm", Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Parent: "c1"})
	f.ingest(index, attempt, gen, plain, result, ask)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	byID := map[string]agent.Envelope{}
	for _, e := range events {
		byID[e.ID] = e
	}
	assert.JSONEq(t, `{"call_id":"c1","tool":"Agent","title":"Agent · Reader","input":{"prompt":"look at Reader"},"sub_agent":{"name":"Reader","type":"Explore","model":"haiku","effort":"low"}}`, string(byID[call.ID].Data))
	assert.JSONEq(t, `{"call_id":"c2","tool":"Bash","title":"ls"}`, string(byID[plain.ID].Data), "a host that sends none is stored as today")
	assert.JSONEq(t, `{"call_id":"c1","status":"ok","output":"found it","sub_agent":{"model":"claude-haiku","tokens":1200,"duration_ms":3400,"steps":2}}`, string(byID[result.ID].Data))
	assert.Contains(t, string(byID[ask.ID].Data), `"parent":"c1"`)

	for _, bad := range []agent.ToolCall{
		{CallID: "b1", Tool: "Agent", Parent: "has space"},
		{CallID: "b2", Tool: "Agent", SubAgent: &agent.SubAgentCall{Name: strings.Repeat("n", agent.MaxSubAgentName+1)}},
		{CallID: "b3", Tool: "Agent", SubAgent: &agent.SubAgentCall{Type: strings.Repeat("t", 65)}},
		{CallID: "b4", Tool: "Agent", SubAgent: &agent.SubAgentCall{Model: "--flag"}},
		{CallID: "b5", Tool: "Agent", SubAgent: &agent.SubAgentCall{Effort: "HIGH"}},
	} {
		_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindToolCall, turn, bad)})
		assertAgentErr(t, err, "invalid")
	}
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, SubAgent: &agent.SubAgentResult{Tokens: agent.MaxSubAgentCount + 1}})})
	assertAgentErr(t, err, "invalid")

	f.ingest(index, attempt, gen, subAgentCallEvent(turn, "c4", "", "two\nlines\u202e"))
	assert.Equal(t, "two lines", f.subAgents(index)["c4"].Name, "a name is one line, as a headline is cleaned")
}

func TestAgentSubAgentNameIsRedacted(t *testing.T) {
	f := newAgentsFixture(t)
	defer test.MockVariableValue(&agentTaskSecrets, func(context.Context, *anorak_model.AgentTask) ([]string, error) {
		return []string{agenttest.RegisteredSecret}, nil
	})()
	index := f.create()
	attempt, gen := f.lease(index)
	f.ingest(index, attempt, gen, subAgentCallEvent(f.task(index).TurnID, "c1", "", "check "+agenttest.RegisteredSecret))
	name := f.subAgents(index)["c1"].Name
	agenttest.AssertNoSecrets(t, name)
	assert.Contains(t, name, "[REDACTED:")
}

func TestAgentSubAgentOverBudget(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	task := f.task(index)
	_, err := db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where("turn_id = ?", task.TurnID).Update(map[string]any{"content_bytes": agent.MaxTurnBytes})
	require.NoError(t, err)
	f.ingest(index, attempt, gen,
		subAgentCallEvent(task.TurnID, "c1", "", "Outer"),
		subAgentCallEvent(task.TurnID, "c2", "c1", "Inner"),
		stepEvent(task.TurnID, "s1", "c2", "Run tests"),
		resultEvent(task.TurnID, "s1", agent.ToolError),
		resultEvent(task.TurnID, "c2", agent.ToolOK),
	)
	events, _, err := ListAgentEvents(f.ctx, f.repo, index, 0, 0)
	require.NoError(t, err)
	inner := events[len(events)-4]
	var c agent.ToolCall
	require.NoError(t, json.Unmarshal(inner.Data, &c))
	assert.Equal(t, "c2", c.CallID)
	assert.Equal(t, "c1", c.Parent)
	assert.True(t, agent.IsOmitted(c.SubAgent.Name), "the name is text, left out with the rest")
	assert.Equal(t, agent.SubAgentCall{Name: c.SubAgent.Name, Type: "Explore", Model: "haiku", Effort: "low"}, *c.SubAgent)
	assert.Contains(t, string(c.Input), "[anorak: omitted ", "and so is the prompt")

	rows := f.subAgents(index)
	require.Len(t, rows, 2)
	assert.Empty(t, rows["c2"].Name)
	assert.Equal(t, anorak_model.SubAgentOK, rows["c2"].Status)
	assert.Equal(t, 1, rows["c2"].Depth)
	assert.EqualValues(t, 1, rows["c1"].FailedSteps)
	assert.Empty(t, rows["c1"].LastStep, "a step title the budget left out isn't one")
	assert.Equal(t, anorak_model.SubAgentRunning, rows["c1"].Status)
	assert.Equal(t, 1, f.task(index).SubAgentsRunning)
}

// subAgentScenario is one turn's events, cut into batches as a host might send them: two sub-agents at once, one
// started by a sub-agent, one of those that fails, a failed and a denied one, a parent that names nothing, a reused call
// ID, a repeated result, two whose result is only their launch (one ok, one failed), and a result and a call that come
// after their turn ended.
func subAgentScenario(turn string) [][]RunnerEvent {
	return [][]RunnerEvent{
		{subAgentCallEvent(turn, "a", "", "Reader"), subAgentCallEvent(turn, "b", "", "Checker")},
		{stepEvent(turn, "s1", "a", "Read a.go"), resultEvent(turn, "s1", agent.ToolOK)},
		{subAgentCallEvent(turn, "n", "a", "Nested"), stepEvent(turn, "s2", "n", "Run tests"), resultEvent(turn, "s2", agent.ToolError)},
		{subAgentCallEvent(turn, "nf", "a", "Nested broken"), resultEvent(turn, "nf", agent.ToolError)},
		{runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "n", Status: agent.ToolOK, Output: "fine", SubAgent: &agent.SubAgentResult{Tokens: 50}})},
		{
			stepEvent(turn, "s3", "nowhere", "orphan"),
			runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "m1", Tool: agent.MCPMemoryTool, Title: "remember", Parent: "a"}),
			runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "a", Status: agent.ToolOK, Output: "read", SubAgent: &agent.SubAgentResult{Model: "claude-haiku", Tokens: 1200, DurationMS: 3400, Steps: 3}}),
		},
		{subAgentCallEvent(turn, "x", "", "Broken"), resultEvent(turn, "x", agent.ToolError), subAgentCallEvent(turn, "d", "", "Refused"), resultEvent(turn, "d", agent.ToolDenied), resultEvent(turn, "x", agent.ToolOK)},
		{subAgentCallEvent(turn, "a", "", "Again"), stepEvent(turn, "s4", "a", "after its answer")},
		{
			subAgentCallEvent(turn, "bg", "", "Unfollowed"), subAgentCallEvent(turn, "bge", "", "Unfollowed broken"),
			runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "bg", Status: agent.ToolOK, Output: "launched", SubAgent: &agent.SubAgentResult{LaunchedOnly: true}}),
			runnerEvent(agent.KindToolResult, turn, agent.ToolResult{CallID: "bge", Status: agent.ToolError, Output: "no", SubAgent: &agent.SubAgentResult{LaunchedOnly: true}}),
		},
		{runnerEvent(agent.KindTurnCompleted, turn, agent.TurnCompleted{}), resultEvent(turn, "b", agent.ToolOK), subAgentCallEvent(turn, "late", "", "Late")},
	}
}

func checkSubAgentScenario(t *testing.T, f *agentsFixture, index int64) {
	rows := f.subAgents(index)
	require.Len(t, rows, 9, "the reused call ID and the orphan add none")
	a, b, n := rows["a"], rows["b"], rows["n"]
	assert.Equal(t, "Reader", a.Name)
	assert.Equal(t, "claude", a.Engine)
	assert.Equal(t, anorak_model.SubAgentOK, a.Status)
	assert.Equal(t, "claude-haiku", a.Model)
	assert.EqualValues(t, 1200, a.Tokens)
	assert.EqualValues(t, 3400, a.DurationMS)
	assert.EqualValues(t, 3, a.StepsClaimed)
	assert.EqualValues(t, 6, a.Steps, "s1, n, s2 under n, nf, the memory call and s4, which came after its answer")
	assert.EqualValues(t, 2, a.FailedSteps, "s2 under n, and nf")
	assert.Equal(t, "after its answer", a.LastStep)
	assert.Zero(t, a.ParentSeq)
	assert.Equal(t, a.Seq, n.ParentSeq)
	assert.Equal(t, 1, n.Depth)
	assert.EqualValues(t, 1, n.Steps)
	assert.EqualValues(t, 1, n.FailedSteps)
	assert.Equal(t, "Run tests", n.LastStep)
	assert.EqualValues(t, 50, n.Tokens)
	assert.Equal(t, anorak_model.SubAgentOK, b.Status, "a result after its turn ended still answers it")
	assert.NotZero(t, b.ResultSeq)
	assert.Equal(t, anorak_model.SubAgentError, rows["x"].Status, "a repeated result changes nothing")
	assert.Equal(t, anorak_model.SubAgentError, rows["nf"].Status)
	assert.Equal(t, 1, rows["nf"].Depth)
	assert.Equal(t, anorak_model.SubAgentUnanswered, rows["late"].Status, "a call after its turn ended starts unanswered")
	assert.Equal(t, rows["late"].StartedUnix, rows["late"].EndedUnix)
	assert.Equal(t, anorak_model.SubAgentDenied, rows["d"].Status)
	assert.Equal(t, anorak_model.SubAgentLaunched, rows["bg"].Status, "only its launch was seen")
	assert.NotZero(t, rows["bg"].EndedUnix)
	assert.Equal(t, anorak_model.SubAgentError, rows["bge"].Status, "a launch that failed is failed")
	assert.Zero(t, f.task(index).SubAgentsRunning)
}

func TestAgentSubAgentRows(t *testing.T) {
	f := newAgentsFixture(t)
	var batched, whole int64
	for _, oneBatch := range []bool{false, true} {
		index := f.create()
		attempt, gen := f.lease(index)
		var all []RunnerEvent
		for i, batch := range subAgentScenario(f.task(index).TurnID) {
			if oneBatch {
				all = append(all, batch...)
				continue
			}
			f.ingest(index, attempt, gen, batch...)
			if i == 0 {
				assert.Equal(t, 2, f.task(index).SubAgentsRunning)
			}
		}
		if oneBatch {
			f.ingest(index, attempt, gen, all...)
			whole = index
		} else {
			batched = index
		}
		checkSubAgentScenario(t, f, index)
	}

	same := func(index int64) []anorak_model.AgentSubAgent {
		rows, err := anorak_model.AgentSubAgentsOfTask(f.ctx, f.task(index).ID)
		require.NoError(t, err)
		out := make([]anorak_model.AgentSubAgent, len(rows))
		for i, row := range rows {
			out[i] = *row
			out[i].ID, out[i].TaskID, out[i].TurnID, out[i].AttemptID, out[i].StartedUnix, out[i].EndedUnix = 0, 0, "", "", 0, 0
		}
		return out
	}
	assert.Equal(t, same(batched), same(whole), "the same events in other batches give the same rows")

	before, err := anorak_model.AgentSubAgentsOfTask(f.ctx, f.task(batched).ID)
	require.NoError(t, err)
	running := f.task(batched).SubAgentsRunning
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 1))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	after, err := anorak_model.AgentSubAgentsOfTask(f.ctx, f.task(batched).ID)
	require.NoError(t, err)
	require.Len(t, after, len(before))
	for i := range before {
		before[i].ID, before[i].TaskID, after[i].ID, after[i].TaskID = 0, 0, 0, 0
		assert.Equal(t, *before[i], *after[i], "a rebuild from the journal gives the same rows")
	}
	assert.Equal(t, running, f.task(batched).SubAgentsRunning)

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	count, err := db.GetEngine(f.ctx).Count(new(anorak_model.AgentSubAgent))
	require.NoError(t, err)
	assert.Zero(t, count, "the rows go with their repo")
}

func TestAgentSubAgentStop(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	f.ingest(index, attempt, gen, subAgentCallEvent(turn, "a", "", "Reader"), stepEvent(turn, "s1", "a", "Read a.go"))
	assert.Equal(t, 1, f.task(index).SubAgentsRunning)
	f.must(index, AgentCommand{Op: OpStop})
	row := f.subAgents(index)["a"]
	assert.Equal(t, anorak_model.SubAgentUnanswered, row.Status)
	assert.NotZero(t, row.EndedUnix)
	assert.Zero(t, row.ResultSeq)
	assert.Zero(t, f.task(index).SubAgentsRunning)

	require.NoError(t, DeleteAgentTask(f.ctx, f.user, f.perm, f.repo, index, false))
	count, err := db.GetEngine(f.ctx).Count(new(anorak_model.AgentSubAgent))
	require.NoError(t, err)
	assert.Zero(t, count, "the rows go with their task")
}

func TestAgentSubAgentLostLease(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	f.ingest(index, attempt, gen, subAgentCallEvent(turn, "a", "", "Reader"))

	lease, has, err := anorak_model.GetAgentLease(f.ctx, f.task(index).ID)
	require.NoError(t, err)
	require.True(t, has)
	lease.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
	_, err = db.GetEngine(f.ctx).ID(lease.ID).Cols("expires_at").Update(lease)
	require.NoError(t, err)
	require.NoError(t, ExpireLease(f.ctx, f.repo, lease))
	require.Equal(t, agent.StatusQueued, f.task(index).Status)
	assert.Equal(t, anorak_model.SubAgentUnanswered, f.subAgents(index)["a"].Status)
	assert.Zero(t, f.task(index).SubAgentsRunning)

	second, gen2 := f.lease(index)
	require.Equal(t, turn, f.task(index).TurnID, "the same turn again")
	f.ingest(index, second, gen2, subAgentCallEvent(turn, "b", "", "Checker"), resultEvent(turn, "a", agent.ToolOK))
	rows := f.subAgents(index)
	assert.Equal(t, anorak_model.SubAgentOK, rows["a"].Status, "a result of the turn answers it in the new attempt")
	assert.Equal(t, attempt, rows["a"].AttemptID)
	assert.Equal(t, second, rows["b"].AttemptID)
	assert.Equal(t, anorak_model.SubAgentRunning, rows["b"].Status)
	assert.Equal(t, 1, f.task(index).SubAgentsRunning)
}

func TestAgentSubAgentsMoveTheLists(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	told := []int64{f.task(index).DriverID, f.task(index).CreatorID, f.repo.OwnerID}
	slices.Sort(told)
	told = slices.Compact(told)
	batch := func(events ...RunnerEvent) []agent.Envelope {
		t.Helper()
		head := f.task(index).HeadSeq
		f.ingest(index, attempt, gen, events...)
		batch, _, err := ListAgentEvents(f.ctx, f.repo, index, head, 0)
		require.NoError(t, err)
		return batch
	}
	listed := func(events ...RunnerEvent) []int64 { return listedBy(f.ctx, f.repo, f.task(index), batch(events...)) }
	assert.Equal(t, told, listed(subAgentCallEvent(turn, "a", "", "Reader")), "one starts")
	assert.Empty(t, listed(stepEvent(turn, "s1", "a", "Read a.go"), resultEvent(turn, "s1", agent.ToolOK)), "its step and the step's result")
	assert.Empty(t, listed(runnerEvent(agent.KindToolCall, turn, agent.ToolCall{CallID: "m1", Tool: "Bash", Title: "ls"}), resultEvent(turn, "m1", agent.ToolOK)), "the main agent's")
	ended := batch(resultEvent(turn, "a", agent.ToolOK))
	assert.Equal(t, told, listedBy(f.ctx, f.repo, f.task(index), ended), "it ends, the turn still running")
	assert.Equal(t, agent.StatusRunning, f.task(index).Status)
	assert.Zero(t, f.task(index).SubAgentsRunning)

	failed, cancel := context.WithCancel(f.ctx)
	cancel()
	step := batch(stepEvent(turn, "s2", "", "ls"), resultEvent(turn, "s2", agent.ToolOK))
	assert.Equal(t, told, listedBy(failed, f.repo, f.task(index), step), "a look that fails tells them anyway")
}

func TestAgentSubAgentsPublishToTheLists(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	attempt, gen := f.lease(index)
	turn := f.task(index).TurnID
	require.Equal(t, f.user.ID, f.task(index).DriverID)
	told := func(events ...RunnerEvent) bool { // a publish to the driver's lists forgets the count kept for their top bar
		t.Helper()
		NeedsYouRead(f.user.ID)(7)
		f.ingest(index, attempt, gen, events...)
		return NeedsYouCountOf(f.ctx, f.user) != 7
	}
	assert.True(t, told(subAgentCallEvent(turn, "a", "", "Reader")), "one starts")
	assert.False(t, told(stepEvent(turn, "s1", "a", "Read a.go")), "its step")
	assert.True(t, told(resultEvent(turn, "a", agent.ToolOK)), "it ends")
}
