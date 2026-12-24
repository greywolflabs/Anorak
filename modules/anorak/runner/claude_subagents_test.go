// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/claude/claudetest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// callsByID are the tool calls the server got, by call ID, and the index of each event by its call ID and kind.
func callsByID(f *fakeServer) (map[string]agent.ToolCall, map[string]agent.ToolResult, func(kind agent.Kind, id string) int) {
	calls, results := map[string]agent.ToolCall{}, map[string]agent.ToolResult{}
	for _, c := range sent[agent.ToolCall](f, agent.KindToolCall) {
		calls[c.CallID] = c
	}
	for _, r := range sent[agent.ToolResult](f, agent.KindToolResult) {
		results[r.CallID] = r
	}
	f.mu.Lock()
	events := slices.Clone(f.events)
	f.mu.Unlock()
	at := func(kind agent.Kind, id string) int {
		return slices.IndexFunc(events, func(e agent.RunnerEvent) bool {
			var d struct {
				CallID string `json:"call_id"`
			}
			return e.Kind == kind && json.Unmarshal(e.Data, &d) == nil && d.CallID == id
		})
	}
	return calls, results, at
}

// TestClaudeSubAgents: the adapter reports the sub-agents Claude Code starts (docs/anorak/agents.md, "Sub-agents"):
// their calls, steps and ends, in the order the record needs, and a turn waits for those in the background.
func TestClaudeSubAgents(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))

	t.Run("Foreground", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowOnce })
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent", "Read"}, Turn: func(turn *claudetest.Turn, _ string) {
			a := turn.SubAgent("toolu_a", map[string]any{"description": "Find the\nparser", "prompt": "Find where the parser lives", "subagent_type": "general purpose!", "model": "not a model"}, false)
			b := turn.SubAgent("toolu_b", map[string]any{"prompt": "Count the tests\nthen stop", "subagent_type": "Explore", "model": "haiku"}, false)
			a.Step("toolu_a1", "Read", map[string]string{"file_path": "parser.go"})
			b.Step("toolu_b1", "Read", map[string]string{"file_path": "parser_test.go"})
			a.StepResult("toolu_a1", "package parser", false)
			b.StepResult("toolu_b1", "package parser", false)
			a.Step("toolu_a2", "Bash", map[string]string{"command": "ls"}) // asks the person
			a.StepResult("toolu_a2", "parser.go", false)
			a.Text("SUB-AGENT TEXT")
			inner := a.SubAgent("toolu_in", map[string]any{"description": "Look deeper", "prompt": "Look deeper"}, false)
			inner.End("deeper")
			a.End("The parser is in parser.go")
			b.End("12 tests")
			turn.Text("Both answered.")
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, results, at := callsByID(f)

		assert.Equal(t, &agent.SubAgentCall{Name: "Find the parser", Type: "general_purpose_"}, calls["toolu_a"].SubAgent, "cleaned to the server's bounds, the model left out")
		assert.Equal(t, &agent.SubAgentCall{Name: "Count the tests", Type: "Explore", Model: "haiku"}, calls["toolu_b"].SubAgent, "named by the prompt's first line")
		assert.JSONEq(t, `{"description":"Find the\nparser","prompt":"Find where the parser lives","subagent_type":"general purpose!","model":"not a model"}`, string(calls["toolu_a"].Input))
		assert.Empty(t, calls["toolu_a"].Parent)
		assert.Equal(t, "toolu_a", calls["toolu_a1"].Parent)
		assert.Equal(t, "toolu_a", calls["toolu_a2"].Parent)
		assert.Equal(t, "toolu_b", calls["toolu_b1"].Parent, "two at once keep their own steps")
		assert.Less(t, at(agent.KindToolCall, "toolu_a"), at(agent.KindToolCall, "toolu_a1"))
		assert.Less(t, at(agent.KindToolCall, "toolu_b"), at(agent.KindToolCall, "toolu_b1"))

		assert.Equal(t, "toolu_a", calls["toolu_in"].Parent, "a sub-agent started by a sub-agent")
		assert.Equal(t, "Look deeper", calls["toolu_in"].SubAgent.Name)
		assert.Equal(t, &agent.SubAgentResult{Tokens: 5100, DurationMS: 7300}, results["toolu_in"].SubAgent, "its numbers from its notification")

		assert.Equal(t, agent.ToolOK, results["toolu_a"].Status)
		assert.Equal(t, "The parser is in parser.go", results["toolu_a"].Output, "the answer, without the note the CLI adds")
		assert.Equal(t, &agent.SubAgentResult{Model: "claude-sonnet-5-5", Tokens: 5100, DurationMS: 7300, Steps: 2}, results["toolu_a"].SubAgent)
		assert.Nil(t, results["toolu_a1"].SubAgent)

		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 1)
		assert.Equal(t, "toolu_a2", approvals[0].CallID)
		assert.Equal(t, "toolu_a", approvals[0].Parent, "the sub-agent that asks")

		for _, m := range sent[agent.MessageAgent](f, agent.KindMessageAgent) {
			assert.NotContains(t, m.Text, "SUB-AGENT TEXT", "a sub-agent's text stays out")
		}
	})

	t.Run("StepBeforeItsCall", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent"}, Turn: func(turn *claudetest.Turn, _ string) {
			step := func(parent, id string) {
				turn.Write(map[string]any{"type": "assistant", "parent_tool_use_id": parent, "session_id": "s", "message": map[string]any{
					"id": "m_" + id, "model": "claude-sonnet-5-5", "role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": id, "name": "Read", "input": map[string]string{"file_path": "x"}}},
				}})
				turn.Write(map[string]any{"type": "user", "parent_tool_use_id": parent, "session_id": "s", "message": map[string]any{
					"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": "x", "is_error": false}},
				}})
			}
			step("toolu_late", "toolu_early")
			step("toolu_never", "toolu_lost")
			turn.SubAgent("toolu_late", map[string]any{"description": "Late", "prompt": "p"}, false).End("done")
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, _, at := callsByID(f)
		assert.Equal(t, "toolu_late", calls["toolu_early"].Parent)
		assert.Less(t, at(agent.KindToolCall, "toolu_late"), at(agent.KindToolCall, "toolu_early"), "held until its call is out")
		assert.Less(t, at(agent.KindToolCall, "toolu_early"), at(agent.KindToolResult, "toolu_early"))
		assert.Empty(t, calls["toolu_lost"].Parent, "a call that never came: sent at the turn's end without it")
		assert.Positive(t, at(agent.KindToolResult, "toolu_lost"))
	})

	t.Run("Background", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		release := make(chan struct{})
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent", "Glob"}, Turn: func(turn *claudetest.Turn, _ string) {
			a := turn.SubAgent("toolu_a", map[string]any{"description": "Count files", "prompt": "Count the Go files", "subagent_type": "Explore"}, true)
			turn.Text("Started a sub-agent.")
			a.Step("toolu_a1", "Glob", map[string]string{"pattern": "**/*.go"})
			a.StepResult("toolu_a1", "a.go\nb.go", false)
			a.Text("There are 2 Go files.")
			turn.Later(func(*claudetest.Turn) {
				<-release
				a.End("")
			})
		}})
		require.Eventually(t, func() bool {
			_, results, _ := callsByID(f)
			_, stepped := results["toolu_a1"]
			return stepped
		}, 5*time.Second, 10*time.Millisecond)
		time.Sleep(200 * time.Millisecond) // the main agent's result came meanwhile
		assert.NotContains(t, f.kinds(), agent.KindTurnCompleted, "the turn waits for its sub-agent")
		_, results, _ := callsByID(f)
		assert.NotContains(t, results, "toolu_a", "the launch isn't its end")
		close(release)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))

		calls, results, at := callsByID(f)
		assert.True(t, calls["toolu_a"].SubAgent.Background, "from its launch")
		assert.Equal(t, agent.ToolOK, results["toolu_a"].Status)
		assert.Equal(t, "There are 2 Go files.", results["toolu_a"].Output, "its last message")
		assert.Equal(t, &agent.SubAgentResult{Model: "claude-sonnet-5-5", Tokens: 5100, DurationMS: 7300, Steps: 1}, results["toolu_a"].SubAgent)
		texts := sent[agent.MessageAgent](f, agent.KindMessageAgent)
		require.NotEmpty(t, texts)
		assert.Equal(t, "passed on", texts[len(texts)-1].Text, "the CLI's own follow-up turn is this turn's")
		assert.Less(t, at(agent.KindToolResult, "toolu_a"), len(f.kinds())-1)
		done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, done, 1)
		assert.Equal(t, int64(2*(4+9572)), done[0].Claims.Usage.InputTokens, "the usage of both results")
		assert.InDelta(t, 2*0.0024, *done[0].Claims.Usage.CostUSD, 1e-9, "the running total the last result says, not the totals summed")
	})

	t.Run("Stopped", func(t *testing.T) {
		for _, background := range []bool{false, true} {
			f := newFakeServer(t)
			f.lease.Mode = agent.PhaseBuild
			var waiting atomic.Bool
			f.renew = func(agent.RenewRequest) (int, any) {
				resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
				if waiting.Load() {
					resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
				}
				return 200, resp
			}
			runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent", "Read"}, Turn: func(turn *claudetest.Turn, _ string) {
				a := turn.SubAgent("toolu_a", map[string]any{"description": "Read", "prompt": "Read it"}, background)
				a.Step("toolu_a1", "Read", map[string]string{"file_path": "a.go"})
				a.StepResult("toolu_a1", "package a", false)
				if !background {
					waiting.Store(true)
					turn.WaitInterrupt()
					a.Stopped()
					return
				}
				turn.Later(func(t *claudetest.Turn) { // the main agent's result is out: the turn waits
					waiting.Store(true)
					t.WaitInterrupt()
					a.Stopped()
				})
			}})
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "background %v", background)
			_, results, _ := callsByID(f)
			assert.NotContains(t, results, "toolu_a", "it stays unanswered (background %v)", background)
			assert.Contains(t, results, "toolu_a1")
		}
	})
	t.Run("AskFirst", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowOnce })
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent"}, Turn: func(turn *claudetest.Turn, _ string) {
			a := turn.SubAgent("toolu_a", map[string]any{"description": "Look", "prompt": "p"}, false)
			a.StepAskFirst("toolu_a1", "Bash", map[string]string{"command": "ls"})
			a.StepResult("toolu_a1", "a.go", false)
			a.End("done")
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, _, at := callsByID(f)
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 1)
		assert.Equal(t, "toolu_a", approvals[0].Parent, "asked before its message: still under the sub-agent")
		assert.Less(t, at(agent.KindToolCall, "toolu_a"), at(agent.KindApprovalRequested, "toolu_a1"))
		assert.Equal(t, "toolu_a", calls["toolu_a1"].Parent)
	})

	t.Run("LaunchFallbacks", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.Deny })
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Turn: func(turn *claudetest.Turn, _ string) {
			turn.Write(map[string]any{"type": "assistant", "parent_tool_use_id": nil, "session_id": "s", "message": map[string]any{
				"id": "m_x", "model": "claude-opus-5-5", "role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "toolu_x", "name": "Agent", "input": map[string]any{"description": "Bg", "prompt": "p", "run_in_background": true}}},
			}})
			turn.Write(map[string]any{"type": "user", "parent_tool_use_id": nil, "session_id": "s", "tool_use_result": map[string]any{"isAsync": true, "status": "async_launched", "agentId": "agent_x"}, "message": map[string]any{
				"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_x", "content": "Async agent launched successfully.", "is_error": false}},
			}})
			assert.Nil(t, turn.SubAgent("toolu_d", map[string]any{"description": "Denied", "prompt": "p"}, false))
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "no task_started: nothing to wait for")
		calls, results, _ := callsByID(f)
		assert.True(t, calls["toolu_x"].SubAgent.Background, "as its input asked")
		assert.Equal(t, agent.ToolOK, results["toolu_x"].Status, "with no launch seen, the launch is its end")
		assert.True(t, results["toolu_x"].SubAgent.LaunchedOnly, "and says so")
		require.NotNil(t, calls["toolu_d"].SubAgent)
		assert.Nil(t, results["toolu_d"].SubAgent, "a denied start isn't a launch")
		assert.NotEqual(t, agent.ToolOK, results["toolu_d"].Status, "a denied start is answered")
	})

	t.Run("ErrorWhileWaiting", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Agent"}, Turn: func(turn *claudetest.Turn, _ string) {
			a := turn.SubAgent("toolu_a", map[string]any{"description": "Wait", "prompt": "p"}, true)
			turn.Later(func(t *claudetest.Turn) { // then the CLI's follow-up turn writes a second result
				t.Write(map[string]any{"type": "result", "subtype": "error_max_turns", "is_error": true, "session_id": "s"}) // not retried
				a.End("late")
			})
		}})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		time.Sleep(200 * time.Millisecond) // the late result came meanwhile
		ends := 0
		for _, k := range f.kinds() {
			if k == agent.KindTurnCompleted || k == agent.KindTurnFailed {
				ends++
			}
		}
		assert.Equal(t, 1, ends, "one end, the later result ignored")
		_, results, _ := callsByID(f)
		assert.NotContains(t, results, "toolu_a", "the sub-agent whose end was never seen stays unanswered")
	})
}
