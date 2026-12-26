// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/claude"
	"gitea.dev/modules/anorak/runner/claude/claudetest"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runClaude runs the Claude Code adapter against the server, in a sandbox whose program is the fake CLI, and answers
// the argument lists the CLI was started with.
func runClaude(t *testing.T, f *fakeServer, cfg *runner.Config, fake *claudetest.Fake) chan []string {
	args := make(chan []string, 4)
	runClaudeIn(t, f, cfg, &fakeSandbox{start: func(a []string) (*runner.Process, error) {
		args <- a
		fake.Start(a)
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}})
	return args
}

// kill ends the fake CLI as stopping a program does: its input and output go.
func kill(stdin io.WriteCloser, stdout io.ReadCloser) error {
	_ = stdout.Close()
	return stdin.Close()
}

// runClaudeIn runs the adapter in the sandbox, and answers the runner's log.
func runClaudeIn(t *testing.T, f *fakeServer, cfg *runner.Config, sb runner.Sandbox) *syncWriter {
	if cfg == nil {
		cfg = &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	}
	engine := &claude.Engine{Logins: []agent.Login{agent.LoginSubscription}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var log syncWriter
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, &log).WithSandbox(sb).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	return &log
}

func envelope(kind agent.Kind, actor agent.ActorType, data any) agent.Envelope {
	b, _ := json.Marshal(data)
	return agent.Envelope{V: agent.EnvelopeVersion, Task: 1, Time: time.Now(), Kind: kind, Actor: agent.Actor{Type: actor}, Data: b}
}

// answerApprovals answers every approval request the server got with what decide says for its tool.
func answerApprovals(f *fakeServer, decide func(tool string) agent.ApprovalDecision) {
	f.renew = func(agent.RenewRequest) (int, any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
		for _, e := range f.events {
			var d agent.ApprovalRequested
			if e.Kind == agent.KindApprovalRequested && json.Unmarshal(e.Data, &d) == nil {
				resp.Cursor++
				resp.Commands = append(resp.Commands, agent.Command{ID: e.ID, Seq: resp.Cursor, Op: agent.CommandAnswer, RequestID: d.RequestID, Decision: decide(d.Tool)})
			}
		}
		return 200, resp
	}
}

// answerLaterCards allows once every card but the first, which its engine gives up.
func answerLaterCards(f *fakeServer) {
	f.renew = func(agent.RenewRequest) (int, any) {
		f.mu.Lock()
		defer f.mu.Unlock()
		resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
		cards := 0
		for _, e := range f.events {
			var d agent.ApprovalRequested
			if e.Kind == agent.KindApprovalRequested && json.Unmarshal(e.Data, &d) == nil {
				if cards++; cards > 1 {
					resp.Cursor++
					resp.Commands = append(resp.Commands, agent.Command{ID: e.ID, Seq: resp.Cursor, Op: agent.CommandAnswer, RequestID: d.RequestID, Decision: agent.AllowOnce})
				}
			}
		}
		return 200, resp
	}
}

// sent are the events the server got, by kind, decoded as T.
func sent[T any](f *fakeServer, kind agent.Kind) []T {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []T
	for _, e := range f.events {
		var v T
		if e.Kind == kind && json.Unmarshal(e.Data, &v) == nil {
			out = append(out, v)
		}
	}
	return out
}

func waitEnd(t *testing.T, f *fakeServer) agent.Kind {
	t.Helper()
	var last agent.Kind
	require.Eventually(t, func() bool {
		kinds := f.kinds()
		if len(kinds) > 0 {
			last = kinds[len(kinds)-1]
		}
		return last == agent.KindTurnCompleted || last == agent.KindTurnFailed
	}, 5*time.Second, 10*time.Millisecond)
	return last
}

// chunks cuts s into pieces of n bytes, as a stream may split a secret.
func chunks(s string, n int) []string {
	var out []string
	for len(s) > n {
		out = append(out, s[:n])
		s = s[n:]
	}
	return append(out, s)
}

// TestClaudeBuildTurn runs a build turn through the adapter and the runner's real sinks: streamed and whole texts
// carrying every secret fixture, a Bash command the person allowed for the task earlier, an edit the person allows
// once, a write they deny, a read the CLI's own rules allow, and the claims of the result.
func TestClaudeBuildTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Model, f.lease.Branch, f.lease.BaseBranch = agent.PhaseBuild, "claude-opus-5-5", "task/1-fix", "main"
	f.lease.CredentialOwner, f.lease.Repo = 2, agent.LeaseRepo{ID: 7, Owner: "tj", Name: "app"}
	earlier := uuid.Must(uuid.NewV7()).String()
	f.conversation = []agent.Envelope{
		envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix the bug", Text: "Find the bug"}),
		envelope(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "toolu_0", Tool: "Bash", Title: "Run the tests", Input: json.Value(`{"command":"make test"}`)}),
		envelope(agent.KindApprovalRequested, agent.ActorAgent, agent.ApprovalRequested{RequestID: earlier, CallID: "toolu_0", Tool: "Bash", Options: []agent.ApprovalDecision{agent.AllowTask}}),
		envelope(agent.KindApprovalAnswered, agent.ActorUser, agent.ApprovalAnswered{RequestID: earlier, Decision: agent.AllowTask}),
		envelope(agent.KindMessageAgent, agent.ActorAgent, agent.MessageAgent{Text: "It is in the parser."}),
		envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Now fix it", Mode: agent.PhaseBuild}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
	}
	answerApprovals(f, func(tool string) agent.ApprovalDecision {
		return map[string]agent.ApprovalDecision{"Edit": agent.AllowOnce, "Write": agent.Deny}[tool]
	})
	var streamed strings.Builder
	f.deltaBodies = func(b agent.DeltaBatch) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, d := range b.Deltas {
			streamed.WriteString(d.Text)
		}
	}
	var decisions []claudetest.Decision
	fake := &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Allowed: []string{"Read"}, Turn: func(turn *claudetest.Turn, _ string) {
		turn.Text(chunks("Fixing it: "+allSecrets(true), 7)...)
		decisions = append(decisions, turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "make test", "description": "Run the tests"}))
		turn.ToolResult("toolu_1", "PASS "+agenttest.SecretFixtures[0].Text, false)
		decisions = append(decisions, turn.ToolUse("toolu_2", "Edit", map[string]string{"file_path": "parser.go"}))
		turn.ToolResult("toolu_2", "edited", false)
		decisions = append(decisions, turn.ToolUse("toolu_3", "Write", map[string]string{"file_path": "notes.txt"}))
		turn.ToolResult("toolu_3", "The person denied this.", true)
		decisions = append(decisions, turn.ToolUse("toolu_4", "Read", map[string]string{"file_path": "parser.go"}))
		turn.ToolResult("toolu_4", "package parser", false)
		turn.Text("Fixed.")
	}}
	args := runClaude(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))

	argv := strings.Join(<-args, " ")
	assert.Contains(t, argv, "--input-format stream-json --output-format stream-json")
	assert.Contains(t, argv, "--permission-prompt-tool stdio")
	assert.Contains(t, argv, "--model=claude-opus-5-5")
	assert.Contains(t, argv, "--session-id ")
	assert.Contains(t, argv, "task/1-fix")
	assert.NotContains(t, argv, "--permission-mode", "a build turn keeps the account's own mode")
	prompt := fake.UserTexts()
	require.Len(t, prompt, 1)
	assert.Contains(t, prompt[0], "[you] It is in the parser.")
	assert.True(t, strings.HasSuffix(prompt[0], "</conversation>\n\nNow fix it"), prompt[0])

	require.Len(t, decisions, 4)
	assert.Equal(t, claude.Allow, decisions[0].ViaHook, "the person allowed this command for the task")
	assert.Equal(t, claude.Allow, decisions[1].Behavior)
	assert.Equal(t, claude.Deny, decisions[2].Behavior)
	assert.Equal(t, claude.Allow, decisions[3].Behavior)

	var kinds []agent.Kind
	for _, k := range f.kinds() {
		if k != agent.KindMessageAgent {
			kinds = append(kinds, k)
		}
	}
	assert.Equal(t, []agent.Kind{
		agent.KindToolCall, agent.KindToolResult,
		agent.KindToolCall, agent.KindApprovalRequested, agent.KindToolResult,
		agent.KindToolCall, agent.KindApprovalRequested, agent.KindToolResult,
		agent.KindToolCall, agent.KindToolResult, agent.KindTurnCompleted,
	}, kinds)
	approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
	require.Len(t, approvals, 2)
	assert.True(t, agent.ValidID(approvals[0].RequestID))
	assert.Equal(t, "toolu_2", approvals[0].CallID)
	assert.Equal(t, "Edit", approvals[0].Tool)
	assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.AllowTask, agent.Deny}, approvals[0].Options, "what a lease without decisions, an older server's, takes")
	results := sent[agent.ToolResult](f, agent.KindToolResult)
	require.Len(t, results, 4)
	assert.Equal(t, []agent.ToolStatus{agent.ToolOK, agent.ToolOK, agent.ToolDenied, agent.ToolOK}, []agent.ToolStatus{results[0].Status, results[1].Status, results[2].Status, results[3].Status})
	calls := sent[agent.ToolCall](f, agent.KindToolCall)
	assert.Equal(t, "Run the tests", calls[0].Title)

	done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
	require.Len(t, done, 1)
	claims := done[0].Claims
	require.NotNil(t, claims)
	assert.Equal(t, "0.0.0-fake", claims.EngineVersion, "the version the CLI reports")
	assert.Equal(t, "claude-opus-5-5", claims.ModelReported)
	assert.Equal(t, int64(4+9572), claims.Usage.InputTokens)
	assert.Equal(t, int64(33340), claims.Usage.CacheReadTokens)
	require.NotNil(t, claims.Usage.CostUSD)
	assert.Equal(t, &agent.ContextWindow{UsedTokens: 2 + 12000 + 500, WindowTokens: 200000}, claims.ContextWindow, "the main chain's last request, in the model's window")

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Contains(t, streamed.String(), "Fixing it: ", "the text streamed")
	assert.Contains(t, streamed.String(), "[REDACTED:")
	agenttest.AssertNoSecrets(t, f.bodies.String())
	assert.NotContains(t, f.bodies.String(), claudetest.Account)
}

