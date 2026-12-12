// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/codex"
	"gitea.dev/modules/anorak/runner/codex/codextest"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runCodex runs the Codex adapter against the server, in a sandbox whose program is the fake app-server, and answers
// the argument lists it was started with.
func runCodex(t *testing.T, f *fakeServer, cfg *runner.Config, fake *codextest.Fake) chan []string {
	args := make(chan []string, 4)
	runCodexIn(t, f, cfg, &fakeSandbox{start: func(a []string) (*runner.Process, error) {
		args <- a
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}})
	return args
}

func runCodexIn(t *testing.T, f *fakeServer, cfg *runner.Config, sb runner.Sandbox) *syncWriter {
	f.lease.Engine = codex.Name
	if cfg == nil {
		cfg = &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	}
	engine := &codex.Engine{Logins: []agent.Login{agent.LoginSubscription}, ClientVersion: "1.2.3"}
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

// TestCodexAllowAll: allow_all on a file change lets the next command run unasked, and the request offers what the
// lease says the server takes.
func TestCodexAllowAll(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch, f.lease.Decisions = agent.PhaseBuild, "task/1-fix", agent.ApprovalOptions()
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
	answerApprovals(f, func(string) agent.ApprovalDecision { return agent.AllowAll })
	var decisions []string
	fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
		decisions = append(decisions, turn.FileChange("patch-1", "parser.go", true), turn.Command("exec-1", "/bin/bash -lc 'make test'", "PASS", true))
		turn.Message("msg_1", "final_answer", "Fixed.")
	}}
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Equal(t, []string{codex.Accept, codex.Accept}, decisions)
	approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
	require.Len(t, approvals, 1, "asked once")
	assert.Equal(t, agent.ApprovalOptions(), approvals[0].Options)
}

// TestCodexCommandsNever: Never declines what Codex asks about without a card.
func TestCodexCommandsNever(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch, f.lease.Decisions = agent.PhaseBuild, "task/1-fix", agent.ApprovalOptions()
	never := agent.Permissions{agent.GroupCommands: agent.PermissionNever}
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it", Permissions: never})}
	var decisions []string
	fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
		decisions = append(decisions, turn.FileChange("patch-1", "parser.go", true), turn.Command("exec-1", "/bin/bash -lc 'make test'", "PASS", true))
		turn.Message("msg_1", "final_answer", "Couldn't.")
	}}
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Equal(t, []string{codex.Decline, codex.Decline}, decisions)
	assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), "no card")
}

// TestCodexEffort: the effort goes into the turn and its collaboration mode, whose settings win, and is claimed; one
// Codex never takes fails the turn for good.
func TestCodexEffort(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch, f.lease.Effort = agent.PhaseBuild, "task/1-fix", "high"
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
	fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
		turn.Message("msg_1", "final_answer", "Fixed.")
	}}
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	turns := fake.Turns()
	require.Len(t, turns, 1)
	assert.Equal(t, "high", turns[0].Effort)
	assert.Equal(t, "high", turns[0].CollaborationMode.Settings.ReasoningEffort)
	done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
	require.Len(t, done, 1)
	assert.Equal(t, "high", done[0].Claims.EffortReported)

	unknown := newFakeServer(t)
	unknown.lease.Mode, unknown.lease.Branch, unknown.lease.Effort = agent.PhaseBuild, "task/1-fix", "extreme"
	runCodex(t, unknown, nil, &codextest.Fake{ThreadID: "thread-2"})
	require.Equal(t, agent.KindTurnFailed, waitEnd(t, unknown))
	assert.Equal(t, []agent.TurnFailed{{Reason: "effort_unsupported"}}, sent[agent.TurnFailed](unknown, agent.KindTurnFailed))

	refused := func(rpcErr *codex.RPCError) []agent.TurnFailed {
		s := newFakeServer(t)
		s.lease.Mode, s.lease.Branch, s.lease.Effort = agent.PhaseBuild, "task/1-fix", "xhigh"
		runCodex(t, s, nil, &codextest.Fake{ThreadID: "thread-3", RefuseTurn: rpcErr})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, s))
		return sent[agent.TurnFailed](s, agent.KindTurnFailed)
	}
	assert.Equal(t, []agent.TurnFailed{{Reason: "effort_unsupported"}}, refused(&codex.RPCError{Code: -32602, Message: "reasoning effort xhigh is not supported by this model"}), "the model doesn't take it")
	assert.Equal(t, []agent.TurnFailed{{Reason: "engine_failed", Retryable: true}}, refused(&codex.RPCError{Code: -32000, Message: "server overloaded, try again"}), "another refusal is tried again")
}

