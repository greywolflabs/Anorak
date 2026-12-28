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
	"gitea.dev/modules/anorak/runner/conversation"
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
			turn.Usage(1000, 600, 80)
			turn.Again()
		}}
		fake.Earlier("turn-before", 9000, 8000, 50)
		runCodex(t, f, cfg, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		completed := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, completed, 1)
		assert.Equal(t, agent.Usage{InputTokens: 400, CacheReadTokens: 600, OutputTokens: 80}, *completed[0].Claims.Usage, "not the earlier turn's request the thread reports again, before its turn or after")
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

// TestCodexKeptSession: on a host with keep_sessions, a Codex task's next build turn continues its thread
//. The session's rules are the thread's developer instructions,
// every turn's message opens with the turn's own, and a turn claims only its own usage. A thread Codex compacted, no
// longer has or can't read, an old big one, and one whose rules or tools changed start new; an older server takes no
// record, and a host without the switch runs as before.
func TestCodexKeptSession(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	sb := &fakeSandbox{}
	var conv []agent.Envelope
	add := func(turn string, kind agent.Kind, actor agent.ActorType, data any) {
		e := envelope(kind, actor, data)
		e.Turn, e.Seq = turn, int64(len(conv)+1)
		conv = append(conv, e)
	}
	add("", agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Find the bug", AutoTitle: true, Text: "Find the bug", Mode: agent.PhaseBuild})
	note, instructions, createIssue, records, unstarted := "Prefers short PRs.", "", false, true, false
	plain := func(turn *codextest.Turn, text string) {
		turn.Usage(1000, 600, 80)
		turn.Message("msg_1", "final_answer", text)
	}
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-fake-sol", Turn: plain}
	var items []agent.ContextItem
	var claimed agent.Usage
	type ran struct {
		methods []string // of the threads it opened
		dev     string   // the latest thread's developer instructions
		said    string   // what its turn was sent
		log     string
	}
	// run runs the task's next build turn, for the person's message text, on a host with the switch or without
	run := func(keep bool, text string) ran {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Branch, f.lease.BaseBranch, f.lease.CredentialOwner = agent.PhaseBuild, "task/1-fix", "main", 2
		f.lease.Instructions, f.lease.CreateIssue, f.lease.KeptSessions, f.lease.TaskReferences = instructions, createIssue, records, true
		f.lease.Engine = codex.Name
		f.lease.Tasks = &agent.TaskSnapshot{Tasks: []agent.TaskSummary{{Index: 2, Title: "Add a cache", Status: agent.StatusRunning}}}
		f.memory = &agent.MemorySnapshot{Head: "abc", Notes: []agent.MemoryNote{{Note: "user", Entries: []string{note}, Gauge: "USER 1% — 18/1,375"}}}
		if text != "" {
			add("", agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: text, Mode: agent.PhaseBuild})
		}
		add(f.lease.Turn, agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild})
		f.conversation = slices.Clone(conv)
		starts := 0
		sb.start = func([]string) (*runner.Process, error) {
			if starts++; unstarted && starts == 1 {
				return nil, errors.New("no codex")
			}
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}
		threads, turns := len(fake.Threads()), len(fake.Turns())
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: new(keep)}
		engine := &codex.Engine{Logins: []agent.Login{agent.LoginSubscription}, ClientVersion: "1.2.3"}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		var out syncWriter
		go func() {
			done <- runner.New(cfg, []runner.Engine{engine}, &out).WithSandbox(sb).WithHistory(conversation.Rules{}).Run(ctx)
		}()
		end := waitEnd(t, f)
		cancel()
		require.NoError(t, <-done)
		require.Equal(t, agent.KindTurnCompleted, end, out.String())
		items = nil
		for _, c := range sent[agent.ContextLoaded](f, agent.KindContextLoaded) {
			items = append(items, c.Items...)
		}
		completed := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, completed, 1)
		claimed = *completed[0].Claims.Usage
		add(f.lease.Turn, agent.KindTurnCompleted, agent.ActorRunner, agent.TurnCompleted{Title: "Bug fix"})
		var r ran
		for _, th := range fake.Threads()[threads:] {
			var method string
			require.NoError(t, json.Unmarshal(th["method"], &method))
			r.methods = append(r.methods, method)
			r.dev = ""
			_ = json.Unmarshal(th["developerInstructions"], &r.dev)
		}
		require.Len(t, fake.Turns()[turns:], 1, "a single turn of a single thread got the message")
		r.said, r.log = fake.Turns()[turns].Input[0].Text, out.String()
		return r
	}
	// told is the names of what the folder's kept thread was told
	told := func() []string {
		require.NotNil(t, sb.session)
		assert.Equal(t, "codex", sb.session.Engine)
		var st struct {
			ThreadID string            `json:"thread_id"`
			Ended    bool              `json:"ended"`
			Told     map[string]string `json:"told"`
		}
		require.NoError(t, json.Unmarshal(sb.session.State, &st))
		assert.Equal(t, "thread-1", st.ThreadID)
		assert.True(t, st.Ended)
		return slices.Sorted(maps.Keys(st.Told))
	}
	// of is the turn's context items of the kind
	of := func(kind string) (found []agent.ContextItem) {
		for _, item := range items {
			if item.Kind == kind {
				found = append(found, item)
			}
		}
		return found
	}
	// recorded asserts the turn's session item: continued, or new for why
	recorded := func(why ...string) {
		t.Helper()
		want := agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionContinued}
		if len(why) > 0 {
			want = agent.ContextItem{Kind: agent.ContextSession, Reason: agent.SessionNew, Why: why}
		}
		assert.Equal(t, []agent.ContextItem{want}, of(agent.ContextSession))
	}
	turnRules := func(said string) (string, string) {
		require.True(t, strings.HasPrefix(said, "Anorak's rules for this turn, as binding as those of your system prompt."), said)
		r, rest, ok := strings.Cut(said, "</turn_rules>\n\n")
		require.True(t, ok, said)
		return r, rest
	}
	edit := func(change func(st map[string]any)) {
		var st map[string]any
		require.NoError(t, json.Unmarshal(sb.session.State, &st))
		change(st)
		sb.session.State, _ = json.Marshal(st)
	}

	r := run(true, "")
	assert.Equal(t, []string{"thread/start"}, r.methods)
	assert.Subset(t, told(), []string{"memory", "rules.task", "rules.mode", "turn.branch", "turn.title", "tool.list_tasks", "tool.set_title"})
	assert.Contains(t, r.dev, "This is a build turn")
	assert.NotContains(t, r.dev, "task/1-fix", "the branch is the turn's rules")
	rules, rest := turnRules(r.said)
	assert.Contains(t, rules, "The task's branch is task/1-fix, from main")
	assert.Contains(t, rules, "call set_title once")
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.Contains(t, r.log, "session=new\n")
	assert.Regexp(t, `the turn's tokens".* input=400 cache_write=0 cache_read=600 output=80 requests=1\n`, r.log)
	recorded("first")

	add("", agent.KindCheckpoint, agent.ActorRunner, agent.Checkpoint{SHA: "abc", Branch: "task/1-fix"})
	records = false
	r = run(true, "Now add a test")
	assert.Equal(t, []string{"thread/resume"}, r.methods)
	assert.Equal(t, agent.Usage{InputTokens: 400, CacheReadTokens: 600, OutputTokens: 80}, claimed, "not the earlier turn's request the thread reports again")
	assert.Empty(t, of(agent.ContextSession), "an older server takes none of the record")
	rules, rest = turnRules(r.said)
	assert.Contains(t, rules, "The task's branch is task/1-fix")
	assert.NotContains(t, rules, "set_title", "the task was named in its first turn")
	assert.Equal(t, "What happened in the task since your last turn, oldest first.\n\n<conversation>\n[checkpoint: abc on task/1-fix]\n</conversation>\n\nNow add a test", rest)
	assert.Contains(t, r.log, "session=continued")
	assert.Regexp(t, `the kept session continues"[^\n]* gone=rules\.title\n`, r.log)
	assert.Contains(t, told(), "tool.set_title", "the thread keeps the tool it was started with")

	records, note = true, "Prefers long PRs."
	fake.Turn = func(turn *codextest.Turn, text string) {
		answer, ok := turn.ToolCall("call-1", "set_title", map[string]any{"title": "Renamed"})
		assert.False(t, ok)
		assert.Equal(t, "no such tool: set_title", answer, "a tool the turn doesn't offer is refused before it runs")
		turn.Again()
		plain(turn, text)
	}
	r = run(true, "And the docs")
	assert.Equal(t, []string{"thread/resume"}, r.methods)
	recorded()
	tasks := of(agent.ContextTasksSnapshot)
	require.Len(t, tasks, 1)
	assert.Equal(t, agent.ContextKept, tasks[0].Reason, "the thread has the task list, which the turn didn't give again")
	_, rest = turnRules(r.said)
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.Regexp(t, `the kept session continues"[^\n]* changed=block\.memory\n`, r.log)
	assert.Equal(t, agent.Usage{InputTokens: 400, CacheReadTokens: 600, OutputTokens: 80}, claimed, "also when it reports it again after its turn started")

	createIssue, fake.Turn = true, plain
	r = run(true, "File the follow-up")
	assert.Equal(t, []string{"thread/start"}, r.methods, "Codex can't give a thread a new tool")
	assert.Contains(t, r.log, `session="new, not continued" why=tools`+"\n")
	recorded("rules")
	assert.Contains(t, told(), "tool.create_issue")

	createIssue = false
	r = run(true, "Then the fix")
	assert.Equal(t, []string{"thread/resume"}, r.methods, "a tool the turn doesn't offer stays in the thread")
	assert.Contains(t, r.log, "gone=rules.create_issue")

	fake.Turn = func(turn *codextest.Turn, text string) {
		turn.Usage(150_000, 0, 500)
		turn.Compact("compact-1")
		plain(turn, text)
	}
	r = run(true, "Read the logs")
	assert.Equal(t, []string{"thread/resume"}, r.methods)
	assert.Regexp(t, `the engine compacted the session"[^\n]* before=150500\n`, r.log)
	assert.Contains(t, r.log, "requests=2\n")
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextCompaction, BeforeTokens: 150_500}}, of(agent.ContextCompaction), "Codex says no figures: its latest request's")
	fake.Turn = plain
	r = run(true, "Next")
	assert.Equal(t, []string{"thread/start"}, r.methods, "the summary may lack what the thread was told")
	assert.Contains(t, r.said, "The task's conversation so far")
	assert.Contains(t, r.log, `session="new, not continued" why=compacted`+"\n")
	recorded("compacted")

	edit(func(st map[string]any) {
		assert.EqualValues(t, 1080, st["context"], "the latest request's tokens")
		delete(st, "at")
	})
	r = run(true, "Look again")
	assert.Equal(t, []string{"thread/start"}, r.methods, "a thread of unknown age starts new")
	recorded("state")
	edit(func(st map[string]any) { st["at"], st["context"] = time.Now().Add(-3*time.Hour), 1_000_000 })
	r = run(true, "After lunch")
	assert.Equal(t, []string{"thread/start"}, r.methods, "a big thread whose cache ran out starts new")
	assert.Contains(t, r.log, `session="new, not continued" why=pause`+"\n")
	recorded("pause")

	instructions = "Answer in haiku."
	r = run(true, "Check it")
	assert.Equal(t, []string{"thread/start"}, r.methods, "Codex keeps a thread's first instructions")
	assert.True(t, strings.HasSuffix(r.dev, "Answer in haiku."), r.dev)
	assert.Contains(t, r.log, `session="new, not continued" why=rules.instructions`)
	recorded("instructions")

	edit(func(st map[string]any) { delete(st, "ended") })
	r = run(true, "Once more")
	assert.Equal(t, []string{"thread/start"}, r.methods, "a state the turn's end didn't save isn't continued")
	recorded("state")

	fake.RefuseResume = &codex.RPCError{Code: -32600, Message: "no rollout found for thread id thread-1"}
	r = run(true, "And again")
	assert.Equal(t, []string{"thread/resume", "thread/start"}, r.methods)
	assert.Contains(t, r.said, "The task's conversation so far")
	assert.Contains(t, r.log, `session="new after a failed continue"`)
	recorded("gone")
	fake.RefuseResume = &codex.RPCError{Code: -32603, Message: "failed to read thread: thread-store internal error: Permission denied"}
	r = run(true, "Read it")
	assert.Equal(t, []string{"thread/resume", "thread/start"}, r.methods)
	recorded("continue_failed")
	fake.RefuseResume, unstarted = nil, true
	r = run(true, "Start it")
	assert.Equal(t, []string{"thread/start"}, r.methods, "the app-server didn't start for the continue")
	recorded("continue_failed")
	unstarted = false

	r = run(false, "Last")
	assert.Equal(t, []string{"thread/start"}, r.methods)
	assert.Contains(t, r.dev, "task/1-fix", "without the switch the rules are all the developer instructions', as before")
	assert.NotContains(t, r.said, "<turn_rules>")
	assert.Nil(t, sb.session, "a turn on a host without the switch keeps no thread")
	assert.Empty(t, of(agent.ContextSession), "nor says how its session started")
}