// TestClaudePlanTurn runs planning turns: file edits never run whatever the CLI's rules allow, commands ask the person
// whatever the CLI's rules allow, the runner's lookups run without asking, and a plan from ExitPlanMode, never the final
// answer, becomes the next revision, which the turn's end names.
func TestClaudePlanTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	first := uuid.Must(uuid.NewV7()).String()
	plan := func(t *testing.T, script func(*claudetest.Turn) []claudetest.Decision) (*fakeServer, []string, []claudetest.Decision, *claudetest.Fake) {
		f := newFakeServer(t)
		f.conversation = []agent.Envelope{
			envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Cache", Text: "Plan a cache"}),
			envelope(agent.KindPlanRevised, agent.ActorAgent, agent.PlanRevised{RevisionID: first, Number: 1, Text: "A big cache"}),
			envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Make it smaller", Mode: agent.PhasePlan}),
		}
		var decisions []claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Model: "m", Allowed: []string{"Read", "Edit"}, Turn: func(turn *claudetest.Turn, _ string) {
			decisions = script(turn)
		}}
		args := runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		return f, <-args, decisions, fake
	}

	t.Run("ExitPlanMode", func(t *testing.T) {
		f, args, decisions, _ := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			d := []claudetest.Decision{
				turn.ToolUse("toolu_1", "Read", map[string]string{"file_path": "cache.go"}),
				turn.ToolUse("toolu_2", "Edit", map[string]string{"file_path": "cache.go"}),
				turn.ToolUse("toolu_3", "ExitPlanMode", map[string]string{"plan": "1. A small cache"}),
			}
			turn.ToolResult("toolu_2", "refused", true)
			turn.Text("The plan is ready.")
			return d
		})
		assert.Contains(t, strings.Join(args, " "), "--permission-mode plan")
		assert.Equal(t, claude.Allow, decisions[0].Behavior)
		assert.Equal(t, claude.Deny, decisions[1].ViaHook, "the account's rules allow edits, but a planning turn changes nothing")
		assert.Equal(t, claude.Deny, decisions[2].ViaHook)
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
		assert.Equal(t, agent.ToolDenied, sent[agent.ToolResult](f, agent.KindToolResult)[0].Status)
		revs := sent[agent.PlanRevised](f, agent.KindPlanRevised)
		require.Len(t, revs, 1)
		assert.Equal(t, "1. A small cache", revs[0].Text)
		assert.Equal(t, 2, revs[0].Number)
		assert.Equal(t, first, revs[0].BasedOn)
		assert.True(t, agent.ValidID(revs[0].RevisionID))
		assert.Equal(t, revs[0].RevisionID, sent[agent.TurnCompleted](f, agent.KindTurnCompleted)[0].PlanRevision)
	})

	t.Run("PlanFile", func(t *testing.T) { // the CLI's plan mode writes the plan to its plans folder, then passes none
		f, _, decisions, _ := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			return []claudetest.Decision{
				turn.ToolUse("toolu_1", "Write", map[string]string{"file_path": "/fake/config/plans/cache.md", "content": "1. A big cache"}),
				turn.ToolUse("toolu_2", "Edit", map[string]string{"file_path": "/fake/config/plans/cache.md", "old_string": "big", "new_string": "small"}),
				turn.ToolUse("toolu_3", "Write", map[string]string{"file_path": "/fake/config/plans/../cache.md", "content": "x"}),
				turn.ToolUse("toolu_4", "Write", map[string]string{"file_path": "/fake/cwd/plans/cache.md", "content": "x"}),
				turn.ToolUse("toolu_5", "Edit", map[string]string{"file_path": "/fake/config/plans/cache.md", "old_string": "c", "new_string": "k"}), // twice in the draft
				turn.ToolUse("toolu_6", "MultiEdit", map[string]any{"file_path": "/fake/config/plans/cache.md", "edits": []map[string]any{
					{"old_string": "small", "new_string": "tiny"}, {"old_string": "missing", "new_string": "x"},
				}}),
				turn.ToolUse("toolu_7", "Edit", map[string]string{"file_path": "/fake/config/plans/notes.md", "old_string": "small", "new_string": "huge"}),
				turn.ToolUse("toolu_8", "Write", map[string]string{"file_path": "/fake/cwd/x.go", "File_Path": "/fake/config/plans/x.md"}),
				turn.ToolUse("toolu_9", "NotebookEdit", map[string]string{"notebook_path": "/fake/cwd/n.ipynb", "file_path": "/fake/config/plans/x.md"}),
				turn.ToolUse("toolu_10", "Write", map[string]string{"file_path": "/fake/config/plans/notes.md"}),
				turn.ToolUse("toolu_11", "ExitPlanMode", map[string]string{}),
			}
		})
		assert.Equal(t, claude.Allow, decisions[0].ViaHook)
		assert.Equal(t, claude.Allow, decisions[1].ViaHook)
		assert.Equal(t, claude.Deny, decisions[2].ViaHook, "only right in the plans folder")
		assert.Equal(t, claude.Deny, decisions[3].ViaHook)
		for _, i := range []int{4, 5, 6, 9} {
			assert.Equal(t, claude.Allow, decisions[i].ViaHook, "allowed, and only followed when the CLI would take it")
		}
		assert.Equal(t, claude.Deny, decisions[7].ViaHook, "names match exactly")
		assert.Equal(t, claude.Deny, decisions[8].ViaHook, "the notebook tool names no plan file")
		revs := sent[agent.PlanRevised](f, agent.KindPlanRevised)
		require.Len(t, revs, 1)
		assert.Equal(t, "1. A small cache", revs[0].Text, "edits the CLI refuses, another file's, and a Write without content leave the draft")
	})

	t.Run("NewPlanFile", func(t *testing.T) {
		f, _, _, _ := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			return []claudetest.Decision{
				turn.ToolUse("toolu_1", "Write", map[string]string{"file_path": "/fake/config/plans/a.md", "content": "1. A"}),
				turn.ToolUse("toolu_2", "Write", map[string]string{"file_path": "/fake/config/plans/b.md", "content": "1. B"}),
				turn.ToolUse("toolu_3", "ExitPlanMode", map[string]string{}),
			}
		})
		revs := sent[agent.PlanRevised](f, agent.KindPlanRevised)
		require.Len(t, revs, 1)
		assert.Equal(t, "1. B", revs[0].Text, "the latest Write's file")
	})

	t.Run("Lookups", func(t *testing.T) {
		var answer string
		var failed bool
		f, args, decisions, fake := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			d, text, isError := turn.MCPToolUse("toolu_1", "mcp__anorak__list_tasks", map[string]any{})
			answer, failed = text, isError
			turn.Text("1. A small cache")
			return []claudetest.Decision{d}
		})
		assert.Contains(t, strings.Join(args, " "), `--mcp-config {"mcpServers":{"anorak":{"type":"sdk","name":"anorak"}}}`)
		assert.Equal(t, []string{
			"mcp__anorak__list_tasks", "mcp__anorak__read_task", "mcp__anorak__close_task", "mcp__anorak__suggest_replies", "mcp__anorak__set_headline",
			"mcp__anorak__list_saved_work", "mcp__anorak__fetch_saved_work",
		}, fake.MCPTools(), "the saved-work tools with a sandbox that imports saves")
		assert.Equal(t, claude.Allow, decisions[0].Behavior)
		assert.Equal(t, 1, fake.Prompts(), "the CLI asked about the MCP tool after the hook allowed it")
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), "the adapter allowed it")
		assert.False(t, failed)
		assert.True(t, strings.HasPrefix(answer, "Reference only"), answer)
		assert.Contains(t, answer, `"index":2`)
		calls := sent[agent.ToolCall](f, agent.KindToolCall)
		require.Len(t, calls, 1)
		assert.Equal(t, "mcp__anorak__list_tasks", calls[0].Tool)
		assert.Equal(t, agent.ToolOK, sent[agent.ToolResult](f, agent.KindToolResult)[0].Status)
	})

	t.Run("Answer", func(t *testing.T) {
		f, _, _, _ := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			turn.Text("A cache keeps the last reads.")
			return nil
		})
		assert.Empty(t, sent[agent.PlanRevised](f, agent.KindPlanRevised), "an answer is no plan")
		assert.Empty(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted)[0].PlanRevision)
	})

	t.Run("Commands", func(t *testing.T) {
		f := newFakeServer(t)
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowOnce })
		var decisions []claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Allowed: []string{"Bash", "Grep"}, Turn: func(turn *claudetest.Turn, _ string) {
			decisions = append(decisions, turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "touch probe"}))
			decisions = append(decisions, turn.ToolUse("toolu_2", "Grep", map[string]string{"pattern": "cache"}))
		}}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		require.Len(t, decisions, 2)
		assert.Equal(t, claude.Ask, decisions[0].ViaHook, "the account's rules allow the command, but a planning turn asks")
		assert.Equal(t, claude.Allow, decisions[0].Behavior, "the person allowed it")
		assert.Empty(t, decisions[1].ViaHook, "a reading tool follows the CLI's rules")
		assert.Equal(t, claude.Allow, decisions[1].Behavior)
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 1)
		assert.Equal(t, "Bash", approvals[0].Tool)
	})

	t.Run("EmptyPlan", func(t *testing.T) {
		var decision claudetest.Decision
		f, _, _, _ := plan(t, func(turn *claudetest.Turn) []claudetest.Decision {
			decision = turn.ToolUse("toolu_1", "ExitPlanMode", map[string]string{})
			return nil
		})
		assert.Equal(t, claude.Deny, decision.ViaHook)
		assert.Contains(t, decision.Message, "got no plan")
		assert.Empty(t, sent[agent.PlanRevised](f, agent.KindPlanRevised))
	})
}