// TestCodexBuildTurn runs a build turn through the adapter and the runner's real sinks: streamed texts and command
// output carrying every secret fixture, a command the person allowed for the task earlier, a file change they allow
// once, a command they deny, the runner's lookup, and the claims of the turn's end.
func TestCodexBuildTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Model, f.lease.Branch, f.lease.BaseBranch = agent.PhaseBuild, "gpt-6.2-sol", "task/1-fix", "main"
	f.lease.CredentialOwner, f.lease.Repo = 2, agent.LeaseRepo{ID: 7, Owner: "tj", Name: "app"}
	f.lease.Tasks = &agent.TaskSnapshot{Tasks: []agent.TaskSummary{{Index: 4, Title: "Rename the parser", Status: agent.StatusRunning}}, LeftOut: 3}
	f.lease.TaskReferences, f.lease.ContextItems = true, true
	f.lease.Issues, f.lease.IssueReferences = []agent.LinkedIssue{{IssueID: 5, Repo: "tj/app", Number: 2, Title: "Parser crashes", State: "open"}, {IssueID: 8, Private: true}}, true
	earlier := uuid.Must(uuid.NewV7()).String()
	f.conversation = []agent.Envelope{
		envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix the bug", Text: "Find the bug"}),
		envelope(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "exec-0", Tool: "Bash", Title: "make test", Input: json.Value(`{"command":"/bin/bash -lc 'make test'"}`)}),
		envelope(agent.KindApprovalRequested, agent.ActorAgent, agent.ApprovalRequested{RequestID: earlier, CallID: "exec-0", Tool: "Bash", Options: []agent.ApprovalDecision{agent.AllowTask}}),
		envelope(agent.KindApprovalAnswered, agent.ActorUser, agent.ApprovalAnswered{RequestID: earlier, Decision: agent.AllowTask}),
		envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Now fix it", Mode: agent.PhaseBuild}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
	}
	answerApprovals(f, func(tool string) agent.ApprovalDecision {
		return map[string]agent.ApprovalDecision{"Edit": agent.AllowOnce, "Bash": agent.Deny}[tool]
	})
	var streamed strings.Builder
	f.deltaBodies = func(b agent.DeltaBatch) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, d := range b.Deltas {
			streamed.WriteString(d.Text)
		}
	}
	var decisions []string
	var lookup string
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-6.2-sol", Turn: func(turn *codextest.Turn, _ string) {
		turn.Message("msg_1", "commentary", chunks("Fixing it: "+allSecrets(true), 7)...)
		decisions = append(decisions,
			turn.Command("exec-1", "/bin/bash -lc 'make test'", "PASS "+agenttest.SecretFixtures[0].Text, true),
			turn.FileChange("patch-1", "parser.go", true),
			turn.Command("exec-2", "/bin/bash -lc 'rm -rf build'", "", true))
		lookup, _ = turn.ToolCall("call-1", "list_tasks", map[string]any{})
		turn.Usage(1000, 600, 80)
		turn.Usage(500, 400, 20)
		turn.Message("msg_2", "final_answer", "Fixed.")
	}}
	args := runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))

	assert.Equal(t, []string{"app-server"}, slices.DeleteFunc(<-args, func(a string) bool { return a == codex.Name }))
	assert.Equal(t, codex.ClientInfo{Name: "Anorak", Title: "Anorak", Version: "1.2.3"}, fake.Client())
	threads := fake.Threads()
	require.Len(t, threads, 1)
	assert.JSONEq(t, `"thread/start"`, string(threads[0]["method"]))
	assert.JSONEq(t, `"gpt-6.2-sol"`, string(threads[0]["model"]))
	assert.JSONEq(t, `"read-only"`, string(threads[0]["sandbox"]), "whatever the account's configuration says")
	assert.JSONEq(t, `"on-request"`, string(threads[0]["approvalPolicy"]))
	assert.JSONEq(t, `"user"`, string(threads[0]["approvalsReviewer"]))
	assert.Contains(t, string(threads[0]["developerInstructions"]), "task/1-fix")
	assert.Contains(t, string(threads[0]["dynamicTools"]), `"name":"list_tasks"`)
	assert.Contains(t, string(threads[0]["dynamicTools"]), `"name":"fetch_saved_work"`)
	turns := fake.Turns()
	require.Len(t, turns, 1)
	assert.Equal(t, "default", turns[0].CollaborationMode.Mode)
	assert.Equal(t, "gpt-6.2-sol", turns[0].CollaborationMode.Settings.Model)
	assert.True(t, strings.HasSuffix(turns[0].Input[0].Text, "</conversation>\n\nNow fix it"), turns[0].Input[0].Text)
	assert.Contains(t, turns[0].Input[0].Text, "Rename the parser", "the lease's snapshot of the other tasks")
	assert.Contains(t, turns[0].Input[0].Text, `<linked_issues>`+"\n"+`[{"issue_id":5,"repo":"tj/app","number":2,"title":"Parser crashes","state":"open"},{"issue_id":8,"private":true}]`)

	assert.Equal(t, []string{codex.Accept, codex.Accept, codex.Decline}, decisions, "the earlier grant covers the first command")
	assert.Contains(t, lookup, "Reference only")
	assert.Contains(t, lookup, `"title":"Other"`)
	loaded := sent[agent.ContextLoaded](f, agent.KindContextLoaded)
	require.Len(t, loaded, 2, "the snapshot and the issues as delivered, then the lookup")
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextTasksSnapshot, Count: 1, LeftOut: 3}, {Kind: agent.ContextIssue, Issue: 5}, {Kind: agent.ContextIssue, Issue: 8}}, loaded[0].Items)
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextTasksList, Confirmed: true}}, loaded[1].Items)
	approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
	require.Len(t, approvals, 2)
	assert.Equal(t, "patch-1", approvals[0].CallID)
	assert.Equal(t, "Edit", approvals[0].Tool)
	assert.Equal(t, "Bash", approvals[1].Tool)
	assert.Equal(t, "/bin/bash -lc 'rm -rf build'", approvals[1].Summary)
	calls := sent[agent.ToolCall](f, agent.KindToolCall)
	require.Len(t, calls, 4)
	assert.Equal(t, []string{"Bash", "Edit", "Bash", "list_tasks"}, []string{calls[0].Tool, calls[1].Tool, calls[2].Tool, calls[3].Tool})
	results := sent[agent.ToolResult](f, agent.KindToolResult)
	require.Len(t, results, 4)
	assert.Equal(t, []agent.ToolStatus{agent.ToolOK, agent.ToolOK, agent.ToolDenied, agent.ToolOK}, []agent.ToolStatus{results[0].Status, results[1].Status, results[2].Status, results[3].Status})
	messages := sent[agent.MessageAgent](f, agent.KindMessageAgent)
	require.Len(t, messages, 2)
	assert.Equal(t, "Fixed.", messages[1].Text)

	done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
	require.Len(t, done, 1)
	claims := done[0].Claims
	require.NotNil(t, claims)
	assert.Equal(t, "0.0.0-fake", claims.EngineVersion, "the version the app-server reports, before any check")
	assert.Equal(t, &agent.ContextWindow{UsedTokens: 500 + 20, WindowTokens: 400000}, claims.ContextWindow, "the turn's last request, in the model's window")
	assert.Equal(t, "gpt-6.2-sol", claims.ModelReported)
	assert.Equal(t, agent.Usage{InputTokens: 400 + 100, CacheReadTokens: 1000, OutputTokens: 100}, *claims.Usage)

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Contains(t, streamed.String(), "Fixing it: ", "the text streamed")
	assert.Contains(t, streamed.String(), "PASS ", "the command's output streamed")
	assert.Contains(t, streamed.String(), "[REDACTED:")
	agenttest.AssertNoSecrets(t, f.bodies.String())
}