// TestCodexKeptFixTurn: a kept build thread starts with dispute_finding, refused until a fix turn offers it, so the
// task's first fix turn continues the thread.
func TestCodexKeptFixTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	sb := &fakeSandbox{}
	var conv []agent.Envelope
	add := func(turn string, kind agent.Kind, actor agent.ActorType, data any) {
		e := envelope(kind, actor, data)
		e.Turn, e.Seq = turn, int64(len(conv)+1)
		conv = append(conv, e)
	}
	add("", agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix the parser", Text: "Fix the parser", Mode: agent.PhaseBuild})
	var answer string
	var disputed bool
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-fake-sol", Turn: func(turn *codextest.Turn, _ string) {
		answer, disputed = turn.ToolCall("call-1", "dispute_finding", map[string]any{"finding": 1, "reason": "It's fine."})
		turn.Again()
		turn.Usage(1000, 600, 80)
		turn.Message("msg_1", "final_answer", "Done.")
	}}
	run := func(fix *agent.ReviewFix) (string, []agent.ReviewDisputed) {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Engine, f.lease.KeptSessions, f.lease.Fix, f.noTasks = agent.PhaseBuild, codex.Name, true, fix, true
		add(f.lease.Turn, agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild, Fix: fix})
		f.conversation = slices.Clone(conv)
		sb.start = func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}
		threads := len(fake.Threads())
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: new(true)}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- runner.New(cfg, []runner.Engine{&codex.Engine{Logins: []agent.Login{agent.LoginSubscription}}}, io.Discard).WithSandbox(sb).WithHistory(conversation.Rules{}).Run(ctx)
		}()
		end := waitEnd(t, f)
		cancel()
		require.NoError(t, <-done)
		require.Equal(t, agent.KindTurnCompleted, end)
		add(f.lease.Turn, agent.KindTurnCompleted, agent.ActorRunner, agent.TurnCompleted{})
		opened := fake.Threads()[threads:]
		require.Len(t, opened, 1)
		var method string
		require.NoError(t, json.Unmarshal(opened[0]["method"], &method))
		if method == "thread/start" {
			var tools []codex.DynamicTool
			require.NoError(t, json.Unmarshal(opened[0]["dynamicTools"], &tools))
			i := slices.IndexFunc(tools, func(tool codex.DynamicTool) bool { return tool.Name == "dispute_finding" })
			require.GreaterOrEqual(t, i, 0, "the thread starts with the fix turn's tool")
			assert.True(t, strings.HasPrefix(tools[i].Description, "Only in a fix turn:"), tools[i].Description)
		}
		return method, sent[agent.ReviewDisputed](f, agent.KindReviewDisputed)
	}

	method, got := run(nil)
	assert.Equal(t, "thread/start", method)
	assert.False(t, disputed)
	assert.Contains(t, answer, "only for a fix turn")
	assert.Empty(t, got, "a Work turn disputes nothing")

	add("review-1", agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseReview})
	add("review-1", agent.KindReviewRequested, agent.ActorSystem, agent.ReviewRequested{ReviewRange: agent.ReviewRange{BaseSHA: "a", HeadSHA: "b"}})
	add("review-1", agent.KindReviewCompleted, agent.ActorAgent, agent.ReviewCompleted{Verdict: agent.VerdictChangesNeeded, Summary: "One bug.", Findings: []agent.ReviewFinding{{Severity: "high", Text: "The parser drops the last line."}}})
	add("review-1", agent.KindTurnCompleted, agent.ActorRunner, agent.TurnCompleted{})
	fix := &agent.ReviewFix{Round: 1, Findings: 1}
	add("", agent.KindReviewFixes, agent.ActorSystem, agent.ReviewFixes{Round: 1, Reviews: []agent.ReviewSummary{{Verdict: agent.VerdictChangesNeeded, Summary: "One bug."}}, Findings: []agent.FixFinding{{ID: 1, ReviewFinding: agent.ReviewFinding{Severity: "high", Text: "The parser drops the last line."}}}})
	method, got = run(fix)
	assert.Equal(t, "thread/resume", method, "the first fix turn continues the Work turn's thread")
	assert.True(t, disputed)
	assert.Equal(t, []agent.ReviewDisputed{{Finding: 1, Reason: "It's fine."}}, got)

	add("", agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Leave it then", Mode: agent.PhaseBuild})
	method, got = run(nil)
	assert.Equal(t, "thread/resume", method)
	assert.False(t, disputed, "the thread has the tool, and refuses it again")
	assert.Empty(t, got)
}