// TestClaudeTurnEnds covers how else a turn ends or goes on: a CLI that isn't signed in fails it for good, an
// interrupt from the person completes it, and after a crash the CLI's own session carries it on.
func TestClaudeTurnEnds(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	t.Run("LoginRequired", func(t *testing.T) {
		f := newFakeServer(t)
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			turn.End(map[string]any{"subtype": claude.ResultSuccess, "is_error": true, "result": "Not logged in · Please run /login"})
		}})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, []agent.TurnFailed{{Reason: "login_required"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
	})

	t.Run("ModelServerGone", func(t *testing.T) {
		for server, want := range map[bool]agent.TurnFailed{
			true:  {Reason: agent.FailModelServerUnreachable, Retryable: true},
			false: {Reason: "engine_error", Retryable: true}, // a sign-in turn's connection error stays an engine error
		} {
			f := newFakeServer(t)
			if server {
				f.lease.Login, f.lease.ModelServer = agent.LoginModelServer, &agent.LeaseModelServer{Name: "home-ollama", URL: "http://gpu.lan:11434", Kind: agent.KindAnthropic}
			}
			runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
				turn.End(map[string]any{
					"subtype": claude.ResultSuccess, "is_error": true, "terminal_reason": "api_error",
					"result": "API Error: Connection refused — a firewall or proxy may be blocking it (ECONNREFUSED)",
				})
			}})
			require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
			assert.Equal(t, []agent.TurnFailed{want}, sent[agent.TurnFailed](f, agent.KindTurnFailed), "server %v", server)
		}
	})

	t.Run("Interrupt", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		f.renew = func(agent.RenewRequest) (int, any) {
			resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			if slices.Contains(f.kinds(), agent.KindMessageAgent) {
				resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
			}
			return 200, resp
		}
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			turn.Text("Working on it")
			turn.WaitInterrupt()
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "the person ended the step")
	})

	t.Run("Resume", func(t *testing.T) {
		f := newFakeServer(t)
		f.polled, f.lease.Mode = true, agent.PhaseBuild
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		id := uuid.NewString()
		b, err := json.Marshal(map[string]any{"lease": f.lease, "engine_state": map[string]any{"session_id": id, "cost": 0.5, "tokens": map[string]any{"": map[string]any{"input": 50, "output": 900}}, "ended": true, "compacted": true}})
		require.NoError(t, err)
		spool := filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json")
		require.NoError(t, os.WriteFile(spool, b, 0o600))
		var answer string
		fake := &claudetest.Fake{SessionID: id, Costs: map[string]float64{id: 0.5}, Totals: map[string]map[string]claude.ModelUsage{id: {"": {InputTokens: 50, OutputTokens: 900}}}, Turn: func(turn *claudetest.Turn, _ string) {
			b, _ := os.ReadFile(spool)
			assert.NotContains(t, string(b), `"ended"`, "a resumed turn is kept only once its own end saved its total")
			assert.Contains(t, string(b), `"compacted":true`, "a compaction before the restart stays with the session")
			_, answer, _ = turn.MCPToolUse("toolu_1", "mcp__anorak__read_task", map[string]any{"task": 2})
		}}
		args := runClaude(t, f, cfg, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, strings.Join(<-args, " "), "--resume "+id)
		assert.Contains(t, answer, "do something else", "a resumed session has the runner's tools too")
		assert.Contains(t, fake.UserTexts()[0], "Carry on with the turn where it left off")
		done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, done, 1)
		assert.InDelta(t, 0.0024, *done[0].Claims.Usage.CostUSD, 1e-9, "what the attempt added to the session's total")
		assert.Equal(t, agent.Usage{InputTokens: 4 + 9572, OutputTokens: 88, CacheReadTokens: 33340, CostUSD: done[0].Claims.Usage.CostUSD}, *done[0].Claims.Usage, "and to its tokens")
	})

	t.Run("NoResumeAfterPublishing", func(t *testing.T) {
		// the conversation holds neither what went out before the crash nor its numbers: a fresh attempt carries on
		f := newFakeServer(t)
		f.polled = true
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		b, err := json.Marshal(map[string]any{"lease": f.lease, "engine_state": map[string]any{"session_id": uuid.NewString(), "published": true}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json"), b, 0o600))
		args := make(chan []string, 1)
		sb := &fakeSandbox{start: func(a []string) (*runner.Process, error) {
			args <- a
			return nil, errors.New("not started")
		}}
		log := runClaudeIn(t, f, cfg, sb)
		require.Eventually(t, func() bool { return strings.Contains(log.String(), "the engine can't resume") }, 5*time.Second, 10*time.Millisecond)
		assert.Empty(t, args, "the CLI never started")
	})

	t.Run("OneApprovalAtATime", func(t *testing.T) {
		// parallel calls of one tool: the second waits for the first's answer, whose allow_task then covers it
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		var answering atomic.Bool
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowTask })
		answer := f.renew
		f.renew = func(r agent.RenewRequest) (int, any) {
			if !answering.Load() {
				return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			}
			return answer(r)
		}
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			var wg sync.WaitGroup
			for _, id := range []string{"toolu_1", "toolu_2"} {
				wg.Go(func() { turn.ToolUse(id, "Edit", map[string]string{"file_path": id}) })
			}
			wg.Wait()
		}}
		runClaude(t, f, nil, fake)
		asked := func() int { return len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) }
		require.Eventually(t, func() bool { return fake.Prompts() == 2 && asked() == 1 }, 5*time.Second, 10*time.Millisecond, "both calls asked")
		assert.Never(t, func() bool { return asked() > 1 }, 300*time.Millisecond, 10*time.Millisecond, "the server takes one approval at a time")
		answering.Store(true)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, 1, asked(), "the grant covered the waiting call")
	})

	t.Run("AllowAll", func(t *testing.T) {
		// allow_all on one tool's call covers the next call of another tool
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Decisions = agent.PhaseBuild, agent.ApprovalOptions()
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowAll })
		var decisions []claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			decisions = append(decisions, turn.ToolUse("toolu_1", "Edit", map[string]string{"file_path": "a.go"}))
			decisions = append(decisions, turn.ToolUse("toolu_2", "Bash", map[string]string{"command": "make test"}))
		}}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 1, "asked once")
		assert.Equal(t, agent.ApprovalOptions(), approvals[0].Options)
		require.Len(t, decisions, 2)
		assert.Equal(t, claude.Allow, decisions[0].Behavior)
		assert.Equal(t, claude.Allow, decisions[1].Behavior, "another tool, unasked")
	})

	t.Run("EffortBeforeCheck", func(t *testing.T) {
		// before the host read the CLI's --help, as right after a restart, the CLI gets the effort and decides
		f := newFakeServer(t)
		f.lease.Effort = "high"
		args := runClaude(t, f, nil, &claudetest.Fake{SessionID: "s"})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, <-args, "--effort=high")
	})

	t.Run("ContextReports", func(t *testing.T) {
		// the session's context window goes out live, when the lease says the server takes it
		f := newFakeServer(t)
		f.lease.ContextReports = true
		var mu sync.Mutex
		var reports []agent.ContextWindow
		f.deltaBodies = func(b agent.DeltaBatch) {
			if b.Context != nil {
				mu.Lock()
				defer mu.Unlock()
				reports = append(reports, *b.Context)
			}
		}
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Turn: func(turn *claudetest.Turn, _ string) {
			turn.Text("All done.")
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		require.Eventually(t, func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.ContainsFunc(reports, func(c agent.ContextWindow) bool { return c.UsedTokens == 12502 }) // the window may come with it, latest wins
		}, 5*time.Second, 10*time.Millisecond)

		older := newFakeServer(t) // a server that doesn't take it gets none
		older.deltaBodies = func(b agent.DeltaBatch) {
			assert.Nil(t, b.Context)
		}
		runClaude(t, older, nil, &claudetest.Fake{SessionID: "s", Model: "claude-opus-5-5", Turn: func(turn *claudetest.Turn, _ string) {
			turn.Text("All done.")
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, older))
	})

	t.Run("AllowAllSetting", func(t *testing.T) {
		// the driver's setting, recorded with the task, lets a build turn's tools run unasked
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Build", Text: "Build it", AllowAll: true})}
		var decision claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			decision = turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "make test"})
		}}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, claude.Allow, decision.ViaHook)
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
	})

	t.Run("AllowAllInPlanning", func(t *testing.T) {
		// the driver's setting lets a planning turn's commands run unasked, and its file edits still never run
		f := newFakeServer(t)
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Plan", Text: "Plan it", AllowAll: true})}
		var edit, command claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			edit = turn.ToolUse("toolu_1", "Edit", map[string]string{"file_path": "a.go"})
			command = turn.ToolUse("toolu_2", "Bash", map[string]string{"command": "ls"})
		}}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, claude.Deny, edit.ViaHook)
		assert.Equal(t, claude.Allow, command.Behavior)
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
	})

	t.Run("CommandsNever", func(t *testing.T) {
		// Never refuses the CLI's tools but its reading ones before the account's own rules, and whatever else would
		// ask without a card; the account's MCP servers keep its rules
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Decisions = agent.PhaseBuild, agent.ApprovalOptions()
		never := agent.Permissions{agent.GroupCommands: agent.PermissionNever}
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Build", Text: "Build it", Permissions: never})}
		var bash, read, allowedMCP, askedMCP claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Allowed: []string{"Bash", "Read", "mcp__docs__search"}, Turn: func(turn *claudetest.Turn, _ string) {
			bash = turn.ToolUse("toolu_1", "Bash", map[string]string{"command": "make test"})
			read = turn.ToolUse("toolu_2", "Read", map[string]string{"file_path": "a.go"})
			allowedMCP = turn.ToolUse("toolu_3", "mcp__docs__search", map[string]string{"q": "x"})
			askedMCP = turn.ToolUse("toolu_4", "mcp__mail__send", map[string]string{"to": "x"})
		}}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, claude.Deny, bash.ViaHook, "the account's allow rule doesn't run it")
		assert.Contains(t, bash.Message, "is set to Never")
		assert.Equal(t, claude.Allow, read.Behavior)
		assert.Equal(t, claude.Allow, allowedMCP.Behavior)
		assert.Equal(t, claude.Deny, askedMCP.Behavior)
		assert.Contains(t, askedMCP.Message, "is set to Never")
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), "no card")
	})

	t.Run("GrantAfterGivingUp", func(t *testing.T) {
		// the CLI gave its request up and asks again; the late allow_task still covers the new call
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		var answering atomic.Bool
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowTask })
		answer := f.renew
		f.renew = func(r agent.RenewRequest) (int, any) {
			if !answering.Load() {
				return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			}
			return answer(r)
		}
		giveUp := make(chan struct{})
		var decisions []claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			decisions = append(decisions, turn.ToolUseUntil(giveUp, "toolu_1", "Edit", map[string]string{"file_path": "a.go"}))
			decisions = append(decisions, turn.ToolUse("toolu_2", "Edit", map[string]string{"file_path": "a.go"}))
		}}
		runClaude(t, f, nil, fake)
		asked := func() int { return len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) }
		require.Eventually(t, func() bool { return asked() == 1 }, 5*time.Second, 10*time.Millisecond)
		close(giveUp)
		require.Eventually(t, func() bool { return fake.Prompts() == 2 }, 5*time.Second, 10*time.Millisecond)
		answering.Store(true)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, 1, asked(), "the grant covered the new call")
		require.Len(t, decisions, 2)
		assert.True(t, decisions[0].Interrupted)
		assert.Equal(t, claude.Allow, decisions[1].Behavior)
	})

	t.Run("WithdrawnWhenGivenUp", func(t *testing.T) {
		// the CLI gives its request up: the card comes off the person's screen, and the next call asks on its own
		f := newFakeServer(t)
		f.lease.Mode, f.lease.WithdrawApprovals = agent.PhaseBuild, true
		answerLaterCards(f)
		giveUp := make(chan struct{})
		var decisions []claudetest.Decision
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			decisions = append(decisions, turn.ToolUseUntil(giveUp, "toolu_1", "Edit", map[string]string{"file_path": "a.go"}))
			decisions = append(decisions, turn.ToolUse("toolu_2", "Edit", map[string]string{"file_path": "b.go"}))
		}}
		runClaude(t, f, nil, fake)
		require.Eventually(t, func() bool { return len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) == 1 }, 5*time.Second, 10*time.Millisecond)
		close(giveUp)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		cards := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, cards, 2)
		assert.Equal(t, []agent.ApprovalVoided{{RequestID: cards[0].RequestID, Reason: agent.VoidGivenUp}}, sent[agent.ApprovalVoided](f, agent.KindApprovalVoided))
		require.Len(t, decisions, 2)
		assert.True(t, decisions[0].Interrupted)
		assert.Equal(t, claude.Allow, decisions[1].Behavior)
	})

	t.Run("UnsavedPlan", func(t *testing.T) {
		// the plan can't be marked: no revision goes out, and the turn doesn't complete without it
		f := newFakeServer(t)
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		runClaude(t, f, cfg, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			assert.NoError(t, os.Chmod(cfg.SpoolDir, 0o500))
			turn.ToolUse("toolu_1", "ExitPlanMode", map[string]string{"plan": "1. A plan"})
		}})
		t.Cleanup(func() { _ = os.Chmod(cfg.SpoolDir, 0o700) })
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Empty(t, sent[agent.PlanRevised](f, agent.KindPlanRevised))
		assert.Equal(t, "engine_exited", sent[agent.TurnFailed](f, agent.KindTurnFailed)[0].Reason)
	})

	t.Run("UnsavedMarker", func(t *testing.T) {
		// what the spool can't keep stops the turn before the approval goes out, so a restart can't resume past it
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		runClaude(t, f, cfg, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			assert.NoError(t, os.Chmod(cfg.SpoolDir, 0o500))
			turn.ToolUse("toolu_1", "Edit", map[string]string{"file_path": "a.go"})
		}})
		t.Cleanup(func() { _ = os.Chmod(cfg.SpoolDir, 0o700) })
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
		assert.Equal(t, "engine_exited", sent[agent.TurnFailed](f, agent.KindTurnFailed)[0].Reason)
	})

	t.Run("InterruptedApproval", func(t *testing.T) {
		// the server waits for the person's answer all the same, and takes no completion: the turn fails instead
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		var interrupt atomic.Bool
		f.renew = func(agent.RenewRequest) (int, any) {
			resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			if interrupt.Load() {
				resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
			}
			return 200, resp
		}
		runClaude(t, f, cfg, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			turn.ToolUse("toolu_1", "Edit", map[string]string{"file_path": "a.go"})
		}})
		require.Eventually(t, func() bool { return len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) == 1 }, 5*time.Second, 10*time.Millisecond)
		spooled, err := os.ReadFile(filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json"))
		require.NoError(t, err)
		assert.Contains(t, string(spooled), `"published":true`, "kept before the approval went out")
		interrupt.Store(true)
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, []agent.TurnFailed{{Reason: "approval_unanswered", Retryable: true, ContextWindow: &agent.ContextWindow{UsedTokens: 12502}}}, sent[agent.TurnFailed](f, agent.KindTurnFailed), "with the context window as the turn left it")
	})

	t.Run("BrokenOutput", func(t *testing.T) {
		// a line that isn't JSON ends the output: the CLI is stopped, also one that ignores its input closing
		f := newFakeServer(t)
		fake := &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			turn.WriteLine("{not json")
			turn.WaitInterrupt()
		}}
		stopped := make(chan struct{})
		var stop sync.Once
		runClaudeIn(t, f, nil, &fakeSandbox{start: func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, func() error {
				<-stopped
				return wait()
			}, func() error {
				stop.Do(func() { close(stopped) })
				return kill(stdin, stdout)
			}), nil
		}})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, "engine_exited", sent[agent.TurnFailed](f, agent.KindTurnFailed)[0].Reason)
	})
}