// TestCodexPlanTurn runs planning turns: the account's MCP servers and connectors are off, commands run read-only and
// nothing may ask to change things, and the plan item, never the final answer, becomes the next revision.
func TestCodexPlanTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	first := uuid.Must(uuid.NewV7()).String()
	plan := func(t *testing.T, servers []codextest.MCPServer, script func(*codextest.Turn)) (*fakeServer, *codextest.Fake) {
		f := newFakeServer(t)
		f.conversation = []agent.Envelope{
			envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Cache", Text: "Plan a cache"}),
			envelope(agent.KindPlanRevised, agent.ActorAgent, agent.PlanRevised{RevisionID: first, Number: 1, Text: "A big cache"}),
			envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Make it smaller", Mode: agent.PhasePlan}),
		}
		fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", MCPServers: servers, Turn: func(turn *codextest.Turn, _ string) { script(turn) }}
		runCodex(t, f, nil, fake)
		return f, fake
	}

	t.Run("PlanItem", func(t *testing.T) {
		var decision string
		f, fake := plan(t, []codextest.MCPServer{{Name: "mutator", Tools: []string{"mutate"}}, {Name: "codex_apps", Tools: []string{"send"}}}, func(turn *codextest.Turn) {
			decision = turn.Command("exec-1", "/bin/bash -lc 'touch x'", "", true)
			turn.Message("msg_1", "commentary", "Looking around.")
			turn.Plan("plan-1", "1. A small cache")
			turn.Message("msg_2", "final_answer", "Here is the plan.")
		})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		thread := fake.Threads()[0]
		assert.JSONEq(t, `"read-only"`, string(thread["sandbox"]))
		assert.JSONEq(t, `"never"`, string(thread["approvalPolicy"]))
		assert.JSONEq(t, `{"mcp_servers":{"mutator":{"enabled":false}},"features":{"apps":false,"plugins":false,"remote_plugin":false}}`, string(thread["config"]),
			"every server the account names is off, and connectors with their feature")
		assert.Equal(t, "plan", fake.Turns()[0].CollaborationMode.Mode)
		assert.Equal(t, codex.Decline, decision, "a planning turn changes nothing")
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
		revs := sent[agent.PlanRevised](f, agent.KindPlanRevised)
		require.Len(t, revs, 1)
		assert.Equal(t, "1. A small cache", revs[0].Text)
		assert.Equal(t, 2, revs[0].Number)
		assert.Equal(t, first, revs[0].BasedOn)
		assert.Equal(t, revs[0].RevisionID, sent[agent.TurnCompleted](f, agent.KindTurnCompleted)[0].PlanRevision)
	})

	t.Run("Answer", func(t *testing.T) {
		f, _ := plan(t, nil, func(turn *codextest.Turn) {
			turn.Message("msg_1", "final_answer", "A cache keeps the last reads.")
		})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Empty(t, sent[agent.PlanRevised](f, agent.KindPlanRevised), "an answer is no plan")
		assert.Empty(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted)[0].PlanRevision)
	})

	t.Run("MCPStaysOn", func(t *testing.T) {
		// a server that ignores being turned off fails the turn before it starts, rather than plan with its tools
		f, fake := plan(t, []codextest.MCPServer{{Name: "stubborn", Tools: []string{"mutate"}, Stubborn: true}}, func(*codextest.Turn) {})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, "engine_failed", sent[agent.TurnFailed](f, agent.KindTurnFailed)[0].Reason)
		assert.Empty(t, fake.Turns(), "the turn never started")
	})
}

// TestCodexReviewTurn: a review turn runs read-only like a planning turn but in Codex's default mode, refuses what would
// change things, has submit_review alone, and sends the review it gives once as review.completed.
func TestCodexReviewTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	change := agent.ReviewRange{BaseSHA: "aaa", HeadSHA: "bbb"}
	f.lease.Mode, f.lease.Branch, f.lease.Review = agent.PhaseReview, "task/1-fix", &change
	f.conversation = []agent.Envelope{
		envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Cache", Text: "Add a cache", Mode: agent.PhaseBuild, AllowAll: true}),
		envelope(agent.KindReviewRequested, agent.ActorSystem, agent.ReviewRequested{Reviewer: agent.Copy{AIModel: agent.AIModel{Engine: codex.Name}}, ReviewRange: change}),
	}
	var decision, again string
	var ok bool
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", MCPServers: []codextest.MCPServer{{Name: "mutator", Tools: []string{"mutate"}}}, Turn: func(turn *codextest.Turn, _ string) {
		decision = turn.Command("exec-1", "/bin/bash -lc 'git push'", "", true)
		_, ok = turn.ToolCall("call-1", "submit_review", map[string]any{"verdict": "changes_needed", "summary": "One bug.", "findings": []map[string]any{{"severity": "high", "file": "a.go", "line": 3, "text": "nil map"}}})
		again, _ = turn.ToolCall("call-2", "submit_review", map[string]any{"verdict": "sign_off", "summary": "Fine."})
		turn.Message("msg_1", "final_answer", "Reviewed.")
	}}
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	thread := fake.Threads()[0]
	assert.JSONEq(t, `"read-only"`, string(thread["sandbox"]))
	assert.JSONEq(t, `"never"`, string(thread["approvalPolicy"]))
	assert.Contains(t, string(thread["config"]), `"mutator":{"enabled":false}`)
	assert.Contains(t, string(thread["config"]), `"web_search":"disabled"`)
	assert.Contains(t, string(thread["developerInstructions"]), "This is a review turn")
	assert.Contains(t, string(thread["dynamicTools"]), `"name":"submit_review"`)
	assert.NotContains(t, string(thread["dynamicTools"]), `"name":"close_task"`)
	assert.NotContains(t, string(thread["dynamicTools"]), `"name":"list_saved_work"`)
	assert.Equal(t, "default", fake.Turns()[0].CollaborationMode.Mode)
	assert.Contains(t, fake.Turns()[0].Input[0].Text, "git diff aaa...bbb")
	assert.Equal(t, codex.Decline, decision, "nothing the person allowed counts in a review")
	assert.True(t, ok)
	assert.Contains(t, again, "already")
	assert.Equal(t, []agent.ReviewCompleted{{Verdict: agent.VerdictChangesNeeded, Summary: "One bug.", Findings: []agent.ReviewFinding{{Severity: "high", File: "a.go", Line: 3, Text: "nil map"}}}},
		sent[agent.ReviewCompleted](f, agent.KindReviewCompleted))
}