// TestCodexKeptPlanning: a continued planning turn turns the account's MCP servers off again at the resume, and one
// that stays on fails it before its message, as a new thread's start fails.
func TestCodexKeptPlanning(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	sb := &fakeSandbox{}
	conv := []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Plan it", Text: "Plan it", Mode: agent.PhasePlan})}
	fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-fake-sol", MCPServers: []codextest.MCPServer{{Name: "linear", Tools: []string{"create_issue"}}}, Turn: func(turn *codextest.Turn, _ string) {
		turn.Usage(1000, 600, 80)
		turn.Plan("plan-1", "1. Fix the parser.")
	}}
	run := func(text string) agent.Kind {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Engine, f.lease.KeptSessions, f.noTasks = agent.PhasePlan, codex.Name, true, true
		if text != "" {
			conv = append(conv, envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: text, Mode: agent.PhasePlan}))
		}
		started := envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhasePlan})
		started.Turn = f.lease.Turn
		conv = append(conv, started)
		for i := range conv {
			conv[i].Seq = int64(i + 1)
		}
		f.conversation = slices.Clone(conv)
		sb.start = func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: new(true)}
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() {
			done <- runner.New(cfg, []runner.Engine{&codex.Engine{Logins: []agent.Login{agent.LoginSubscription}}}, io.Discard).WithSandbox(sb).WithHistory(conversation.Rules{}).Run(ctx)
		}()
		end := waitEnd(t, f)
		cancel()
		require.NoError(t, <-done)
		ended := envelope(end, agent.ActorRunner, agent.TurnCompleted{})
		ended.Turn = f.lease.Turn
		conv = append(conv, ended)
		return end
	}
	require.Equal(t, agent.KindTurnCompleted, run(""))
	require.Equal(t, agent.KindTurnCompleted, run("Shorter"))
	threads := fake.Threads()
	require.Len(t, threads, 2)
	assert.JSONEq(t, `"thread/resume"`, string(threads[1]["method"]))
	assert.Contains(t, string(threads[1]["config"]), `"linear":{"enabled":false}`, "the account's MCP servers off again")
	assert.Len(t, fake.Turns(), 2)

	fake.MCPServers[0].Stubborn = true
	assert.Equal(t, agent.KindTurnFailed, run("Again"))
	threads = fake.Threads()
	require.Len(t, threads, 4)
	assert.JSONEq(t, `"thread/resume"`, string(threads[2]["method"]))
	assert.JSONEq(t, `"thread/start"`, string(threads[3]["method"]), "a new thread in the same attempt, which fails as before")
	assert.Len(t, fake.Turns(), 2, "neither thread got the message")
}

