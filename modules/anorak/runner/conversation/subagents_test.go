// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package conversation

import (
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// subAgentTurn is a turn whose main agent asked a sub-agent, which took a step the person allowed for the task, then
// answered.
func subAgentTurn() []agent.Envelope {
	req := "0193a8f2-6c1e-7b3a-9f10-2d4c5e6f7a90"
	prompt, _ := json.Marshal(map[string]string{"prompt": "Find where the parser lives"})
	ls, _ := json.Marshal(map[string]string{"command": "ls"})
	conv := []agent.Envelope{
		event(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Parser", Text: "Fix the parser"}),
		event(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
		event(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "c1", Tool: "Agent", Title: "Find it", Input: prompt, SubAgent: &agent.SubAgentCall{Name: "Find it", Type: "Explore"}}),
		event(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "s1", Tool: "Grep", Title: "STEP-GREP", Parent: "c1"}),
		event(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "m1", Tool: "Read", Title: "MAIN-READ"}),
		event(agent.KindToolResult, agent.ActorAgent, agent.ToolResult{CallID: "s1", Status: agent.ToolOK, Output: "STEP-OUTPUT"}),
		event(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "s2", Tool: "Bash", Title: "STEP-BASH", Input: ls, Parent: "c1"}),
		event(agent.KindApprovalRequested, agent.ActorAgent, agent.ApprovalRequested{RequestID: req, CallID: "s2", Tool: "Bash", Parent: "c1"}),
		event(agent.KindApprovalAnswered, agent.ActorUser, agent.ApprovalAnswered{RequestID: req, Decision: agent.AllowTask}),
		event(agent.KindToolResult, agent.ActorAgent, agent.ToolResult{CallID: "s2", Status: agent.ToolOK, Output: "STEP-LS"}),
		event(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "c2", Tool: "Agent", Title: "inner", Parent: "c1", SubAgent: &agent.SubAgentCall{Name: "INNER-AGENT"}}),
		event(agent.KindToolResult, agent.ActorAgent, agent.ToolResult{CallID: "c2", Status: agent.ToolOK, Output: "INNER-ANSWER"}),
		event(agent.KindToolResult, agent.ActorAgent, agent.ToolResult{CallID: "m1", Status: agent.ToolOK, Output: "package main"}),
		event(agent.KindToolResult, agent.ActorAgent, agent.ToolResult{CallID: "c1", Status: agent.ToolOK, Output: "In parser.go"}),
		event(agent.KindMessageAgent, agent.ActorAgent, agent.MessageAgent{Text: "Fixed."}),
	}
	for i := range conv {
		conv[i].Seq = int64(i + 1)
		if i > 0 {
			conv[i].Turn = "t1"
		}
	}
	conv[8].Turn = "" // a person's answer carries no turn
	return conv
}

// assertSubAgentText: the main agent's call and answer of its sub-agent are named, its steps and their approvals are left
// out, as is a sub-agent another started.
func assertSubAgentText(t *testing.T, text, you string) {
	t.Helper()
	assert.Contains(t, text, "["+you+" asked a sub-agent (Find it)] Find where the parser lives")
	assert.Contains(t, text, "[the sub-agent (Find it) answered, ok] In parser.go")
	assert.Contains(t, text, "MAIN-READ")
	assert.Contains(t, text, "[Read result, ok] package main")
	for _, step := range []string{"STEP-GREP", "STEP-OUTPUT", "STEP-BASH", "STEP-LS", "INNER-AGENT", "INNER-ANSWER", "answered the request"} {
		assert.NotContains(t, text, step)
	}
}