// TestClaudeConnections reports the people's Claude sign-ins in every heartbeat, as `claude auth status` says when the
// host asks it as each of them, with the CLI's version, and never the account's address, which the answer names too.
func TestClaudeConnections(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	f := newFakeServer(t)
	f.polled = true
	beats := make(chan agent.HeartbeatRequest, 16)
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		select {
		case beats <- req:
		default:
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
	}
	runClaudeIn(t, f, nil, &fakeSandbox{engineOut: func(person int64, args []string) ([]byte, error) {
		switch {
		case slices.Equal(args, []string{"--version"}):
			return []byte("2.1.323 (Claude Code)\n"), nil
		case person == 2:
			return []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max","email":"` + claudetest.Account + `"}`), nil
		}
		return []byte(`{"loggedIn":false}`), errors.New("exit status 1")
	}})
	var first agent.HeartbeatRequest
	for first = range beats { // the checks run in the background, so an early heartbeat may have none yet
		if len(first.Connections) == 2 {
			break
		}
	}
	<-beats // one more went through, so the runner is past its start
	assert.Equal(t, []agent.ConnectionReport{
		{Person: 2, Engine: "claude", Connected: true, Login: agent.LoginSubscription, Account: "max"},
		{Person: 4, Engine: "claude"},
	}, first.Connections)
	require.Len(t, first.Capabilities.Engines, 1)
	assert.Equal(t, "2.1.323", first.Capabilities.Engines[0].Version)
	f.mu.Lock()
	defer f.mu.Unlock()
	assert.NotContains(t, f.bodies.String(), claudetest.Account)
}

// TestConnectionCheckFailed reports a check whose status command failed as failed, with the line the program said
// cleaned up, and only to a server that takes it: to an older one, as nothing, as before.
func TestConnectionCheckFailed(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	f := newFakeServer(t)
	f.polled = true
	beats := make(chan agent.HeartbeatRequest, 16)
	var notes atomic.Bool
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		select {
		case beats <- req:
		default:
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1, ConnectionNotes: notes.Load()}
	}
	runClaudeIn(t, f, nil, &fakeSandbox{engineOut: func(person int64, args []string) ([]byte, error) {
		switch {
		case slices.Equal(args, []string{"--version"}):
			return []byte("2.1.323 (Claude Code)\n"), nil
		case person == 2:
			return nil, fmt.Errorf("%w: exit status 1", &runner.ProgramSaid{Line: "Error: the session of " + claudetest.Account + " ended"})
		}
		return []byte(`{"loggedIn":false}`), errors.New("exit status 1")
	}})
	want := []agent.ConnectionReport{{Person: 4, Engine: "claude"}}
	for beat := range beats {
		if len(beat.Connections) > 0 {
			assert.Equal(t, want, beat.Connections, "an older server is sent no failed check")
			break
		}
	}
	notes.Store(true)
	want = []agent.ConnectionReport{{Person: 2, Engine: "claude", Result: agent.CheckFailed, Note: "the session of [email] ended"}, {Person: 4, Engine: "claude"}}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case beat := <-beats:
			if len(beat.Connections) == 2 {
				assert.Equal(t, want, beat.Connections)
				return
			}
		case <-timeout:
			t.Fatal("no failed check reported")
		}
	}
}