// TestCodexTurnEnds covers how else a turn ends or goes on: a CLI that isn't signed in fails it for good, an interrupt
// from the person completes it, after a crash Codex's own thread carries it on once the turn reached it, and broken
// output stops the server.
func TestCodexTurnEnds(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	t.Run("LoginRequired", func(t *testing.T) {
		f := newFakeServer(t)
		runCodex(t, f, nil, &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			turn.End("unauthorized", "401 Unauthorized")
		}})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, []agent.TurnFailed{{Reason: "login_required"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
	})

	t.Run("ModelServerDrop", func(t *testing.T) {
		// Codex points at the server through a provider of its thread's own; a stream that drops once and comes back
		// completes the turn
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Login = agent.PhaseBuild, agent.LoginModelServer
		f.lease.ModelServer = &agent.LeaseModelServer{Name: "home-ollama", Source: "own", URL: "http://gpu.lan:11434", Key: "sk-local-0123456789", Kind: agent.KindResponses}
		fake := &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			turn.Notify(codex.NotifyMessageDelta, map[string]any{"itemId": "msg_1", "delta": "the key is sk-local-0123456789"})
			turn.Notify(codex.NotifyError, map[string]any{"willRetry": true, "error": map[string]any{
				"message": "Reconnecting... waiting for network", "codexErrorInfo": map[string]any{"responseStreamDisconnected": map[string]any{"httpStatusCode": nil}},
			}})
			turn.Message("msg_2", "final_answer", "Done")
		}}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Empty(t, sent[agent.TurnFailed](f, agent.KindTurnFailed))
		assert.JSONEq(t, `{"model_provider": "anorak", "model_providers": {"anorak": {"name": "home-ollama", "base_url": "http://gpu.lan:11434/v1", "wire_api": "responses", "env_key": "ANORAK_MODEL_SERVER_KEY"}}}`,
			string(fake.Threads()[0]["config"]))
		f.mu.Lock()
		defer f.mu.Unlock()
		assert.NotContains(t, f.bodies.String(), "sk-local-0123456789", "the key is hidden like the lease's tokens")
		assert.Contains(t, f.bodies.String(), "the key is ")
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
		runCodex(t, f, nil, &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			turn.Message("msg_1", "commentary", "Working on it")
			turn.Notify(codex.NotifyMessageDelta, map[string]any{"itemId": "msg_2", "delta": "cut short: " + allSecrets(true)})
			turn.WaitInterrupt()
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "the person ended the step")
		f.mu.Lock()
		defer f.mu.Unlock()
		agenttest.AssertNoSecrets(t, f.bodies.String()) // a stream an interrupt cut short
	})

	t.Run("WithdrawnWhenResolved", func(t *testing.T) {
		// Codex resolves its request itself: the card comes off the person's screen, the next command asks on its own,
		// and the turn completes
		f := newFakeServer(t)
		f.lease.Mode, f.lease.WithdrawApprovals = agent.PhaseBuild, true
		answerLaterCards(f)
		giveUp := make(chan struct{})
		go func() {
			assert.Eventually(t, func() bool { return slices.Contains(f.kinds(), agent.KindApprovalRequested) }, 5*time.Second, 10*time.Millisecond)
			close(giveUp)
		}()
		var decisions []string
		runCodex(t, f, nil, &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			decisions = append(decisions, turn.CommandUntil(giveUp, "exec-1", "/bin/bash -lc 'make test'", "PASS"), turn.Command("exec-2", "/bin/bash -lc 'make lint'", "ok", true))
		}})
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "no card left unanswered")
		cards := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, cards, 2)
		assert.Equal(t, []agent.ApprovalVoided{{RequestID: cards[0].RequestID, Reason: agent.VoidGivenUp}}, sent[agent.ApprovalVoided](f, agent.KindApprovalVoided))
		assert.Equal(t, []string{"", codex.Accept}, decisions)
	})

	resumeFrom := func(t *testing.T, f *fakeServer, st map[string]any) *runner.Config {
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		f.lease.Engine = codex.Name
		b, err := json.Marshal(map[string]any{"lease": f.lease, "engine_state": st})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json"), b, 0o600))
		return cfg
	}

	t.Run("Resume", func(t *testing.T) {
		f := newFakeServer(t)
		f.polled, f.lease.Mode, f.noTasks = true, agent.PhaseBuild, true
		cfg := resumeFrom(t, f, map[string]any{"thread_id": "thread-7", "submitted": true})
		var lookup string
		fake := &codextest.Fake{ThreadID: "thread-7", Turn: func(turn *codextest.Turn, _ string) {
			lookup, _ = turn.ToolCall("call-1", "read_task", map[string]any{"task": 2})
		}}
		runCodex(t, f, cfg, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		threads := fake.Threads()
		require.Len(t, threads, 1)
		assert.JSONEq(t, `"thread/resume"`, string(threads[0]["method"]))
		assert.JSONEq(t, `"thread-7"`, string(threads[0]["threadId"]))
		assert.JSONEq(t, `"read-only"`, string(threads[0]["sandbox"]), "a resumed build turn asks for its sandbox again")
		assert.Contains(t, fake.Turns()[0].Input[0].Text, "Carry on with the turn where it left off")
		assert.Contains(t, lookup, "can't look up other tasks", "a resumed thread keeps the runner's tools, and an older server has no lookups")
	})

	for name, st := range map[string]map[string]any{
		"NoResumeBeforeTheTurn":   {"thread_id": "thread-7"},
		"NoResumeAfterPublishing": {"thread_id": "thread-7", "submitted": true, "published": true},
	} {
		t.Run(name, func(t *testing.T) {
			// the conversation holds neither what went out before the crash nor whether the turn reached the thread
			f := newFakeServer(t)
			f.polled = true
			cfg := resumeFrom(t, f, st)
			args := make(chan []string, 1)
			log := runCodexIn(t, f, cfg, &fakeSandbox{start: func(a []string) (*runner.Process, error) {
				args <- a
				return nil, errors.New("not started")
			}})
			require.Eventually(t, func() bool { return strings.Contains(log.String(), "the engine can't resume") }, 5*time.Second, 10*time.Millisecond)
			assert.Empty(t, args, "the app-server never started")
		})
	}

	t.Run("SandboxNotTaken", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseBuild
		fake := &codextest.Fake{ThreadID: "thread-1", Sandbox: "workspaceWrite"}
		runCodex(t, f, nil, fake)
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Empty(t, fake.Turns(), "the turn never started")
	})

	t.Run("BrokenOutput", func(t *testing.T) {
		f := newFakeServer(t)
		runCodex(t, f, nil, &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
			turn.WriteLine("{not json")
			turn.WaitInterrupt()
		}})
		require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
		assert.Equal(t, "engine_exited", sent[agent.TurnFailed](f, agent.KindTurnFailed)[0].Reason)
	})
}

