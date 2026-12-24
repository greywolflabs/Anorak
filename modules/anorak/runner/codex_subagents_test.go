// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/anorak/runner/codex/codextest"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCodexSubAgents: the adapter reports the sub-agents Codex starts (docs/anorak/agents.md, "Sub-agents"), a turn
// waits for them, and their commands ask as the main agent's do.
func TestCodexSubAgents(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	build := func(t *testing.T) *fakeServer {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Branch, f.lease.Decisions, f.lease.WithdrawApprovals = agent.PhaseBuild, "task/1-fix", agent.ApprovalOptions(), true
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
		return f
	}
	count := codextest.Sub{ID: "call_a", Thread: "thread-a", Path: "/root/count_files", Model: "gpt-fake-luna", Effort: "low", Role: "explorer"}
	inner := codextest.Sub{ID: "call_b", Thread: "thread-b", Path: "/root/count_files/deep"}

	t.Run("Reported", func(t *testing.T) {
		f := build(t)
		fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-fake-sol", Turn: func(turn *codextest.Turn, _ string) {
			turn.Usage(100, 40, 10)
			a := turn.Spawn(count)
			a.Notify(codex.NotifySettings, map[string]any{"threadSettings": map[string]any{"model": "other", "effort": "max"}})
			a.Plan("plan_a", "its own plan")
			a.Message("msg_a1", "commentary", "Looking.")
			a.Command("exec-1", "ls", "a.go", false)
			b := a.Spawn(inner)
			b.Command("exec-1", "ls deep", "b.go", false) // the same item ID in another thread
			b.Message("msg_b", "final_answer", "One deep.")
			a.Ended(b) // its end before its turn's
			b.Finish(codex.TurnCompleted, "")
			a.Usage(1000, 0, 50)
			a.Message("msg_a2", "final_answer", "Two files.")
			a.Finish(codex.TurnCompleted, "")
			turn.Ended(a)
			turn.Command("exec-1", "true", "", false)
			turn.Message("msg_1", "final_answer", "Counted.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, results, at := callsByID(f)
		require.Len(t, calls, 5)
		assert.Equal(t, &agent.SubAgentCall{Name: "count files", Type: "explorer", Model: "gpt-fake-luna", Effort: "low", Background: true}, calls["call_a"].SubAgent)
		assert.JSONEq(t, `{}`, string(calls["call_a"].Input), "Codex doesn't say what it asked")
		assert.Empty(t, calls["call_a"].Parent)
		assert.Equal(t, "call_a", calls["call_b"].Parent)
		assert.Equal(t, "deep", calls["call_b"].SubAgent.Name)
		ran := map[string]agent.ToolCall{} // which of them kept the shared ID depends on when Codex said who each is
		for _, c := range calls {
			var in map[string]string
			require.NoError(t, json.Unmarshal(c.Input, &in))
			ran[in["command"]] = c
		}
		assert.Equal(t, "call_a", ran["ls"].Parent)
		assert.Equal(t, "call_b", ran["ls deep"].Parent)
		assert.Contains(t, ran, "true")
		assert.Empty(t, ran["true"].Parent, "the main agent's own")
		assert.Less(t, at(agent.KindToolCall, "call_a"), at(agent.KindToolCall, ran["ls"].CallID))
		assert.Less(t, at(agent.KindToolCall, "call_b"), at(agent.KindToolCall, ran["ls deep"].CallID))
		assert.Equal(t, agent.ToolResult{CallID: "call_a", Status: agent.ToolOK, Output: "Two files.", SubAgent: &agent.SubAgentResult{Model: "gpt-fake-luna", Tokens: 1050, DurationMS: 1500}}, results["call_a"])
		assert.Equal(t, "One deep.", results["call_b"].Output)
		assert.Equal(t, "b.go", results[ran["ls deep"].CallID].Output)
		assert.Equal(t, []agent.MessageAgent{{Text: "Counted."}}, sent[agent.MessageAgent](f, agent.KindMessageAgent), "a sub-agent's texts stay out")
		done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, done, 1)
		assert.Equal(t, "gpt-fake-sol", done[0].Claims.ModelReported)
		assert.Empty(t, done[0].Claims.EffortReported)
		assert.Equal(t, int64(60), done[0].Claims.Usage.InputTokens)
		assert.Equal(t, int64(110), done[0].Claims.ContextWindow.UsedTokens)
	})

	t.Run("Old", func(t *testing.T) { // through 0.152.1
		f := build(t)
		old := codextest.Sub{ID: "call_a", Thread: "thread-a", Old: true, Prompt: "Count the files.\nAll of them.", Model: "gpt-fake-luna", Nickname: "Ada"}
		nameless := codextest.Sub{ID: "call_b", Thread: "thread-b", Old: true, Prompt: "Read it"}
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			a := turn.Spawn(old)
			a.Message("msg_a", "final_answer", "Two.")
			a.Finish(codex.TurnCompleted, "")
			b := turn.Spawn(nameless)
			b.Finish(codex.TurnCompleted, "")
			turn.Waited("call_w", b, "Read.")
			turn.Announce(codextest.Sub{ID: "call_c", Old: true, Prompt: "Never starts"})
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, results, _ := callsByID(f)
		require.Len(t, calls, 3, "a wait is no step")
		assert.Equal(t, "Ada", calls["call_a"].SubAgent.Name)
		assert.JSONEq(t, `{"prompt":"Count the files.\nAll of them."}`, string(calls["call_a"].Input))
		assert.Equal(t, "Two.", results["call_a"].Output)
		assert.Equal(t, "Read it", calls["call_b"].SubAgent.Name)
		assert.Equal(t, "Read.", results["call_b"].Output, "the answer the wait told")
		assert.Equal(t, agent.ToolError, results["call_c"].Status)
	})

	t.Run("TurnWaits", func(t *testing.T) {
		f := build(t)
		var early atomic.Bool
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			a := turn.Spawn(count)
			b := turn.Spawn(codextest.Sub{ID: "call_f", Thread: "thread-f", Path: "/root/fails"})
			c := turn.Spawn(codextest.Sub{ID: "call_i", Thread: "thread-i", Path: "/root/left"})
			c.Finish(codex.TurnInterrupted, "") // by the main agent, which never sends it more
			turn.Message("msg_1", "final_answer", "They work on.")
			turn.Later(func() {
				time.Sleep(200 * time.Millisecond)
				early.Store(len(sent[agent.TurnCompleted](f, agent.KindTurnCompleted)) > 0)
				b.Finish(codex.TurnFailed, "out of tokens")
				a.Message("msg_a", "final_answer", "Two.")
				a.Finish(codex.TurnCompleted, "")
				turn.Ended(a)
			})
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.False(t, early.Load(), "the turn waits for its sub-agents")
		_, results, _ := callsByID(f)
		assert.Equal(t, "Two.", results["call_a"].Output)
		assert.Equal(t, agent.ToolError, results["call_f"].Status)
		assert.Equal(t, "out of tokens", results["call_f"].Output)
		assert.NotContains(t, results, "call_i", "it stays unanswered")
	})

	t.Run("RunsAgain", func(t *testing.T) {
		f := build(t)
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			a := turn.Spawn(count)
			a.Finish(codex.TurnInterrupted, "")
			a = turn.Begin(count) // more input after an interrupt: the same run
			a.Message("msg_a", "final_answer", "Two.")
			a.Finish(codex.TurnCompleted, "")
			turn.Ended(a)
			a = turn.Begin(count) // more input after its answer: another
			a.Command("exec-2", "ls", "", false)
			a.Message("msg_b", "final_answer", "Three.")
			a.Finish(codex.TurnCompleted, "")
			turn.Ended(a)
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, results, _ := callsByID(f)
		require.Len(t, calls, 3)
		assert.Equal(t, "Two.", results["call_a"].Output)
		again := calls["exec-2"].Parent
		require.NotEqual(t, "call_a", again)
		assert.Equal(t, "count files", calls[again].SubAgent.Name)
		assert.Equal(t, "Three.", results[again].Output)
	})

	t.Run("AnnouncedLate", func(t *testing.T) { // at two depths, with slow answers about who they are
		f := build(t)
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowOnce })
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			slow, slower := count, inner
			slow.ReadWait, slower.ReadWait = make(chan struct{}), make(chan struct{})
			b := turn.Begin(slower)
			asked := make(chan string)
			go func() { asked <- b.Command("exec-b", "touch b", "", true) }()
			a := turn.Begin(slow)
			a.Announce(slower)
			turn.Announce(slow)
			time.Sleep(50 * time.Millisecond)
			close(slower.ReadWait)
			time.Sleep(50 * time.Millisecond)
			close(slow.ReadWait)
			assert.Equal(t, codex.Accept, <-asked)
			b.Finish(codex.TurnCompleted, "")
			a.Ended(b)
			a.Finish(codex.TurnCompleted, "")
			turn.Ended(a)
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		calls, _, at := callsByID(f)
		assert.Equal(t, "call_a", calls["call_b"].Parent)
		assert.Equal(t, "call_b", calls["exec-b"].Parent)
		assert.Less(t, at(agent.KindToolCall, "call_a"), at(agent.KindToolCall, "call_b"))
		assert.Less(t, at(agent.KindToolCall, "call_b"), at(agent.KindToolCall, "exec-b"))
		assert.Less(t, at(agent.KindToolCall, "exec-b"), at(agent.KindApprovalRequested, "exec-b"))
	})

	t.Run("Approvals", func(t *testing.T) {
		f := build(t)
		answerApprovals(f, func(tool string) agent.ApprovalDecision {
			if tool == "Edit" {
				return agent.Deny
			}
			return agent.AllowTask
		})
		var own bool
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			a, b := turn.Spawn(count), turn.Spawn(codextest.Sub{ID: "call_o", Thread: "thread-o", Path: "/root/other"})
			first := make(chan string)
			go func() { first <- a.Command("exec-a", "make test", "PASS", true) }()
			assert.Equal(t, codex.Decline, b.FileChange("patch-b", "a.go", true), "two at once, one after the other")
			assert.Equal(t, codex.Accept, <-first)
			assert.Equal(t, codex.Accept, b.Command("exec-b", "make test", "PASS", true), "the task's grant covers it")
			assert.Equal(t, codex.Accept, turn.Command("exec-1", "make test", "PASS", true))
			_, own = a.ToolCall("call_t", "read_task", map[string]any{"task": 1})
			for _, sub := range []*codextest.Turn{a, b} {
				sub.Finish(codex.TurnCompleted, "")
				turn.Ended(sub)
			}
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		cards := map[string]string{}
		for _, a := range sent[agent.ApprovalRequested](f, agent.KindApprovalRequested) {
			cards[a.CallID] = a.Parent
		}
		assert.Equal(t, map[string]string{"exec-a": "call_a", "patch-b": "call_o"}, cards)
		_, results, _ := callsByID(f)
		assert.Equal(t, agent.ToolDenied, results["patch-b"].Status)
		assert.False(t, own, "Anorak's own tools stay refused outside the session's thread")
	})

	t.Run("Declined", func(t *testing.T) {
		for name, set := range map[string]func(f *fakeServer){
			"never": func(f *fakeServer) {
				f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it", Permissions: agent.Permissions{agent.GroupCommands: agent.PermissionNever}})}
			},
			"plan": func(f *fakeServer) { f.lease.Mode = agent.PhasePlan },
		} {
			f := build(t)
			set(f)
			fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
				a := turn.Spawn(count)
				assert.Equal(t, codex.Decline, a.Command("exec-a", "make test", "", true), name)
				a.Finish(codex.TurnCompleted, "")
				turn.Ended(a)
			}}
			runCodex(t, f, nil, fake)
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), name)
			assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), name)
		}
	})

	t.Run("CardVoided", func(t *testing.T) { // its sub-agent's turn ends without Codex resolving the request
		f := build(t)
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			a := turn.Spawn(count)
			asked := make(chan string)
			go func() { asked <- a.Command("exec-a", "make test", "", true) }()
			for len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) == 0 {
				time.Sleep(10 * time.Millisecond)
			}
			a.Finish(codex.TurnFailed, "gone")
			assert.Equal(t, codex.Decline, <-asked)
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		require.Len(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), 1)
		assert.Len(t, sent[agent.ApprovalVoided](f, agent.KindApprovalVoided), 1)
	})

	t.Run("Stopped", func(t *testing.T) {
		for _, waits := range []bool{false, true} { // while the main agent works, and once only the sub-agent does
			f := build(t)
			var stop atomic.Bool
			f.renew = func(agent.RenewRequest) (int, any) {
				resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
				if stop.Load() {
					resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
				}
				return 200, resp
			}
			fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
				a := turn.Spawn(count)
				work := func() {
					go a.Command("exec-a", "sleep 100", "", true)
					stop.Store(true)
					a.WaitInterrupt()
					a.Finish(codex.TurnInterrupted, "")
				}
				if waits {
					turn.Later(work)
					return
				}
				work()
				turn.WaitInterrupt()
			}}
			runCodex(t, f, nil, fake)
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
			_, results, _ := callsByID(f)
			assert.NotContains(t, results, "call_a", "it stays unanswered")
			want := "thread-a thread-1"
			if waits {
				want = "thread-a"
			}
			assert.Equal(t, want, strings.Join(fake.Interrupted(), " "))
		}
	})
}

// TestCodexSubAgentCallIDs: a sub-agent's item can't take an ID another call of the turn has, however it is spelled.
func TestCodexSubAgentCallIDs(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch = agent.PhaseBuild, "task/1-fix"
	long := strings.Repeat("x", 140)
	fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
		a := turn.Spawn(codextest.Sub{ID: "a b", Thread: "thread-a", Path: "/root/a"})
		for _, id := range []string{"a_b", "a_b.2", long + "1", long + "2"} {
			a.Command(id, id, id, false)
		}
		a.Finish(codex.TurnCompleted, "")
		turn.Ended(a)
	}}
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	calls, results, _ := callsByID(f)
	require.Len(t, calls, 5)
	for id, c := range calls {
		assert.LessOrEqual(t, len(id), 128)
		if c.SubAgent == nil {
			var in map[string]string
			require.NoError(t, json.Unmarshal(c.Input, &in))
			assert.Equal(t, in["command"], results[id].Output, "each result closes its own call")
		}
	}
}