// loginSandbox is a fakeSandbox that signs people in to its engines.
type loginSandbox struct{ *fakeSandbox }

func (loginSandbox) EngineLoginsAvailable() bool { return true }

func (loginSandbox) OpenEngineLogin(context.Context, runner.EngineLoginOpen) (runner.Terminal, error) {
	return nil, runner.ErrTerminalUnmapped
}

// TestClaudeSignInRecheck says it signs people in and keeps its terminal control socket for it, also without tmux, and
// when a sign-in terminal ends, checks that sign-in again at once and reports it in a heartbeat right away, without
// waiting for the next check or heartbeat.
func TestClaudeSignInRecheck(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(time.Hour))
	t.Cleanup(runner.SetConnectionCheck(time.Hour))
	f := newFakeServer(t)
	f.polled = true
	beats := make(chan agent.HeartbeatRequest, 16)
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		beats <- req
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
	}
	var signedIn atomic.Bool
	sb := loginSandbox{&fakeSandbox{engineOut: func(person int64, args []string) ([]byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.1.323 (Claude Code)\n"), nil
		}
		if person == 2 && signedIn.Load() {
			return []byte(`{"loggedIn":true,"authMethod":"claude.ai","subscriptionType":"max"}`), nil
		}
		return []byte(`{"loggedIn":false}`), errors.New("exit status 1")
	}}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	r := runner.New(cfg, []runner.Engine{&claude.Engine{Logins: []agent.Login{agent.LoginSubscription}}}, io.Discard).WithSandbox(sb)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	first := <-beats
	assert.Contains(t, first.Capabilities.Extensions, agent.ExtensionEngineLogin)
	assert.Contains(t, first.Capabilities.Extensions, agent.ExtensionReviewTurns)
	assert.Contains(t, first.Capabilities.Extensions, agent.ExtensionReviewFixes)
	assert.NotContains(t, first.Capabilities.Extensions, agent.ExtensionTerminals)
	require.Eventually(t, func() bool { return f.controlDials.Load() > 0 }, 5*time.Second, 10*time.Millisecond, "the control socket, also without tmux")
	signedIn.Store(true)
	runner.SignInEnded(r, 2, "claude")
	want := agent.ConnectionReport{Person: 2, Engine: "claude", Connected: true, Login: agent.LoginSubscription, Account: "max"}
	timeout := time.After(5 * time.Second)
	for {
		select {
		case beat := <-beats: // an hourly heartbeat never comes in this test: this one went at once
			if slices.Contains(beat.Connections, want) {
				return
			}
		case <-timeout:
			require.FailNow(t, "no heartbeat with the sign-in after its terminal ended")
		}
	}
}

// TestClaudeConnectionsInTurns checks everyone a large host maps, and reports them in turns when one heartbeat can't
// hold them all, each page going on after the last whatever checks changed meanwhile, and a report sent again in
// format 2 carrying the page the refused one did, so nobody is left out for good.
func TestClaudeConnectionsInTurns(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(50 * time.Millisecond))
	t.Cleanup(runner.SetConnectionCheck(10 * time.Millisecond))
	f := newFakeServer(t)
	f.polled = true
	type beat struct {
		req     agent.HeartbeatRequest
		refused bool
	}
	beats := make(chan beat, 1024)
	var refused atomic.Bool
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		refuse := req.ReportFormat == agent.ReportFormat3 && len(req.Connections) == agent.MaxConnectionReports && refused.CompareAndSwap(false, true)
		select {
		case beats <- beat{req, refuse}:
		default:
		}
		if refuse {
			return 422, agent.ProtocolError{Code: "invalid", Message: "no format 3 here"}
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: agent.ReportFormat3}
	}
	next := func() beat {
		select {
		case b := <-beats:
			return b
		case <-time.After(5 * time.Second):
			t.Fatal("no heartbeat came")
			return beat{}
		}
	}
	people := make([]agent.HostUser, agent.MaxConnectionReports+1)
	for i := range people {
		people[i] = agent.HostUser{ID: int64(i + 1), OSUser: fmt.Sprintf("anorak-p%d", i+1)}
	}
	runClaudeIn(t, f, nil, &fakeSandbox{people: people, engineOut: func(_ int64, args []string) ([]byte, error) {
		if slices.Equal(args, []string{"--version"}) {
			return []byte("2.1.323 (Claude Code)\n"), nil
		}
		return []byte(`{"loggedIn":true,"authMethod":"oauth_token"}`), nil
	}})
	b := next()
	for !b.refused { // the first full page in format 3, once the server said it speaks it
		b = next()
	}
	assert.Equal(t, b.req.Connections, next().req.Connections, "sent again in format 2 with the same page")
	var pages []agent.HeartbeatRequest
	for len(pages) < 2 {
		if b := next(); len(b.req.Connections) == agent.MaxConnectionReports {
			pages = append(pages, b.req)
		}
	}
	seen := map[int64]bool{}
	for _, beat := range pages { // two pages in a row reach everyone, also while checks change the list
		for _, c := range beat.Connections {
			assert.Equal(t, agent.LoginSubscription, c.Login, "a long-lived token of a subscription")
			seen[c.Person] = true
		}
	}
	assert.Len(t, seen, len(people))
}

