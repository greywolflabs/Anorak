// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUsedAgents: who ran a task's turns, told apart by agent or by what a one-off pick runs on, each by its latest
// copy, with its roles, turns, worked time and latest review, in the task's order.
func TestUsedAgents(t *testing.T) {
	coder := func(model string) *agent.Copy {
		return &agent.Copy{ID: 4, Name: "Coder", AIModel: agent.AIModel{Engine: "claude", Model: model}, Instructions: "be brief"}
	}
	reviewer := func(id int64, name string) *agent.Copy {
		return &agent.Copy{ID: id, Name: name, AIModel: agent.AIModel{Engine: "codex"}}
	}
	pick := func(effort string) *agent.Copy {
		return &agent.Copy{AIModel: agent.AIModel{Engine: "codex", Model: "gpt", Effort: effort}}
	}
	turn := func(seq int64, mode agent.Phase, as *agent.Copy, from, to int64) *anorak_model.AgentTurn {
		return &anorak_model.AgentTurn{TurnID: newAgentID(), Seq: seq, Mode: mode, Identity: agent.TurnIdentity{Engine: "claude", ModelRequested: "old", Agent: as}, StartedUnix: from, EndedUnix: to}
	}
	build := turn(2, agent.PhaseBuild, coder("opus"), 200, 400)
	build.Waits = []anorak_model.TurnWait{{From: 250, To: 300}}
	review := turn(3, agent.PhaseReview, reviewer(5, "Strict"), 400, 450)
	review.Answer = &agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Findings: make([]agent.ReviewFinding, 3)}
	fix := turn(4, agent.PhaseBuild, coder("opus"), 450, 500)
	fix.Fix = &agent.ReviewFix{}
	again := turn(6, agent.PhaseReview, reviewer(5, "Strict"), 520, 0) // running
	turns := []*anorak_model.AgentTurn{
		turn(1, agent.PhasePlan, coder("sonnet"), 100, 200),
		build, review, fix,
		turn(5, agent.PhaseReview, reviewer(6, "Second"), 500, 510),
		again,
		turn(7, agent.PhaseBuild, pick("high"), 600, 610),
		turn(8, agent.PhaseBuild, pick("low"), 610, 615),
		turn(9, agent.PhaseBuild, nil, 0, 0), // from before agents and turn times
	}
	got := usedAgents(turns, []agent.Copy{*reviewer(6, "Second"), *reviewer(5, "Strict")}, 1000)
	require.Len(t, got, 6)

	assert.Equal(t, agent.Copy{ID: 4, Name: "Coder", AIModel: agent.AIModel{Engine: "claude", Model: "opus"}}, got[0].Copy, "the latest copy, without instructions")
	assert.Equal(t, []string{RoleCoding}, got[0].Roles)
	assert.Equal(t, 3, got[0].Turns)
	assert.EqualValues(t, 100+150+50, got[0].Worked, "less the time it waited")
	assert.EqualValues(t, 500, got[0].LastActive)

	assert.Equal(t, "high", got[1].Copy.Effort)
	assert.Equal(t, "low", got[2].Copy.Effort, "one-off picks that differ only in effort are two")
	assert.Equal(t, agent.Copy{AIModel: agent.AIModel{Engine: "claude", Model: "old"}}, got[3].Copy, "a turn from before agents by what it ran on")
	assert.Zero(t, got[3].Worked)

	assert.EqualValues(t, 6, got[4].Copy.ID, "reviewers in the task's order")
	assert.Equal(t, []string{RoleReviewer}, got[4].Roles)
	assert.Nil(t, got[4].Answer)
	assert.EqualValues(t, 5, got[5].Copy.ID)
	assert.Equal(t, 2, got[5].Turns)
	assert.Equal(t, 1, got[5].Reviews, "the running review hasn't answered")
	assert.Equal(t, review.Answer, got[5].Answer)
	assert.True(t, got[5].Running)
	assert.EqualValues(t, 1000, got[5].LastActive)
	assert.EqualValues(t, 50+480, got[5].Worked, "a running turn counts to now")

	node := usedAgents([]*anorak_model.AgentTurn{turn(1, agent.PhaseNode, nil, 10, 20)}, nil, 1000)
	require.Len(t, node, 1)
	assert.Equal(t, []string{RoleNode}, node[0].Roles)
}