// TestRunnerKeepSessionsSwitch keeps sessions as the host's own file says, and with no line in it as the lease's switch
// from the host's page says, from the next turn; the host reports its file's line and that it takes the lease's.
func TestRunnerKeepSessionsSwitch(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	for _, c := range []struct {
		name   string
		file   *bool
		page   bool
		second string
	}{
		{"page on", nil, true, "thread/resume"},
		{"page off, or an older server", nil, false, "thread/start"},
		{"file off wins", new(false), true, "thread/start"},
		{"file on still works", new(true), false, "thread/resume"},
	} {
		t.Run(c.name, func(t *testing.T) {
			sb := &fakeSandbox{}
			conv := []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Plan it", Text: "Plan it", Mode: agent.PhasePlan})}
			fake := &codextest.Fake{ThreadID: "thread-1", Model: "gpt-fake-sol", Turn: func(turn *codextest.Turn, _ string) {
				turn.Usage(1000, 600, 80)
				turn.Plan("plan-1", "1. Fix the parser.")
			}}
			var reported atomic.Pointer[agent.Capabilities]
			for _, text := range []string{"", "Shorter"} {
				f := newFakeServer(t)
				f.lease.Mode, f.lease.Engine, f.lease.KeptSessions, f.lease.KeepSessions, f.noTasks = agent.PhasePlan, codex.Name, true, c.page, true
				f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
					if req.Capabilities != nil {
						reported.Store(req.Capabilities)
					}
					return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
				}
				if text != "" {
					conv = append(conv, envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: text, Mode: agent.PhasePlan}))
				}
				started := envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhasePlan})
				started.Turn = f.lease.Turn
				conv = append(conv, started)
				for i := range conv {
					conv[i].Seq = int64(i + 1)
				}
				f.conversation = slices.Clone(conv)
				sb.start = func([]string) (*runner.Process, error) {
					stdin, stdout, wait := fake.Pipe()
					return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
				}
				cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: c.file}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					done <- runner.New(cfg, []runner.Engine{&codex.Engine{Logins: []agent.Login{agent.LoginSubscription}}}, io.Discard).WithSandbox(sb).WithHistory(conversation.Rules{}).Run(ctx)
				}()
				end := waitEnd(t, f)
				cancel()
				require.NoError(t, <-done)
				require.Equal(t, agent.KindTurnCompleted, end)
				ended := envelope(end, agent.ActorRunner, agent.TurnCompleted{})
				ended.Turn = f.lease.Turn
				conv = append(conv, ended)
			}
			threads := fake.Threads()
			require.Len(t, threads, 2)
			assert.JSONEq(t, `"`+c.second+`"`, string(threads[1]["method"]))
			caps := reported.Load()
			require.NotNil(t, caps)
			assert.Contains(t, caps.Extensions, agent.ExtensionKeepSessions)
			assert.Equal(t, c.file, caps.KeepSessions, "the file's line, so the page can say it wins")
		})
	}
}