// TestClaudeKeptSession: on a host whose file says keep_sessions, a build turn's session is kept with its folder, and
// the folder's next turn continues it with the turn's own rules, the reference blocks that changed and what happened
// since, the log naming what changed and what went. A turn whose session rules changed and one whose continue the CLI refuses
// start a new session in the same attempt, the log naming why, one whose continue fails while its message is sent fails
// instead, and a host without the switch takes the kept session, keeps none and gives all its rules in the system
// prompt.
// Under a lease that says kept_sessions each turn records how its session started and why, its compactions and the task
// list it kept; an older server's lease gets none of them
//. A turn claims the tokens it added to the session's, its
// compaction's and a helper model's included.
func TestClaudeKeptSession(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	sb := &fakeSandbox{}
	var conv []agent.Envelope
	add := func(turn string, kind agent.Kind, actor agent.ActorType, data any) {
		e := envelope(kind, actor, data)
		e.Turn, e.Seq = turn, int64(len(conv)+1)
		conv = append(conv, e)
	}
	add("", agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Find the bug", AutoTitle: true, Text: "Find the bug", Mode: agent.PhaseBuild})
	note, refuse, cut, pullLines, instructions, createIssue, title, cache := "Prefers short PRs.", false, false, "", "", true, "Bug fix", ""
	unstarted := false            // the CLI doesn't start for the continue
	costs := map[string]float64{} // the sessions' running totals, which the CLI carries on at a resume
	totals := map[string]map[string]claude.ModelUsage{}
	var play func(*claudetest.Turn, string) // the CLI's turn, the fake's own when nil
	var claimed *agent.ContextWindow        // the last completed turn's
	records := true                         // the server takes the record of a turn's session
	var items []agent.ContextItem           // the context items the last turn sent
	// run runs the task's next build turn, for the person's message text, on a host with the switch or without, and
	// answers the argument lists the CLI was started with, what it was sent, the host's log and the turn
	run := func(keep bool, text string) (starts [][]string, said, log, turn string) {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Branch, f.lease.BaseBranch, f.lease.CredentialOwner = agent.PhaseBuild, "task/1-fix", "main", 2
		f.lease.PullLines, f.lease.Instructions, f.lease.CreateIssue = pullLines, instructions, createIssue
		f.lease.KeptSessions, f.lease.TaskReferences = records, true
		f.lease.Tasks = &agent.TaskSnapshot{Tasks: []agent.TaskSummary{{Index: 2, Title: "Add a cache", Status: agent.StatusRunning}}}
		f.memory = &agent.MemorySnapshot{Head: "abc", Notes: []agent.MemoryNote{{Note: "user", Entries: []string{note}, Gauge: "USER 1% — 18/1,375"}}}
		if text != "" {
			add("", agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: text, Mode: agent.PhaseBuild})
		}
		add(f.lease.Turn, agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild})
		f.conversation = slices.Clone(conv)
		fake := &claudetest.Fake{SessionID: "s", Model: "m", Costs: costs, Totals: totals, Cache: cache, Turn: play}
		sb.start = func(a []string) (*runner.Process, error) {
			starts = append(starts, a)
			if unstarted && len(starts) == 1 {
				return nil, errors.New("no claude")
			}
			fake.Gone = refuse && len(starts) == 1
			fake.Start(a)
			stdin, stdout, wait := fake.Pipe()
			if cut {
				stdin = cutUser{stdin}
			}
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: new(keep)}
		engine := &claude.Engine{Logins: []agent.Login{agent.LoginSubscription}}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var out syncWriter
		go func() {
			done <- runner.New(cfg, []runner.Engine{engine}, &out).WithSandbox(sb).WithHistory(conversation.Rules{}).Run(ctx)
		}()
		end := waitEnd(t, f)
		cancel()
		require.NoError(t, <-done)
		items = nil
		for _, c := range sent[agent.ContextLoaded](f, agent.KindContextLoaded) {
			items = append(items, c.Items...)
		}
		if cut {
			require.Equal(t, agent.KindTurnFailed, end)
			add(f.lease.Turn, agent.KindTurnFailed, agent.ActorRunner, agent.TurnFailed{Reason: "engine_failed"})
			return starts, "", out.String(), f.lease.Turn
		}
		require.Equal(t, agent.KindTurnCompleted, end)
		completed := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, completed, 1)
		require.NotNil(t, completed[0].Claims.Usage.CostUSD)
		assert.InDelta(t, 0.0024, *completed[0].Claims.Usage.CostUSD, 1e-9, "the turn's own cost, of a new session or a continued one")
		claimed = completed[0].Claims.ContextWindow
		add(f.lease.Turn, agent.KindTurnCompleted, agent.ActorRunner, agent.TurnCompleted{Title: title})
		require.Len(t, fake.UserTexts(), 1)
		return starts, fake.UserTexts()[0], out.String(), f.lease.Turn
	}
	// kept is the session the folder keeps: its ID and the names of what it was told
	kept := func(turn string) (string, []string) {
		require.NotNil(t, sb.session)
		assert.Equal(t, runner.KeptSession{Engine: "claude", Version: "0.0.0-fake", Task: 1, Turn: turn, State: sb.session.State}, *sb.session)
		var st struct {
			SessionID string            `json:"session_id"`
			Published bool              `json:"published"`
			Told      map[string]string `json:"told"`
			Cost      float64           `json:"cost"`
		}
		require.NoError(t, json.Unmarshal(sb.session.State, &st))
		assert.False(t, st.Published)
		assert.InDelta(t, costs[st.SessionID], st.Cost, 1e-9, "the session's running total, which the next turn's claim starts from")
		return st.SessionID, slices.Sorted(maps.Keys(st.Told))
	}

	// record is the session and compaction items the turn sent, and whether its task list was the session's already
	record := func() (sessions, compactions []agent.ContextItem, keptTasks bool) {
		for _, item := range items {
			switch item.Kind {
			case agent.ContextSession:
				sessions = append(sessions, item)
			case agent.ContextCompaction:
				compactions = append(compactions, item)
			case agent.ContextTasksSnapshot:
				keptTasks = item.Reason == agent.ContextKept
			}
		}
		return sessions, compactions, keptTasks
	}
	// recorded asserts the turn's session item: continued, or new for why
	recorded := func(why ...string) {
		t.Helper()
		want := agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionContinued}
		if len(why) > 0 {
			want = agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionNew, Why: why}
		}
		sessions, _, _ := record()
		assert.Equal(t, []agent.ContextItem{want}, sessions)
	}

	// appended is the rules a CLI was started with
	appended := func(argv []string) string {
		i := slices.Index(argv, "--append-system-prompt")
		require.GreaterOrEqual(t, i, 0)
		return argv[i+1]
	}
	// rules splits a message into the turn's rules it opens with and the rest
	rules := func(said string) (string, string) {
		require.True(t, strings.HasPrefix(said, "Anorak's rules for this turn, as binding as those of your system prompt."), said)
		r, rest, ok := strings.Cut(said, "</turn_rules>\n\n")
		require.True(t, ok, said)
		return r, rest
	}

	starts, said, log, turn := run(true, "")
	require.Len(t, starts, 1)
	id, told := kept(turn)
	assert.Contains(t, strings.Join(starts[0], " "), "--session-id "+id)
	assert.Subset(t, told, []string{"memory", "rules.task", "rules.mode", "rules.memory_tool", "turn.branch", "turn.title", "turn.create_issue", "turn.pull_request"})
	assert.Contains(t, appended(starts[0]), "This is a build turn")
	assert.NotContains(t, appended(starts[0]), "task/1-fix", "the branch and the pull request are the turn's rules")
	assert.NotContains(t, appended(starts[0]), "set_title")
	turnRules, rest := rules(said)
	assert.Contains(t, turnRules, "<turn_rules>\nThe task's branch is task/1-fix, from main")
	assert.Contains(t, turnRules, "call set_title once")
	assert.Contains(t, turnRules, "call create_issue rather than tea")
	assert.Contains(t, turnRules, "open the task's pull request with tea pulls create --head task/1-fix --base main if it has none.\n")
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.True(t, strings.HasSuffix(rest, "Find the bug"), rest)
	assert.Contains(t, log, "session=new\n")
	assert.Regexp(t, `the turn's tokens".* input=4 cache_write=9572 cache_read=33340 output=88 requests=1 session_cost=0\.0024\n`, log)
	recorded("first")
	_, _, keptTasks := record()
	assert.False(t, keptTasks, "a new session is given the task list")

	add("", agent.KindCheckpoint, agent.ActorRunner, agent.Checkpoint{SHA: "abc", Branch: "task/1-fix"})
	title, records = "", false
	starts, said, log, turn = run(true, "Now add a test")
	sessions, _, keptTasks := record()
	assert.Empty(t, sessions, "an older server takes none of the record")
	assert.False(t, keptTasks)
	assert.Contains(t, items, agent.ContextItem{Kind: agent.ContextTasksSnapshot}, "the task list as before")
	records = true
	require.Len(t, starts, 1)
	argv := strings.Join(starts[0], " ")
	assert.Contains(t, argv, "--resume "+id)
	assert.NotContains(t, argv, "--session-id")
	turnRules, rest = rules(said)
	assert.Contains(t, turnRules, "The task's branch is task/1-fix", "every turn's message has all of its rules")
	assert.NotContains(t, turnRules, "set_title", "the task was named in its first turn")
	assert.Equal(t, "What happened in the task since your last turn, oldest first.\n\n<conversation>\n[checkpoint: abc on task/1-fix]\n</conversation>\n\nNow add a test", rest, "the memory it has isn't given again")
	assert.Contains(t, log, "session=continued")
	assert.Regexp(t, `the kept session continues"[^\n]* gone=rules\.title\n`, log)
	assert.NotRegexp(t, `continues"[^\n]* changed=`, log, "nothing else changed")
	assert.Contains(t, log, "input=4 cache_write=9572 cache_read=33340 output=88 requests=1 session_cost=0.0048\n", "the CLI's totals carried on")
	again, _ := kept(turn)
	assert.Equal(t, id, again)

	note, cache = "Prefers long PRs.", "1h"
	starts, said, log, _ = run(true, "And the docs")
	recorded()
	_, _, keptTasks = record()
	assert.True(t, keptTasks, "the session has the task list, which the turn didn't give again")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+id)
	_, rest = rules(said)
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.Contains(t, rest, note)
	assert.True(t, strings.HasSuffix(rest, "</memory>\n\nAnd the docs"), rest)
	assert.Regexp(t, `the kept session continues"[^\n]* changed=block\.memory\n`, log)
	assert.Regexp(t, `the turn's tokens"[^\n]* session_cost=[0-9.]+ cache=1h\n`, log, "the kind of the turn's cache writes")

	pullLines = "<!-- anorak:issues -->\nCloses #4\n<!-- /anorak:issues -->"
	sb.note = &runner.WorkspaceNote{Head: strings.Repeat("b", 40), BaseSHA: strings.Repeat("a", 40)}
	starts, said, log, _ = run(true, "Rename it")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+id, "the task's issue and unpushed commits are told, not a new session")
	turnRules, _ = rules(said)
	assert.Contains(t, turnRules, pullLines)
	assert.Contains(t, turnRules, "This folder isn't simply at the task's start ("+strings.Repeat("a", 40)+")")
	assert.Contains(t, log, "session=continued")
	assert.Contains(t, log, "changed=rules.pull_request,rules.folder")

	sb.note, createIssue = nil, false // as in a fix turn
	starts, said, log, _ = run(true, "Push it")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+id)
	turnRules, rest = rules(said)
	assert.Contains(t, turnRules, pullLines)
	assert.NotContains(t, turnRules, "isn't simply at the task's start")
	assert.NotContains(t, turnRules, "create_issue")
	assert.Equal(t, "Push it", rest)
	assert.Contains(t, log, "gone=rules.create_issue,rules.folder")

	createIssue = true
	starts, said, log, _ = run(true, "Then file the follow-up")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+id)
	turnRules, _ = rules(said)
	assert.Contains(t, turnRules, "call create_issue rather than tea")
	assert.Contains(t, log, "changed=rules.create_issue\n")

	play = func(turn *claudetest.Turn, _ string) {
		turn.Size(150_000)
		turn.Text("Reading them.")
		turn.Compact(160_000, 30_000)
		turn.SideRequest("claude-haiku-5-5", claude.ModelUsage{InputTokens: 300, OutputTokens: 12})
		turn.Size(40_000)
		turn.Text("Read.")
	}
	starts, _, log, _ = run(true, "Read the logs")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+id)
	assert.Regexp(t, `the engine compacted the session"[^\n]* trigger=auto before=160000 after=30000\n`, log)
	assert.Regexp(t, `the turn's tokens"[^\n]* input=304 cache_write=9572 cache_read=193340 output=30100 requests=2 session_cost=`, log, "the compaction's request and the helper model's")
	assert.Equal(t, &agent.ContextWindow{UsedTokens: 40_000, WindowTokens: 200_000}, claimed, "the request after the compaction")
	recorded()
	_, compactions, _ := record()
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextCompaction, Trigger: "auto", BeforeTokens: 160_000, AfterTokens: 30_000}}, compactions)
	play = nil
	starts, said, log, turn = run(true, "Next")
	recorded("compacted")
	require.Len(t, starts, 1)
	assert.NotContains(t, strings.Join(starts[0], " "), "--resume", "the summary may lack what the session was told")
	assert.Contains(t, said, "The task's conversation so far")
	assert.Contains(t, log, `session="new, not continued" why=compacted`+"\n")
	kept(turn)

	// edit changes the folder's kept state
	edit := func(change func(st map[string]any)) {
		var st map[string]any
		require.NoError(t, json.Unmarshal(sb.session.State, &st))
		change(st)
		sb.session.State, _ = json.Marshal(st)
	}
	edit(func(st map[string]any) {
		assert.EqualValues(t, 12502, st["context"], "the main chain's latest request's input, cache included")
		assert.Equal(t, "1h", st["cache"])
		raw, isText := st["at"].(string)
		require.True(t, isText)
		at, err := time.Parse(time.RFC3339Nano, raw)
		require.NoError(t, err)
		assert.WithinDuration(t, time.Now(), at, time.Minute)
		delete(st, "at")
	})
	starts, _, log, _ = run(true, "Look again")
	require.Len(t, starts, 1)
	assert.NotContains(t, strings.Join(starts[0], " "), "--resume", "a session of unknown age starts new")
	assert.Contains(t, log, `session="new, not continued" why=state`+"\n")
	recorded("state")
	edit(func(st map[string]any) { st["at"], st["context"] = time.Now().Add(-2*time.Hour), 1_000_000 })
	starts, _, log, _ = run(true, "After lunch")
	require.Len(t, starts, 1)
	assert.NotContains(t, strings.Join(starts[0], " "), "--resume", "a big session whose cache ran out starts new")
	assert.Contains(t, log, `session="new, not continued" why=pause`+"\n")
	recorded("pause")

	instructions = "Answer in haiku."
	starts, said, log, turn = run(true, "Check it")
	require.Len(t, starts, 1)
	second, _ := kept(turn)
	assert.NotEqual(t, id, second)
	assert.Contains(t, strings.Join(starts[0], " "), "--session-id "+second)
	assert.True(t, strings.HasSuffix(appended(starts[0]), "Answer in haiku."))
	assert.Contains(t, said, "The task's conversation so far")
	assert.Contains(t, log, `session="new, not continued" why=rules.instructions`)
	recorded("instructions")
	assert.NotContains(t, log, "continue the folder's kept session")

	var st map[string]any
	require.NoError(t, json.Unmarshal(sb.session.State, &st))
	assert.Equal(t, true, st["ended"])
	delete(st, "ended") // as when the turn's end couldn't save the session's total
	digests, isMap := st["told"].(map[string]any)
	require.True(t, isMap)
	digests["turn.Rules from elsewhere"] = "d"
	sb.session.State, _ = json.Marshal(st)
	starts, _, log, turn = run(true, "Once more")
	require.Len(t, starts, 1)
	assert.NotContains(t, strings.Join(starts[0], " "), "--resume", "a state the turn's end didn't save isn't continued")
	assert.Contains(t, log, `session="new, not continued" why=cost,state`, "the log names no part the host doesn't know")
	recorded("state")
	third, _ := kept(turn)

	refuse = true
	starts, said, log, turn = run(true, "And again")
	require.Len(t, starts, 2)
	fourth, _ := kept(turn)
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+third)
	assert.Contains(t, strings.Join(starts[1], " "), "--session-id "+fourth)
	assert.Contains(t, said, "The task's conversation so far")
	assert.Contains(t, log, "continue the folder's kept session")
	assert.Contains(t, log, `session="new after a failed continue"`)
	recorded("gone")

	refuse, cut = false, true
	starts, _, _, _ = run(true, "Then stop")
	require.Len(t, starts, 1, "its message may have reached the CLI, so no second session is given it too")
	assert.Contains(t, strings.Join(starts[0], " "), "--resume "+fourth)
	assert.Nil(t, sb.session)

	cut = false
	run(true, "Try again")
	recorded("unfinished")
	starts, said, _, _ = run(false, "Last")
	require.Len(t, starts, 1)
	assert.NotContains(t, strings.Join(starts[0], " "), "--resume")
	assert.Contains(t, appended(starts[0]), "tea pulls create --head task/1-fix", "without the switch the rules are all the system prompt's, as before")
	assert.NotContains(t, said, "<turn_rules>")
	assert.Nil(t, sb.session, "a turn on a host without the switch takes the kept session and keeps none")
	sessions, _, _ = record()
	assert.Empty(t, sessions, "nor says how its session started")

	run(true, "Back on")
	recorded("none")
	sb.session, sb.made = nil, true
	run(true, "Made again")
	recorded("folder")

	sb.made, unstarted = false, true
	starts, _, _, _ = run(true, "Start it")
	require.Len(t, starts, 2)
	recorded("continue_failed")
	unstarted = false
	sb.session.Task = 9
	run(true, "Another's")
	recorded("other_task")
	sb.session.Engine, sb.session.ModelServer = "codex", "ollama"
	run(true, "Switch back")
	recorded("engine", "model_server")
	edit(func(st map[string]any) {
		told, _ := st["told"].(map[string]any)
		told["rules.task"], told["issues"] = "x", "x"
	})
	run(true, "Changed")
	recorded("rules", "references")
}