// TestCodexContextLoaded: under a lease that says context_items, the turn reports the instruction files its thread
// loaded, the skills Codex has at hand and its MCP servers, before its first output: repo files by their path in it,
// the Codex home's under ~/.codex, anyone else's by name alone, and the account's skills and servers by name with their
// scope, which the server keeps out of the journal.
func TestCodexContextLoaded(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	plugin := "review@market"
	fake := &codextest.Fake{
		ThreadID: "thread-1", Model: "m",
		InstructionSources: []string{"/fake/.codex/AGENTS.md", "/etc/codex/managed/AGENTS.md", "/fake/cwd/AGENTS.md", "/fake/cwd/web/AGENTS.md"},
		Skills: []codex.Skill{
			{Name: "release", Path: "/fake/cwd/.codex/skills/release/SKILL.md", Scope: "repo", Enabled: true},
			{Name: "tj-notes", Path: "/fake/.codex/skills/tj-notes/SKILL.md", Scope: "user", Enabled: true},
			{Name: "off", Path: "/fake/.codex/skills/off/SKILL.md", Scope: "user"},
			{Name: "reviewer", Path: "/fake/.codex/plugins/r/SKILL.md", Scope: "user", Enabled: true, PluginID: &plugin},
			{Name: "bad/name", Path: "/x/SKILL.md", Scope: "system", Enabled: true},
		},
		MCPServers: []codextest.MCPServer{{Name: "github", Tools: []string{"search"}, HTTP: true}, {Name: "docs", Plugin: plugin}},
	}
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Branch, f.lease.ContextItems = agent.PhaseBuild, "task/1-fix", true
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	loaded := sent[agent.ContextLoaded](f, agent.KindContextLoaded)
	require.Len(t, loaded, 1)
	assert.Equal(t, []agent.ContextItem{
		{Kind: "instructions", Path: "~/.codex/AGENTS.md", Scope: agent.ContextScopeUser, Reason: "session_start", Order: 1, Confirmed: true},
		{Kind: "instructions", Path: "AGENTS.md", Scope: agent.ContextScopeManaged, Reason: "session_start", Order: 2, Confirmed: true},
		{Kind: "instructions", Path: "AGENTS.md", Scope: agent.ContextScopeRepo, Reason: "session_start", Order: 3, Confirmed: true},
		{Kind: "instructions", Path: "web/AGENTS.md", Scope: agent.ContextScopeRepo, Reason: "session_start", Order: 4, Confirmed: true},
		{Kind: "skill", Path: ".codex/skills/release/SKILL.md", Scope: agent.ContextScopeRepo},
		{Kind: "skill", Name: "tj-notes", Scope: agent.ContextScopeUser},
		{Kind: "skill", Name: "reviewer", Scope: agent.ContextScopePlugin},
		{Kind: "skill", Scope: agent.ContextScopeSystem, Count: 1},
		{Kind: "mcp", Name: "github", Scope: agent.ContextScopeUser, Status: "connected", Transport: "http", Confirmed: true},
		{Kind: "mcp", Name: "docs", Scope: agent.ContextScopePlugin, Status: "connected", Transport: "stdio", Confirmed: true},
	}, loaded[0].Items)
	kinds := f.kinds()
	assert.Less(t, slices.Index(kinds, agent.KindContextLoaded), slices.Index(kinds, agent.KindMessageAgent), "before the turn's output")

	f = newFakeServer(t)
	f.lease.Mode, f.lease.Branch = agent.PhaseBuild, "task/1-fix"
	runCodex(t, f, nil, fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Empty(t, sent[agent.ContextLoaded](f, agent.KindContextLoaded), "an older server's lease gets none")

	older := &codextest.Fake{ThreadID: "thread-1", Model: "m", InstructionSources: []string{"/fake/cwd/AGENTS.md"}}
	for i := range 70 {
		older.InstructionSources = append(older.InstructionSources, fmt.Sprintf("/fake/cwd/d%d/AGENTS.md", i))
	}
	f = newFakeServer(t)
	f.lease.Mode, f.lease.ContextItems = agent.PhasePlan, true
	runCodex(t, f, nil, older)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "a Codex without skills/list still runs the turn")
	loaded = sent[agent.ContextLoaded](f, agent.KindContextLoaded)
	require.Len(t, loaded, 2, "in events of at most 64 items")
	assert.Len(t, loaded[0].Items, agent.MaxContextItems)
	assert.Len(t, loaded[1].Items, 71-agent.MaxContextItems)

	many := &codextest.Fake{ThreadID: "thread-1", Model: "m"}
	for i := range 52 {
		many.Skills = append(many.Skills, codex.Skill{Name: fmt.Sprintf("s%d", i), Path: fmt.Sprintf("/fake/.codex/skills/s%d/SKILL.md", i), Scope: "user", Enabled: true})
	}
	f = newFakeServer(t)
	f.lease.ContextItems = true
	runCodex(t, f, nil, many)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	loaded = sent[agent.ContextLoaded](f, agent.KindContextLoaded)
	require.Len(t, loaded, 1)
	require.Len(t, loaded[0].Items, 51)
	assert.Equal(t, agent.ContextItem{Kind: "skill", Scope: agent.ContextScopeUser, Count: 2}, loaded[0].Items[50], "past 50, counted")
}