// TestCodexPullTurn: a pull request turn runs as a node turn, in a thread kept nowhere, only on a version its proof
// passed on, and only when the thread loaded no instruction file and has no skill but Codex's own; otherwise it fails
// before any prompt.
func TestCodexPullTurn(t *testing.T) {
	defer agent.MockPullReviewVersions(agent.EngineCodex, []string{"0.167."})()
	system := codex.Skill{Name: "skill-creator", Path: "/sandbox/claude-own/skills/.system/skill-creator/SKILL.md", Scope: "system", Enabled: true}
	run := func(t *testing.T, fake *codextest.Fake) *fakeServer {
		t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
		f := newFakeServer(t)
		f.lease.Mode, f.lease.BaseSHA = agent.PhaseReview, strings.Repeat("b", 40)
		f.lease.Review = &agent.ReviewRange{BaseSHA: strings.Repeat("a", 40), HeadSHA: strings.Repeat("b", 40), Pull: &agent.PullReview{Number: 7, PullRef: "refs/pull/7/head", Title: "Add b", Author: "sam", Base: "main", Full: true}}
		f.conversation = []agent.Envelope{envelope(agent.KindReviewRequested, agent.ActorSystem, agent.ReviewRequested{ReviewRange: *f.lease.Review})}
		fake.ThreadID, fake.Model, fake.Features = "thread-1", "m", nodeFeatures()
		if fake.Cwd == "" {
			fake.Cwd, fake.Home = "/sandbox/claude-own", "/sandbox/claude-own"
		}
		runCodexIn(t, f, nil, &fakeSandbox{dir: t.TempDir(), start: func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}})
		return f
	}
	_, err := (&codex.Engine{}).Resume(t.Context(), &runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseReview, Review: &agent.ReviewRange{Pull: &agent.PullReview{Number: 7}}}})
	require.ErrorIs(t, err, runner.ErrResumeUnsupported, "its thread and home are gone")
	t.Run("Checked", func(t *testing.T) {
		fake := &codextest.Fake{Version: "0.167.2", Skills: []codex.Skill{system}, Turn: func(turn *codextest.Turn, _ string) {
			turn.ToolCall("call-1", "submit_review", map[string]any{"verdict": "sign_off", "summary": "Fine."})
			turn.Message("msg_1", "final_answer", "Done.")
		}}
		f := run(t, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		thread := fake.Threads()[0]
		assert.JSONEq(t, `true`, string(thread["ephemeral"]))
		assert.JSONEq(t, `"never"`, string(thread["approvalPolicy"]))
		var cfg struct {
			Features map[string]bool `json:"features"`
		}
		require.NoError(t, json.Unmarshal(thread["config"], &cfg))
		assert.Contains(t, cfg.Features, "shell_tool")
		assert.False(t, cfg.Features["shell_tool"])
		tools := string(thread["dynamicTools"])
		for _, name := range []string{"read_file", "list_files", "search_files", "read_diff", "submit_review"} {
			assert.Contains(t, tools, `"name":"`+name+`"`)
		}
		assert.Equal(t, []agent.ReviewCompleted{{Verdict: agent.VerdictSignOff, Summary: "Fine."}}, sent[agent.ReviewCompleted](f, agent.KindReviewCompleted))
	})
	for name, fake := range map[string]*codextest.Fake{
		"unchecked version":  {Version: "0.171.0", Skills: []codex.Skill{system}},
		"instruction source": {Version: "0.167.2", Skills: []codex.Skill{system}, InstructionSources: []string{"/fake/cwd/AGENTS.md"}},
		"repo skill":         {Version: "0.167.2", Skills: []codex.Skill{system, {Name: "canary", Path: "/fake/cwd/.agents/skills/canary/SKILL.md", Scope: "repo", Enabled: true}}},
		"user skill":         {Version: "0.167.2", Skills: []codex.Skill{{Name: "mine", Path: "/sandbox/claude-own/skills/mine/SKILL.md", Scope: "user", Enabled: true}}},
		"cwd not its home":   {Version: "0.167.2", Skills: []codex.Skill{system}, Cwd: "/tmp/x", Home: "/sandbox/claude-own"},
		"no skills list":     {Version: "0.167.2"},
	} {
		t.Run(name, func(t *testing.T) {
			ran := false
			fake.Turn = func(*codextest.Turn, string) { ran = true }
			f := run(t, fake)
			require.Equal(t, agent.KindTurnFailed, waitEnd(t, f))
			assert.Equal(t, []agent.TurnFailed{{Reason: "no_reviews"}}, sent[agent.TurnFailed](f, agent.KindTurnFailed))
			assert.False(t, ran)
		})
	}
}