// cutUser fails the write of the turn's message, as a CLI that died while it was sent.
type cutUser struct{ io.WriteCloser }

func (w cutUser) Write(p []byte) (int, error) {
	if strings.HasPrefix(string(p), `{"type":"user"`) {
		return 0, errors.New("broken pipe")
	}
	return w.WriteCloser.Write(p)
}

// TestClaudeContextLoaded: under a lease that says context_items, the turn reports what the CLI says it has as its first
// turn starts (the instruction files in its context, its skills, MCP servers and plugins), then what it loads as it
// runs and the skills the agent calls: repo files by their path there, the configuration folder's under ~/.claude,
// anyone else's by name alone, the account's by name with their scope, which the server keeps out of the journal; the
// host's copies of the repo's skills and the repo's allowed MCP servers as the repo's.
func TestClaudeContextLoaded(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	fake := &claudetest.Fake{
		SessionID: "s", Model: "m",
		ContextUsage: map[string]any{
			"memoryFiles": []map[string]any{
				{"path": "/home/tj/.claude/CLAUDE.md", "type": "User", "tokens": 30},
				{"path": "/home/tj/notes/MEMORY.md", "type": "User", "tokens": 9},
				{"path": "/fake/cwd/CLAUDE.md", "type": "Project", "tokens": 5},
				{"path": "/fake/CLAUDE.md", "type": "Project", "tokens": 5},
				{"path": "/etc/claude-code/CLAUDE.md", "type": "Managed", "tokens": 5},
				{"path": "/sandbox/claude/0123456789abcdef0123456789abcdef/anorak-agents-md/CLAUDE.md", "type": "Project", "tokens": 5}, // the host's
				{"path": "/fake/cwd/claude/0123456789abcdef0123456789abcdef/anorak-agents-md/CLAUDE.md", "type": "Project", "tokens": 5},
			},
			"skills": map[string]any{"totalSkills": 4, "skillFrontmatter": []map[string]any{
				{"name": "release", "source": "projectSettings", "path": "/fake/cwd/.claude/skills/release/SKILL.md"},
				{"name": "repo:zebra", "source": "plugin", "path": "/sandbox/claude/0123456789abcdef0123456789abcdef/anorak-repo-skills/skills/zebra/SKILL.md"},
				{"name": "tj-notes", "source": "userSettings", "path": "/home/tj/.claude/skills/tj-notes/SKILL.md"},
				{"name": "engineering:debug", "source": "plugin", "path": "/home/tj/.claude/plugins/x/SKILL.md"},
			}},
		},
		Init: map[string]any{
			"mcp_servers": []map[string]any{
				{"name": "anorak", "status": "connected", "source": "dynamic"},
				{"name": "claude.ai Slack", "status": "connected", "source": "claudeai"},
				{"name": "docs", "status": "needs-auth", "source": "project"},
				{"name": "search", "status": "connected", "source": "dynamic"},
			},
			"plugins": []map[string]any{
				{"name": "engineering", "path": "/home/tj/.claude/plugins/engineering"},
				{"name": "cc-plugin-agents-md", "path": "builtin"},
				{"name": "repo", "path": "/sandbox/claude/0123456789abcdef0123456789abcdef/anorak-repo-skills"},
			},
		},
		Turn: func(turn *claudetest.Turn, _ string) {
			turn.InstructionsLoaded("/fake/cwd/web/CLAUDE.md", "Project", "nested_traversal")
			turn.ToolUse("toolu_1", "Skill", map[string]string{"skill": "tj-notes"})
			turn.ToolResult("toolu_1", "loaded", false)
			turn.ToolUse("toolu_2", "Skill", map[string]string{"skill": "repo:zebra"})
			turn.ToolResult("toolu_2", "loaded", false)
			turn.Text("Done.")
		},
	}
	allow := func(string) agent.ApprovalDecision { return agent.AllowOnce }
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch, f.lease.ContextItems = agent.PhaseBuild, "task/1-fix", true
	answerApprovals(f, allow)
	runClaude(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	var items []agent.ContextItem
	for _, l := range sent[agent.ContextLoaded](f, agent.KindContextLoaded) {
		items = append(items, l.Items...)
	}
	assert.Equal(t, []agent.ContextItem{
		{Kind: "instructions", Path: "~/.claude/CLAUDE.md", Scope: agent.ContextScopeUser, Reason: "session_start", Order: 1, Confirmed: true},
		{Kind: "instructions", Path: "MEMORY.md", Scope: agent.ContextScopeUser, Reason: "session_start", Order: 2, Confirmed: true},
		{Kind: "instructions", Path: "CLAUDE.md", Scope: agent.ContextScopeRepo, Reason: "session_start", Order: 3, Confirmed: true},
		{Kind: "instructions", Path: "CLAUDE.md", Scope: agent.ContextScopeLocal, Reason: "session_start", Order: 4, Confirmed: true},
		{Kind: "instructions", Path: "CLAUDE.md", Scope: agent.ContextScopeManaged, Reason: "session_start", Order: 5, Confirmed: true},
		{Kind: "instructions", Path: "claude/0123456789abcdef0123456789abcdef/anorak-agents-md/CLAUDE.md", Scope: agent.ContextScopeRepo, Reason: "session_start", Order: 6, Confirmed: true},
		{Kind: "skill", Path: ".claude/skills/release/SKILL.md", Scope: agent.ContextScopeRepo},
		{Kind: "skill", Path: ".claude/skills/zebra/SKILL.md", Scope: agent.ContextScopeRepo},
		{Kind: "skill", Name: "tj-notes", Scope: agent.ContextScopeUser},
		{Kind: "skill", Name: "engineering:debug", Scope: agent.ContextScopePlugin},
		{Kind: "mcp", Name: "claude.ai Slack", Scope: agent.ContextScopeUser, Status: "connected", Confirmed: true},
		{Kind: "mcp", Name: "docs", Scope: agent.ContextScopeRepo, Status: "needs-auth"},
		{Kind: "mcp", Name: "search", Scope: agent.ContextScopeRepo, Status: "connected", Confirmed: true},
		{Kind: "plugin", Name: "engineering", Scope: agent.ContextScopePlugin},
		{Kind: "plugin", Name: "cc-plugin-agents-md", Scope: agent.ContextScopeSystem},
		{Kind: "instructions", Path: "web/CLAUDE.md", Scope: agent.ContextScopeRepo, Reason: "nested", Order: 7, Confirmed: true},
		{Kind: "skill", Name: "tj-notes", Scope: agent.ContextScopeUser, Reason: "skill_call", Confirmed: true},
		{Kind: "skill", Name: "repo:zebra", Scope: agent.ContextScopeRepo, Reason: "skill_call", Confirmed: true},
	}, items)

	older := &claudetest.Fake{SessionID: "s", Model: "m"}
	f = newFakeServer(t)
	f.lease.ContextItems = true
	runClaude(t, f, nil, older)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "a CLI without get_context_usage still runs the turn")
	assert.Empty(t, sent[agent.ContextLoaded](f, agent.KindContextLoaded))

	f = newFakeServer(t)
	f.lease.Mode, f.lease.Branch = agent.PhaseBuild, "task/1-fix"
	answerApprovals(f, allow)
	runClaude(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Empty(t, sent[agent.ContextLoaded](f, agent.KindContextLoaded), "an older server's lease gets none")
}

// TestClaudeHeadline: the agent's latest set_headline goes out with the turn's end.
func TestClaudeHeadline(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode = agent.PhaseBuild
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Retry", Text: "Add a retry"})}
	var first, second string
	runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
		first, _ = turn.MCPCall("toolu_1", "mcp__anorak__set_headline", map[string]any{"headline": "Working on the retry"})
		second, _ = turn.MCPCall("toolu_2", "mcp__anorak__set_headline", map[string]any{"headline": "Added the retry; waiting for your review"})
		turn.Text("Done.")
	}})
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Contains(t, first+second, "task list shows it")
	done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
	require.Len(t, done, 1)
	assert.Equal(t, "Added the retry; waiting for your review", done[0].Headline, "the latest call, alone on a turn with no close or title")
	assert.False(t, done[0].Close)
	assert.Empty(t, done[0].Title)
}