// TestSubAgentWalk: a sub-agent's events are its call, its steps, those of the one it started, their results also
// after its own, and its approvals with their answers; the main agent's and another sub-agent's are not.
func TestSubAgentWalk(t *testing.T) {
	const turn = "t1"
	rows := []*anorak_model.AgentSubAgent{
		{Seq: 10, TurnID: turn, CallID: "a", ResultSeq: 22},
		{Seq: 12, TurnID: turn, CallID: "n", ParentSeq: 10, Depth: 1, ResultSeq: 18},
		{Seq: 13, TurnID: turn, CallID: "b"},
	}
	ev := func(seq int64, kind agent.Kind, data any) agent.Envelope {
		b, err := json.Marshal(data)
		require.NoError(t, err)
		return agent.Envelope{Seq: seq, Turn: turn, Kind: kind, Data: b}
	}
	answered := ev(16, agent.KindApprovalAnswered, agent.ApprovalAnswered{RequestID: "r1", Decision: agent.AllowOnce})
	answered.Turn = "" // a person's answer carries no turn
	events := []agent.Envelope{
		ev(10, agent.KindToolCall, agent.ToolCall{CallID: "a", Tool: "Agent", SubAgent: &agent.SubAgentCall{}}),
		ev(11, agent.KindToolCall, agent.ToolCall{CallID: "s1", Tool: "Read", Parent: "a"}),
		ev(12, agent.KindToolCall, agent.ToolCall{CallID: "n", Tool: "Agent", Parent: "a", SubAgent: &agent.SubAgentCall{}}),
		ev(13, agent.KindToolCall, agent.ToolCall{CallID: "b", Tool: "Agent", SubAgent: &agent.SubAgentCall{}}),
		ev(14, agent.KindToolCall, agent.ToolCall{CallID: "s2", Tool: "Bash", Parent: "n"}),
		ev(15, agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: "r1", CallID: "s2", Parent: "n"}),
		answered,
		ev(17, agent.KindToolResult, agent.ToolResult{CallID: "s2", Status: agent.ToolOK}),
		ev(18, agent.KindToolResult, agent.ToolResult{CallID: "n", Status: agent.ToolOK}),
		ev(19, agent.KindToolCall, agent.ToolCall{CallID: "m", Tool: "Read"}), // the main agent's
		ev(20, agent.KindToolCall, agent.ToolCall{CallID: "s3", Tool: "Read", Parent: "b"}),
		ev(21, agent.KindToolResult, agent.ToolResult{CallID: "s3", Status: agent.ToolOK}),
		ev(22, agent.KindToolResult, agent.ToolResult{CallID: "a", Status: agent.ToolOK}),
		ev(23, agent.KindToolResult, agent.ToolResult{CallID: "s1", Status: agent.ToolOK}),          // after its own result
		ev(24, agent.KindToolCall, agent.ToolCall{CallID: "z1", Tool: "Read", Parent: "zz"}),        // names no sub-agent
		ev(25, agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: "r2", CallID: "s1"}), // no parent: by its call
	}
	members := func(seq int64) []int64 {
		w := newSubAgentWalk(rows, seq)
		var got []int64
		for i := range events {
			if w.member(&events[i]) {
				got = append(got, events[i].Seq)
			}
		}
		return got
	}
	assert.Equal(t, []int64{10, 11, 12, 14, 15, 16, 17, 18, 22, 23, 25}, members(10))
	assert.Equal(t, []int64{12, 14, 15, 16, 17, 18}, members(12), "one a sub-agent started: its call, step, approval with its answer, results")
	assert.Equal(t, []int64{13, 20, 21}, members(13))

	// a call ID used again under a later sub-agent: the first result is the earlier one's, as the projection pairs them
	rows = []*anorak_model.AgentSubAgent{{Seq: 1, TurnID: turn, CallID: "x"}, {Seq: 3, TurnID: turn, CallID: "y"}}
	all := events
	events = []agent.Envelope{
		ev(1, agent.KindToolCall, agent.ToolCall{CallID: "x", Tool: "Agent", SubAgent: &agent.SubAgentCall{}}),
		ev(2, agent.KindToolCall, agent.ToolCall{CallID: "d", Tool: "Read", Parent: "x"}),
		ev(3, agent.KindToolCall, agent.ToolCall{CallID: "y", Tool: "Agent", SubAgent: &agent.SubAgentCall{}}),
		ev(4, agent.KindToolCall, agent.ToolCall{CallID: "d", Tool: "Read", Parent: "y"}),
		ev(5, agent.KindToolResult, agent.ToolResult{CallID: "d", Status: agent.ToolOK}),
		ev(6, agent.KindToolResult, agent.ToolResult{CallID: "d", Status: agent.ToolOK}),
	}
	assert.Equal(t, []int64{1, 2, 5}, members(1))
	assert.Equal(t, []int64{3, 4, 6}, members(3))
	// a parentless approval goes with the latest call of its ID: the main agent's here
	events = append(events,
		ev(7, agent.KindToolCall, agent.ToolCall{CallID: "d", Tool: "Bash"}),
		ev(8, agent.KindApprovalRequested, agent.ApprovalRequested{RequestID: "r", CallID: "d"}),
	)
	assert.Equal(t, []int64{3, 4, 6}, members(3))
	events, rows = all, []*anorak_model.AgentSubAgent{
		{Seq: 10, TurnID: turn, CallID: "a", ResultSeq: 22},
		{Seq: 12, TurnID: turn, CallID: "n", ParentSeq: 10, Depth: 1, ResultSeq: 18},
	}

	w := newSubAgentWalk(rows, 10)
	assert.Equal(t, []int64{10, 12}, w.tree(func(r *anorak_model.AgentSubAgent) *SubAgentNode { return &SubAgentNode{Row: r} }).seqs())
}