// TestCodexAsksTools: a runner tool that changes something asks the driver about every call, the same call again
// included, offering allow_once or deny, also when they allow every tool, and runs only what they allowed.
func TestCodexAsksTools(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	for _, decision := range []agent.ApprovalDecision{agent.AllowOnce, agent.Deny} {
		t.Run(string(decision), func(t *testing.T) {
			f := newFakeServer(t)
			f.lease.Mode, f.lease.PipelineTools, f.lease.ToolCards, f.lease.Decisions = agent.PhaseBuild, true, true, agent.ApprovalOptions()
			f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "CI", Text: "Drop the push trigger", AllowAll: true})}
			answerApprovals(f, func(string) agent.ApprovalDecision { return decision })
			var answers []string
			var oks []bool
			runCodex(t, f, nil, &codextest.Fake{ThreadID: "thread-1", Turn: func(turn *codextest.Turn, _ string) {
				for _, id := range []string{"call-1", "call-2"} {
					text, ok := turn.ToolCall(id, "remove_pipeline_trigger", map[string]any{"pipeline_id": 3, "trigger_id": "push"})
					answers, oks = append(answers, text), append(oks, ok)
				}
			}})
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
			allowed := decision == agent.AllowOnce
			assert.Equal(t, []bool{allowed, allowed}, oks, answers)
			assert.Equal(t, int32(util.Iif(allowed, 2, 0)), f.removals.Load())
			approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
			require.Len(t, approvals, 2, "allow_all covers neither, and an allow approves one call")
			assert.Equal(t, "remove_pipeline_trigger", approvals[0].Tool)
			assert.Equal(t, "Remove the push trigger from pipeline #3 build", approvals[0].Summary)
			assert.Equal(t, []string{"pin", "seal"}, []string{approvals[0].Pin, approvals[0].Seal}, "the server's card, sealed")
			assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, approvals[0].Options)
		})
	}
}

// titleWorkspace starts the fake app-server in place of codex.
type titleWorkspace struct{ fake *codextest.Fake }

func (w titleWorkspace) Dir() string { return "" }

func (w titleWorkspace) Start(context.Context, io.Writer, string, ...string) (*runner.Process, error) {
	stdin, stdout, wait := w.fake.Pipe()
	return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
}

// TestCodexOneShot: a title is an ephemeral thread on the job's model and effort, in a read-only sandbox that
// approves nothing, with the account's MCP servers and web search off, no tools, the title system prompt and the
// request between its tags; a model that starts a tool fails the job.
func TestCodexOneShot(t *testing.T) {
	engine := &codex.Engine{Logins: []agent.Login{agent.LoginSubscription}, ClientVersion: "1.2.3"}
	job := runner.TitleCall(&agent.TitleJob{Engine: codex.Name, Model: "gpt-6-luna", Effort: "low", Text: "can you fix the login loop"})
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-6-luna", MCPServers: []codextest.MCPServer{{Name: "mutator", Tools: []string{"mutate"}}}, Turn: func(turn *codextest.Turn, _ string) {
		turn.Message("msg_0", "commentary", "Thinking about a short name for this")
		turn.Message("msg_1", "final_answer", "Fix login redirect loop")
	}}
	title, err := engine.OneShot(t.Context(), titleWorkspace{fake}, job)
	require.NoError(t, err)
	assert.Equal(t, "Fix login redirect loop", title)
	thread := fake.Threads()[0]
	assert.JSONEq(t, `"read-only"`, string(thread["sandbox"]))
	assert.JSONEq(t, `"never"`, string(thread["approvalPolicy"]))
	assert.JSONEq(t, `true`, string(thread["ephemeral"]))
	assert.JSONEq(t, `"gpt-6-luna"`, string(thread["model"]))
	assert.Contains(t, string(thread["config"]), `"mutator":{"enabled":false}`)
	assert.Contains(t, string(thread["config"]), `"web_search":"disabled"`)
	assert.JSONEq(t, strconv.Quote(agent.TitleSystemPrompt), string(thread["developerInstructions"]))
	assert.Empty(t, thread["dynamicTools"])
	turn := fake.Turns()[0]
	assert.Equal(t, "low", turn.Effort)
	assert.Equal(t, "<request>\ncan you fix the login loop\n</request>", turn.Input[0].Text)

	tool := &codextest.Fake{ThreadID: "thread-2", Model: "gpt-6-luna", Turn: func(turn *codextest.Turn, _ string) {
		turn.Command("exec-1", "/bin/bash -lc 'cat ~/.ssh/id_ed25519'", "", false)
		turn.Message("msg_1", "final_answer", "Read the key")
	}}
	_, err = engine.OneShot(t.Context(), titleWorkspace{tool}, job)
	require.ErrorContains(t, err, "asked for a tool")

	dynamic := &codextest.Fake{ThreadID: "thread-3", Model: "gpt-6-luna", Turn: func(turn *codextest.Turn, _ string) {
		_, _ = turn.ToolCall("call-1", "close_task", map[string]any{})
		turn.Message("msg_1", "final_answer", "Close the task")
	}}
	_, err = engine.OneShot(t.Context(), titleWorkspace{dynamic}, job)
	require.ErrorContains(t, err, "asked for a tool", "a call of a tool it wasn't offered")

	long := &codextest.Fake{ThreadID: "thread-4", Model: "gpt-6-luna", Turn: func(turn *codextest.Turn, _ string) {
		turn.Message("msg_1", "final_answer", "Fix login loop"+strings.Repeat(" ", 5000))
	}}
	_, err = engine.OneShot(t.Context(), titleWorkspace{long}, job)
	require.ErrorIs(t, err, runner.ErrAnswerLong, "an answer over the limit, though it would clean up short")
}