func TestSubAgentStepsReplay(t *testing.T) {
	conv := append(subAgentTurn(), event(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "next", Mode: agent.PhaseBuild}))
	h := Read(conv)
	assertSubAgentText(t, h.Prompt, "you")
	ls, _ := json.Marshal(map[string]string{"command": "ls"})
	assert.True(t, h.Grants.Covers("Bash", ls), "a step's grant holds for the task")

	old := subAgentTurn() // a journal without the fields reads as today
	old[3].Data, _ = json.Marshal(agent.ToolCall{CallID: "s1", Tool: "Grep", Title: "STEP-GREP"})
	assert.Contains(t, Read(append(old, event(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "next"}))).Prompt, "STEP-GREP")
}

func TestSubAgentStepsSummary(t *testing.T) {
	conv := subAgentTurn()
	conv = append(conv, event(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "next", Mode: agent.PhaseBuild}))
	conv[len(conv)-1].Seq = int64(len(conv))
	text, _, ok := SummaryRequest(conv, &runner.SummaryCut{FromSeq: 2, ToSeq: int64(len(conv) - 1)})
	require.True(t, ok)
	assertSubAgentText(t, text, "the agent")
}

func TestSubAgentStepsReview(t *testing.T) {
	assertSubAgentText(t, ReviewPrompt(subAgentTurn()[1:], nil), "you")
}

// TestStepFilterPairing: the filter classifies events as the server's list of sub-agents does. A result is a step's
// only when a step with its call_id is open (the one under the earliest-started sub-agent), call IDs are looked up only
// in their own turn, and an approval whose parent names no sub-agent follows the latest call with its call_id.
func TestStepFilterPairing(t *testing.T) {
	ev := func(turn string, kind agent.Kind, data any) *agent.Envelope {
		e := event(kind, agent.ActorAgent, data)
		e.Turn = turn
		return &e
	}
	sub := &agent.SubAgentCall{}
	var f agent.StepFilter
	assert.False(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "x", Tool: "Read"})), "the main agent's")
	assert.False(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "c1", Tool: "Agent", SubAgent: sub})))
	assert.False(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "c2", Tool: "Agent", SubAgent: sub})))
	assert.True(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "x", Tool: "Read", Parent: "c2"})))
	assert.True(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "x", Tool: "Read", Parent: "c1"})))
	assert.True(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "c3", Tool: "Agent", Parent: "c1", SubAgent: sub})), "a nested sub-agent's call")
	assert.True(t, f.Step(ev("t1", agent.KindToolResult, agent.ToolResult{CallID: "x"})), "the step under c1, the earliest-started")
	assert.True(t, f.Step(ev("t1", agent.KindToolResult, agent.ToolResult{CallID: "x"})), "the step under c2")
	assert.False(t, f.Step(ev("t1", agent.KindToolResult, agent.ToolResult{CallID: "x"})), "no step left open: the main agent's")
	assert.True(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "s", Tool: "Bash", Parent: "c3"})), "under the nested one")
	assert.True(t, f.Step(ev("t1", agent.KindToolResult, agent.ToolResult{CallID: "c3"})), "the nested sub-agent's answer")
	assert.False(t, f.Step(ev("t1", agent.KindToolResult, agent.ToolResult{CallID: "c1"})), "a top sub-agent's answer")

	assert.False(t, f.Step(ev("t1", agent.KindToolCall, agent.ToolCall{CallID: "y", Parent: "nobody"})), "a parent that names no sub-agent counts as none")
	assert.True(t, f.Step(ev("t1", agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: "r1", CallID: "s", Parent: "nobody"})), "follows the latest call s, a step")
	assert.False(t, f.Step(ev("t1", agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: "r2", CallID: "y"})))
	assert.True(t, f.Step(ev("", agent.KindApprovalAnswered, agent.ApprovalAnswered{RequestID: "r1"})), "an answer carries no turn")
	assert.False(t, f.Step(ev("", agent.KindApprovalVoided, agent.ApprovalVoided{RequestID: "r2"})))
	assert.False(t, f.Step(ev("t2", agent.KindToolCall, agent.ToolCall{CallID: "z", Parent: "c1"})), "another turn's sub-agent")
}