func (n *SubAgentNode) seqs() []int64 {
	out := []int64{n.Row.Seq}
	for _, c := range n.Children {
		out = append(out, c.seqs()...)
	}
	return out
}

// TestSubAgentLists: running sub-agents under their starters, and pages of the main agent's ones with a finished one
// in their tree, newest turn first, the finished ones under their starters.
func TestSubAgentLists(t *testing.T) {
	f := newAgentsFixture(t)
	task := &anorak_model.AgentTask{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, Index: 1, Title: "Look", Phase: agent.PhaseBuild, Status: agent.StatusRunning, CreatorID: 2, DriverID: 2}
	require.NoError(t, db.Insert(f.ctx, task))
	t1 := &anorak_model.AgentTurn{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, TurnID: newAgentID(), Mode: agent.PhaseReview, Seq: 1, StartedUnix: 1, EndedUnix: 2}
	t2 := &anorak_model.AgentTurn{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, TurnID: newAgentID(), Mode: agent.PhaseBuild, Seq: 10, StartedUnix: 3}
	require.NoError(t, db.Insert(f.ctx, t1, t2))
	row := func(turn *anorak_model.AgentTurn, seq, parent int64, status string) *anorak_model.AgentSubAgent {
		return &anorak_model.AgentSubAgent{OwnerID: task.OwnerID, RepoID: task.RepoID, TaskID: task.ID, TurnID: turn.TurnID, Seq: seq, CallID: strconv.FormatInt(seq, 10), ParentSeq: parent, Status: status}
	}
	const run, ok = anorak_model.SubAgentRunning, anorak_model.SubAgentOK
	require.NoError(t, db.Insert(f.ctx,
		row(t1, 2, 0, ok), row(t1, 3, 2, ok),
		row(t2, 11, 0, run), row(t2, 12, 11, ok), row(t2, 13, 11, run),
		row(t2, 14, 0, ok), row(t2, 15, 14, run),
		row(t2, 16, 0, run), row(t2, 17, 16, run), row(t2, 18, 17, run),
	))
	busy, err := withFinishedBelow(f.ctx, task.ID, []int64{11, 16})
	require.NoError(t, err)
	assert.Equal(t, []int64{11}, busy)

	seqs := func(nodes []*SubAgentNode) [][]int64 {
		var out [][]int64
		for _, n := range nodes {
			out = append(out, n.seqs())
		}
		return out
	}
	used, err := TaskAgentsUsed(f.ctx, task, 1, 2, 100)
	require.NoError(t, err)
	assert.EqualValues(t, 10, used.Total)
	assert.Equal(t, [][]int64{{11, 13}, {14, 15}, {16, 17, 18}}, seqs(used.Running), "a finished starter comes along for context")
	assert.EqualValues(t, 3, used.PreviousTotal)
	assert.Equal(t, [][]int64{{11, 12}, {14}}, seqs(used.Previous), "the newest turn first; a running starter comes along")
	assert.Equal(t, 2, used.Previous[0].Turn)
	assert.Equal(t, agent.PhaseBuild, used.Previous[0].TurnMode)
	used, err = TaskAgentsUsed(f.ctx, task, 2, 2, 100)
	require.NoError(t, err)
	assert.Equal(t, [][]int64{{2, 3}}, seqs(used.Previous))
	assert.Equal(t, agent.PhaseReview, used.Previous[0].TurnMode)
}