// TestClaudeAsksTools: a runner tool that changes something asks the driver about each call, offering allow_once or
// deny, also when they allow every tool, and runs only a call they allowed, once; a call that never asked, whose ask
// the CLI gave up or that the CLI dropped once allowed, changes nothing.
func TestClaudeAsksTools(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	const remove = "mcp__anorak__remove_pipeline_trigger"
	input := map[string]any{"pipeline_id": 3, "trigger_id": "push"}
	server := func(t *testing.T, decision agent.ApprovalDecision) *fakeServer {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.PipelineTools, f.lease.ToolCards, f.lease.Decisions = agent.PhaseBuild, true, true, agent.ApprovalOptions()
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "CI", Text: "Drop the push trigger", AllowAll: true})}
		answerApprovals(f, func(string) agent.ApprovalDecision { return decision })
		return f
	}

	t.Run("AllowOnce", func(t *testing.T) {
		f := server(t, agent.AllowOnce)
		var d claudetest.Decision
		var answer, replay string
		var replayFailed bool
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			d, answer, _ = turn.MCPToolUse("toolu_1", remove, input)
			replay, replayFailed = turn.MCPCall("toolu_2", remove, input) // as if the CLI's own rules ran it unasked
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, claude.Ask, d.ViaHook, "the driver's allow_all doesn't cover it")
		assert.Equal(t, claude.Allow, d.Behavior)
		assert.Contains(t, answer, `"name":"build"`)
		assert.True(t, replayFailed)
		assert.Contains(t, replay, "not approved")
		assert.Equal(t, int32(1), f.removals.Load(), "the allow ran one call")
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 1)
		assert.Equal(t, remove, approvals[0].Tool)
		assert.Equal(t, "Remove the push trigger from pipeline #3 build", approvals[0].Summary)
		assert.Equal(t, []string{"pin", "seal"}, []string{approvals[0].Pin, approvals[0].Seal}, "the server's card, sealed")
		assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, approvals[0].Options)
	})

	t.Run("Deny", func(t *testing.T) {
		f := server(t, agent.Deny)
		var d claudetest.Decision
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			d, _, _ = turn.MCPToolUse("toolu_1", remove, input)
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, claude.Deny, d.Behavior)
		assert.Zero(t, f.removals.Load())
		assert.Equal(t, agent.ToolDenied, sent[agent.ToolResult](f, agent.KindToolResult)[0].Status)
	})

	t.Run("AllowedNotCalled", func(t *testing.T) {
		f := server(t, agent.AllowOnce)
		var answer, late string
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			turn.ToolUse("toolu_1", remove, input)
			turn.ToolResult("toolu_1", "the CLI dropped the call", true)
			_, answer, _ = turn.MCPToolUse("toolu_2", remove, input)
			late, _ = turn.MCPCall("toolu_1", remove, input)
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, answer, `"name":"build"`, "the next call is asked about once the allowed one ended")
		assert.Contains(t, late, "not approved")
		assert.Equal(t, int32(1), f.removals.Load())
		assert.Len(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), 2)
	})

	t.Run("GivenUp", func(t *testing.T) {
		f := server(t, agent.AllowOnce)
		answer := f.renew
		var answering atomic.Bool
		f.renew = func(r agent.RenewRequest) (int, any) {
			if !answering.Load() {
				return 200, agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			}
			return answer(r)
		}
		until := func(cond func() bool) {
			for end := time.Now().Add(5 * time.Second); !cond() && time.Now().Before(end); {
				time.Sleep(10 * time.Millisecond)
			}
		}
		var d claudetest.Decision
		var replay string
		runClaude(t, f, nil, &claudetest.Fake{SessionID: "s", Turn: func(turn *claudetest.Turn, _ string) {
			giveUp := make(chan struct{})
			go func() {
				until(func() bool { return len(sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)) > 0 })
				close(giveUp)
			}()
			d = turn.ToolUseUntil(giveUp, "toolu_1", remove, input)
			answering.Store(true) // the driver allows it after the CLI gave it up
			until(func() bool {
				f.mu.Lock()
				defer f.mu.Unlock()
				return slices.ContainsFunc(f.renews, func(r agent.RenewRequest) bool { return r.Ack > 0 })
			})
			replay, _ = turn.MCPCall("toolu_2", remove, input)
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.True(t, d.Interrupted)
		assert.Contains(t, replay, "not approved")
		assert.Zero(t, f.removals.Load())
	})
}

// TestClaudePullTurn: a pull request turn runs on a Claude Code version its proof passed on, with only the runner's
// tools, and answers once; any other version fails it before the CLI gets the pull request.
func TestClaudePullTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	defer agent.MockPullReviewVersions(agent.EngineClaude, []string{"2.1."})()
	pullLease := func(f *fakeServer) {
		f.lease.Mode, f.lease.BaseSHA = agent.PhaseReview, strings.Repeat("b", 40)
		f.lease.Review = &agent.ReviewRange{BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Pull: &agent.PullReview{Number: 7, PullRef: "refs/pull/7/head", Title: "Add b", Author: "sam", Base: "main", Full: true}}
		f.conversation = []agent.Envelope{envelope(agent.KindReviewRequested, agent.ActorSystem, agent.ReviewRequested{ReviewRange: *f.lease.Review})}
	}
	t.Run("Checked", func(t *testing.T) {
		f := newFakeServer(t)
		pullLease(f)
		var bash claudetest.Decision
		var diff string
		fake := &claudetest.Fake{SessionID: "s1", Model: "m", Version: "2.1.323", Turn: func(turn *claudetest.Turn, text string) {
			bash = turn.ToolUse("toolu_0", "Bash", map[string]any{"command": "cat CLAUDE.md"})
			_, diff, _ = turn.MCPToolUse("toolu_1", "mcp__anorak__read_diff", map[string]any{})
			turn.MCPToolUse("toolu_2", "mcp__anorak__submit_review", map[string]any{"verdict": "sign_off", "summary": "Fine."})
		}}
		started := runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		args := <-started
		assert.Contains(t, strings.Join(args, " "), "--max-turns=62")
		assert.Equal(t, claude.Deny, bash.Behavior)
		assert.Contains(t, diff, "+fixed")
		assert.Equal(t, []agent.ReviewCompleted{{Verdict: agent.VerdictSignOff, Summary: "Fine."}}, sent[agent.ReviewCompleted](f, agent.KindReviewCompleted))
	})
	t.Run("Unchecked", func(t *testing.T) {
		f := newFakeServer(t)
		pullLease(f)
		ran := false
		fake := &claudetest.Fake{SessionID: "s1", Model: "m", Version: "3.0.0", Turn: func(*claudetest.Turn, string) { ran = true }}
		runClaude(t, f, nil, fake)
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, []agent.TurnFailed{{Reason: "no_reviews"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
		assert.False(t, ran)
	})
}