// nodeFeatures are a Codex's features as the checked version lists them, in part: what a node turn keeps, what it turns
// off, unified_exec and daemon_updates, which read as on whatever the configuration says, and one removed.
func nodeFeatures() []codextest.Feature {
	return []codextest.Feature{
		{Name: "shell_tool", Stage: "stable", Enabled: true},
		{Name: "unified_exec", Stage: "stable", Enabled: true, Stubborn: true},
		{Name: "daemon_updates", Stage: "stable", Enabled: true, Stubborn: true},
		{Name: "apps", Stage: "stable", Enabled: true},
		{Name: "hooks", Stage: "stable", Enabled: true},
		{Name: "memories", Stage: "stable"},
		{Name: "fast_mode", Stage: "stable", Enabled: true},
		{Name: "sqlite", Stage: "removed", Enabled: true},
	}
}

// runCodexNode runs a node turn of the fake in a folder holding notes.txt, and answers the folder.
func runCodexNode(t *testing.T, f *fakeServer, fake *codextest.Fake, maxTurns int) string {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("the word is pelican\n"), 0o600))
	f.lease.Mode = agent.PhaseNode
	f.lease.Node = &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}, {Name: "notes", Type: agent.OutputList}}, MaxTurns: maxTurns, Commit: strings.Repeat("a", 40)}
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorSystem, agent.TaskCreated{Title: "Review", Text: "Find the word", Mode: agent.PhaseNode})}
	runCodexIn(t, f, nil, &fakeSandbox{dir: dir, start: func([]string) (*runner.Process, error) {
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}})
	return dir
}

// TestCodexNodeTurn: a node turn runs with every feature off but the kept ones, as the thread reads back, the shell
// declined, only the workspace's reads, the node's Anorak reads and submit_outputs offered, and its outputs sent once.
func TestCodexNodeTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	var read, escaped, again, bad string
	var decision string
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", Version: "0.173.0", Features: nodeFeatures(), Turn: func(turn *codextest.Turn, _ string) {
		decision = turn.Command("exec-1", "/bin/bash -lc 'ls'", "", true)
		read, _ = turn.ToolCall("call-1", "read_file", map[string]any{"path": "notes.txt"})
		escaped, _ = turn.ToolCall("call-2", "read_file", map[string]any{"path": "../secret"})
		bad, _ = turn.ToolCall("call-3", "submit_outputs", map[string]any{"verdict": "ok"})
		turn.ToolCall("call-4", "submit_outputs", map[string]any{"verdict": "ok", "notes": []string{"pelican"}})
		again, _ = turn.ToolCall("call-5", "submit_outputs", map[string]any{"verdict": "fail", "notes": []string{}})
		turn.Message("msg_1", "final_answer", "Done.")
	}}
	runCodexNode(t, f, fake, 10)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	thread := fake.Threads()[0]
	assert.JSONEq(t, `"read-only"`, string(thread["sandbox"]))
	assert.JSONEq(t, `"never"`, string(thread["approvalPolicy"]))
	var cfg struct {
		Features  map[string]bool `json:"features"`
		WebSearch string          `json:"web_search"`
	}
	require.NoError(t, json.Unmarshal(thread["config"], &cfg))
	assert.Equal(t, "disabled", cfg.WebSearch)
	for _, name := range []string{"shell_tool", "unified_exec", "daemon_updates", "apps", "hooks", "memories"} {
		assert.Contains(t, cfg.Features, name)
		assert.False(t, cfg.Features[name], name)
	}
	assert.NotContains(t, cfg.Features, "fast_mode", "a kept feature stays as the account has it")
	assert.NotContains(t, cfg.Features, "sqlite", "a removed one isn't named")
	tools := string(thread["dynamicTools"])
	for _, name := range []string{"read_file", "list_files", "search_files", "submit_outputs"} {
		assert.Contains(t, tools, `"name":"`+name+`"`)
	}
	for _, name := range []string{"close_task", "set_headline", "list_tasks", "memory", "list_pipelines"} {
		assert.NotContains(t, tools, `"name":"`+name+`"`, "the node lists no Anorak tools")
	}
	assert.Contains(t, string(thread["developerInstructions"]), "agent node of a pipeline")
	assert.Equal(t, codex.Decline, decision)
	assert.Equal(t, "the word is pelican\n", read)
	assert.Contains(t, escaped, "only files in this folder")
	assert.Contains(t, bad, "give every declared output")
	assert.Contains(t, again, "already")
	assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"verdict": json.Value(`"ok"`), "notes": json.Value(`["pelican"]`)}}},
		sent[agent.NodeCompleted](f, agent.KindNodeCompleted))
}

// TestCodexNodeRefused: a node turn fails for good on a Codex nobody checked, or on one whose thread keeps a feature on.
func TestCodexNodeRefused(t *testing.T) {
	for name, fake := range map[string]*codextest.Fake{
		"unchecked version": {Version: "0.174.0", Features: nodeFeatures()},
		"stubborn feature":  {Version: "0.167.2", Features: append(nodeFeatures(), codextest.Feature{Name: "goals", Stage: "stable", Enabled: true, Stubborn: true})},
		"shell left on":     {Version: "0.167.2", Features: []codextest.Feature{{Name: "shell_tool", Stage: "stable", Enabled: true, Stubborn: true}}},
		"no feature list":   {Version: "0.167.2"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
			f := newFakeServer(t)
			fake.ThreadID, fake.Model = "thread-1", "m"
			ran := false
			fake.Turn = func(*codextest.Turn, string) { ran = true }
			runCodexNode(t, f, fake, 10)
			require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
			assert.Equal(t, []agent.TurnFailed{{Reason: "node_unsupported"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
			assert.False(t, ran)
		})
	}
}

// TestCodexNodeTurnsSpent: a node turn's tool call past its turns fails it and stops the engine.
func TestCodexNodeTurnsSpent(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", Version: "0.167.2", Features: nodeFeatures(), Turn: func(turn *codextest.Turn, _ string) {
		turn.ToolCall("call-1", "list_files", map[string]any{})
		turn.ToolCall("call-2", "list_files", map[string]any{})
		turn.ToolCall("call-3", "submit_outputs", map[string]any{"verdict": "ok", "notes": []string{}})
	}}
	runCodexNode(t, f, fake, 1)
	require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
	assert.Equal(t, []agent.TurnFailed{{Reason: "turns_spent"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
	assert.Empty(t, sent[agent.NodeCompleted](f, agent.KindNodeCompleted))
}

// promptSandbox starts engines outside a workspace, as for reviews, recording whom for.
type promptSandbox struct {
	*fakeSandbox
	person atomic.Int64
}

func (s *promptSandbox) StartReview(_ context.Context, person int64, _ io.Writer, _ string, args ...string) (*runner.Process, error) {
	s.person.Store(person)
	return s.start(args)
}

// TestCodexPromptNode: a prompt node's turn starts Codex outside any workspace, as its person, in a thread kept nowhere
// and locked down as a node turn's, with submit_outputs its only tool. A sandbox that can't start one refuses it, and a
// turn an earlier attempt answered ends without starting Codex.
func TestCodexPromptNode(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	prompt := func(f *fakeServer) {
		f.lease.Mode, f.lease.CredentialOwner = agent.PhaseNode, 2
		f.lease.Node = &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "body", Type: agent.OutputText}}, MaxTurns: 1, Commit: strings.Repeat("a", 40), NoWorkspace: true}
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorSystem, agent.TaskCreated{Title: "summarize", Text: "Summarize", Mode: agent.PhaseNode})}
	}
	starts := atomic.Int64{}
	sandbox := func(fake *codextest.Fake) *promptSandbox {
		return &promptSandbox{fakeSandbox: &fakeSandbox{start: func([]string) (*runner.Process, error) {
			starts.Add(1)
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}}}
	}

	f := newFakeServer(t)
	prompt(f)
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "m", Version: "0.173.0", Features: nodeFeatures(), Turn: func(turn *codextest.Turn, _ string) {
		turn.ToolCall("call-1", "submit_outputs", map[string]any{"body": "- bumped x"})
		turn.Message("msg_1", "final_answer", "Done.")
	}}
	sb := sandbox(fake)
	runCodexIn(t, f, nil, sb)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Empty(t, sb.prepared, "no workspace")
	assert.EqualValues(t, 2, sb.person.Load(), "as the node's person")
	thread := fake.Threads()[0]
	assert.JSONEq(t, "true", string(thread["ephemeral"]))
	assert.JSONEq(t, `"read-only"`, string(thread["sandbox"]))
	var cfg struct {
		Features  map[string]bool `json:"features"`
		WebSearch string          `json:"web_search"`
	}
	require.NoError(t, json.Unmarshal(thread["config"], &cfg))
	assert.Equal(t, "disabled", cfg.WebSearch)
	assert.False(t, cfg.Features["shell_tool"])
	var tools []struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal(thread["dynamicTools"], &tools))
	require.Len(t, tools, 1)
	assert.Equal(t, "submit_outputs", tools[0].Name)
	assert.Contains(t, string(thread["developerInstructions"]), "prompt node of a pipeline")
	assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"body": json.Value(`"- bumped x"`)}}}, sent[agent.NodeCompleted](f, agent.KindNodeCompleted))

	f = newFakeServer(t)
	prompt(f)
	runCodexIn(t, f, nil, &fakeSandbox{start: func([]string) (*runner.Process, error) { return nil, errors.New("never started") }})
	require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
	assert.Equal(t, []agent.TurnFailed{{Reason: "node_unsupported"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed), "its sandbox can't start an engine outside a workspace")

	f = newFakeServer(t)
	prompt(f)
	answer := envelope(agent.KindNodeCompleted, agent.ActorRunner, agent.NodeCompleted{Outputs: map[string]json.Value{"body": json.Value(`"x"`)}})
	answer.Turn = f.lease.Turn
	f.conversation = append(f.conversation, answer)
	before := starts.Load()
	runCodexIn(t, f, nil, sandbox(fake))
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.Equal(t, before, starts.Load(), "an answered turn starts no engine")
}
