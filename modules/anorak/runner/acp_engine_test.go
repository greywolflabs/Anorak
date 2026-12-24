// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/acp"
	"gitea.dev/modules/anorak/runner/acp/acptest"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"
	"gitea.dev/modules/util"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeACPSpec is an ACP engine as the engine list would declare one, with its plan mode and efforts checked on 1.0.
func fakeACPSpec() agent.Engine {
	return agent.Engine{Name: "fakeacp", Display: "Fake ACP", ACP: &agent.ACP{
		Args: []string{"acp"}, Efforts: []string{"low", "high"}, EffortVersions: []string{"1.0."}, PlanVersions: []string{"1.0."}, PlanMode: "plan",
		ResumeVersions: []string{"1.0."},
	}}
}

// runACP runs the ACP engine against the server, in a sandbox whose program is the fake agent, and answers the argument
// lists it was started with.
func runACP(t *testing.T, f *fakeServer, cfg *runner.Config, spec agent.Engine, fake *acptest.Fake, more ...func(*fakeSandbox)) chan []string {
	args, _ := runACPLog(t, f, cfg, spec, fake, more...)
	return args
}

func runACPLog(t *testing.T, f *fakeServer, cfg *runner.Config, spec agent.Engine, fake *acptest.Fake, more ...func(*fakeSandbox)) (chan []string, *syncWriter) {
	args := make(chan []string, 4)
	f.lease.Engine = spec.Name
	if cfg == nil {
		cfg = &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	}
	engine := &acp.Engine{Spec: spec, Logins: []agent.Login{agent.LoginSubscription}, ClientVersion: "1.2.3"}
	sb := &fakeSandbox{start: func(a []string) (*runner.Process, error) {
		args <- a
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}}
	if fake.Dial == nil { // a test that sets its own has no bridge
		sb.bridge, fake.Dial = testBridge(t)
	}
	for _, m := range more {
		m(sb)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var log syncWriter
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, &log).WithSandbox(sb).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	return args, &log
}

// testBridge is a tools bridge on sockets in a temporary folder, its listener the sandbox's, and how the fake agent
// reaches it, as the stub would.
func testBridge(t *testing.T) (bridgeStart, func(acp.MCPServer) (io.ReadWriteCloser, error)) {
	dir := t.TempDir()
	var n atomic.Int64
	start := func(token string, _ *runner.Process) (*runner.Process, *runner.MCPStdio, error) {
		socket := filepath.Join(dir, strconv.FormatInt(n.Add(1), 10))
		ln, err := net.Listen("unix", socket)
		if err != nil {
			return nil, nil, err
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan struct{})
		go func() {
			_ = runner.ServeBridge(ctx, ln, token, nil, inR, outW)
			_ = outW.Close()
			close(served)
		}()
		wait := func() error { <-served; return nil }
		return runner.NewProcess(inW, outR, wait, func() error { cancel(); return nil }), &runner.MCPStdio{Command: "anorak-stub", Args: []string{socket}}, nil
	}
	dial := func(server acp.MCPServer) (io.ReadWriteCloser, error) {
		token := ""
		for _, v := range server.Env {
			if v.Name == runner.BridgeTokenEnv {
				token = v.Value
			}
		}
		c, err := net.Dial("unix", server.Args[0])
		if err != nil {
			return nil, err
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() {
			_ = runner.DialBridge(c, token, inR, outW)
			_ = outW.Close()
		}()
		return struct {
			io.Reader
			io.WriteCloser
		}{outR, inW}, nil
	}
	return start, dial
}

// TestACPBuildTurn runs a build turn end to end: the session opens in the worktree with the lease's model, the first
// prompt carries Anorak's instructions and the conversation, texts and tool output stream redacted, tool calls show
// by kind, a permission request the person denies is refused with the agent's reject-once option, and the turn
// completes with claims.
func TestACPBuildTurn(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	f := newFakeServer(t)
	f.lease.Mode, f.lease.Model, f.lease.Branch, f.lease.BaseBranch = agent.PhaseBuild, "fake-large", "task/1-fix", "main"
	f.conversation = []agent.Envelope{
		envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix the bug", Text: "Find the bug"}),
		envelope(agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: "Now fix it", Mode: agent.PhaseBuild}),
		envelope(agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: agent.PhaseBuild}),
	}
	var streamed strings.Builder
	f.deltaBodies = func(b agent.DeltaBatch) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, d := range b.Deltas {
			streamed.WriteString(d.Text)
		}
	}
	answerApprovals(f, func(string) agent.ApprovalDecision { return agent.Deny })
	var asked string
	fake := &acptest.Fake{Models: []string{"fake-small", "fake-large"}, Turn: func(turn *acptest.Turn, _ string) {
		turn.Thought("Looking around")
		turn.Message(chunks("Fixing it: "+allSecrets(true), 7)...)
		turn.ToolCall("call-1", "execute", "make test", map[string]any{"command": "make test"})
		turn.Update(map[string]any{
			"sessionUpdate": acp.UpdateToolCallUpdate, "toolCallId": "call-1", "status": "in_progress",
			"content": []any{map[string]any{"type": "content", "content": map[string]string{"type": "text", "text": "PASS " + agenttest.SecretFixtures[0].Text}}},
		})
		turn.ToolResult("call-1", acp.ToolCompleted, "")
		turn.ToolCall("call-2", "edit", "Edit parser.go", map[string]any{"path": "parser.go"})
		asked = turn.Ask("call-2", "edit", "Edit parser.go", map[string]any{"path": "parser.go"})
		turn.ToolResult("call-2", acp.ToolFailed, "The user declined this tool call")
		turn.Usage(5200, 200000)
		turn.Message("Couldn't edit.")
	}}
	args := runACP(t, f, nil, fakeACPSpec(), fake)
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))

	assert.Equal(t, []string{"acp"}, <-args)
	assert.Equal(t, acp.Implementation{Name: "Anorak", Title: "Anorak", Version: "1.2.3"}, fake.Client())
	sessions := fake.Sessions()
	require.Len(t, sessions, 1)
	assert.JSONEq(t, `"session/new"`, string(sessions[0]["method"]))
	assert.JSONEq(t, `"/sandbox/worktree"`, string(sessions[0]["cwd"]))
	assert.Contains(t, string(sessions[0]["mcpServers"]), `"name":"anorak"`, "the tools bridge")
	settings := fake.Settings()
	require.Len(t, settings, 1, "the model only: a build turn keeps the agent's mode")
	assert.JSONEq(t, `"model"`, string(settings[0]["configId"]))
	assert.JSONEq(t, `"fake-large"`, string(settings[0]["value"]))
	prompts := fake.Prompts()
	require.Len(t, prompts, 1)
	text := prompts[0][0].Text
	assert.True(t, strings.HasPrefix(text, "<anorak_instructions>\n"), text)
	assert.Contains(t, text, "task/1-fix")
	assert.True(t, strings.HasSuffix(text, "Now fix it"), text)

	assert.Equal(t, acp.OptionRejectOnce, asked, "refused, never cancelled when the agent offers a reject")
	calls := sent[agent.ToolCall](f, agent.KindToolCall)
	require.Len(t, calls, 2)
	assert.Equal(t, agent.ToolCall{CallID: "call-1", Tool: "Bash", Title: "make test", Input: json.Value(`{"command":"make test"}`)}, calls[0])
	assert.Equal(t, "Edit", calls[1].Tool)
	results := sent[agent.ToolResult](f, agent.KindToolResult)
	require.Len(t, results, 2)
	assert.Equal(t, agent.ToolOK, results[0].Status)
	assert.Equal(t, agent.ToolDenied, results[1].Status)
	thinking := sent[agent.Thinking](f, agent.KindAgentThinking)
	require.Len(t, thinking, 1)
	assert.Equal(t, "Looking around", thinking[0].Text)
	messages := sent[agent.MessageAgent](f, agent.KindMessageAgent)
	require.Len(t, messages, 2)
	assert.Equal(t, "Couldn't edit.", messages[1].Text)

	done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
	require.Len(t, done, 1)
	claims := done[0].Claims
	require.NotNil(t, claims)
	assert.Equal(t, "1.0.0", claims.EngineVersion)
	assert.Equal(t, "fake-large", claims.ModelReported)
	assert.Equal(t, &agent.ContextWindow{UsedTokens: 5200, WindowTokens: 200000}, claims.ContextWindow)

	f.mu.Lock()
	defer f.mu.Unlock()
	assert.Contains(t, streamed.String(), "Fixing it: ")
	assert.Contains(t, streamed.String(), "PASS ", "the command's output streamed")
	assert.Contains(t, streamed.String(), "[REDACTED:")
	agenttest.AssertNoSecrets(t, f.bodies.String())
}

// TestACPTurnSettings: an effort, a planning turn and a review turn run only where the engine list says they were
// checked, both setting shapes work, and a missing sign-in fails the turn for good.
// freeLimit is OpenCode's free models refusing a prompt.
func freeLimit(turn *acptest.Turn, _ string) {
	turn.Fail(-32603, "Internal error: Free usage limit reached. Connect a provider or subscribe to OpenCode Go to keep going, or switch models.",
		map[string]any{"service": "session", "errorName": "provider.free-limit", "status": 429, "retryAfterMs": 4169000})
}

func TestACPTurnSettings(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	turn := func(t *testing.T, mode agent.Phase, effort string, spec agent.Engine, fake *acptest.Fake) *fakeServer {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Effort, f.lease.Branch, f.lease.BaseBranch = mode, effort, "task/1-fix", "main"
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.Deny })
		runACP(t, f, nil, spec, fake)
		waitEnd(t, f)
		return f
	}
	failed := func(f *fakeServer) []agent.TurnFailed { return sent[agent.TurnFailed](f, agent.KindTurnFailed) }

	t.Run("Effort", func(t *testing.T) {
		fake := &acptest.Fake{Efforts: []string{"low", "high"}}
		f := turn(t, agent.PhaseBuild, "high", fakeACPSpec(), fake)
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1)
		assert.JSONEq(t, `"effort"`, string(fake.Settings()[0]["configId"]))
		assert.Equal(t, "high", sent[agent.TurnCompleted](f, agent.KindTurnCompleted)[0].Claims.EffortReported)
	})

	t.Run("EffortNotChecked", func(t *testing.T) {
		fake := &acptest.Fake{Version: "2.0.0", Efforts: []string{"low", "high"}}
		f := turn(t, agent.PhaseBuild, "high", fakeACPSpec(), fake)
		assert.Equal(t, []agent.TurnFailed{{Reason: "effort_unsupported"}}, failed(f))
		assert.Empty(t, fake.Sessions(), "no session opened")
	})

	t.Run("TooOld", func(t *testing.T) {
		spec := fakeACPSpec()
		spec.ACP.MinVersion = "1.1.0"
		fake := &acptest.Fake{}
		f := turn(t, agent.PhaseBuild, "", spec, fake)
		assert.Equal(t, []agent.TurnFailed{{Reason: "engine_failed", Retryable: true}}, failed(f))
		assert.Empty(t, fake.Sessions(), "nothing of a version older than the oldest checked runs")
	})

	t.Run("Refused", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Branch, f.lease.BaseBranch = "task/1-fix", "main"
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
		runACP(t, f, nil, fakeACPSpec(), &acptest.Fake{}, func(sb *fakeSandbox) {
			sb.start = func([]string) (*runner.Process, error) {
				inR, inW := io.Pipe()
				_ = inR.Close()
				outR, outW := io.Pipe()
				_ = outW.Close()
				refused := fmt.Errorf("%w: exit status 1", &runner.LauncherSaid{Line: "Error: .agents/mcp_config.json is empty"})
				return runner.NewProcess(inW, outR, func() error { return refused }, func() error { return nil }), nil
			}
		})
		waitEnd(t, f)
		assert.Equal(t, []agent.TurnFailed{{Reason: "engine_failed", Retryable: true, Detail: ".agents/mcp_config.json is empty"}}, failed(f), "why the host refused, cleaned")
	})

	t.Run("ModelServer", func(t *testing.T) {
		// OpenCode names the server's models by its provider, and a server it can't reach fails the turn as one that
		// doesn't answer
		spec := fakeACPSpec()
		spec.Name = agent.EngineOpenCode
		fake := &acptest.Fake{Models: []string{"anorak/qwen3:8b"}, Turn: func(turn *acptest.Turn, _ string) {
			turn.Fail(-32603, "Internal error: ECONNREFUSED: Unable to connect.", map[string]string{"service": "session", "errorName": "provider.transport"})
		}}
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Model, f.lease.Login = agent.PhaseBuild, "qwen3:8b", agent.LoginModelServer
		f.lease.ModelServer = &agent.LeaseModelServer{Name: "home-ollama", URL: "http://gpu.lan:11434", Kind: agent.KindChat}
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.Deny })
		runACP(t, f, nil, spec, fake)
		waitEnd(t, f)
		assert.Equal(t, []agent.TurnFailed{{Reason: agent.FailModelServerUnreachable, Retryable: true}}, failed(f))
		assert.JSONEq(t, `"anorak/qwen3:8b"`, string(fake.Settings()[0]["value"]))
	})

	t.Run("FreeModels", func(t *testing.T) { // their shared limit ran out: later may do
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), &acptest.Fake{Turn: freeLimit})
		assert.Equal(t, []agent.TurnFailed{{Reason: agent.FailFreeModelsRefused, Retryable: true}}, failed(f))
	})

	t.Run("EffortNotOffered", func(t *testing.T) {
		f := turn(t, agent.PhaseBuild, "high", fakeACPSpec(), &acptest.Fake{})
		assert.Equal(t, []agent.TurnFailed{{Reason: "effort_unsupported"}}, failed(f))
	})

	t.Run("Plan", func(t *testing.T) {
		// the older shape, with mode IDs as URLs, as Copilot's
		fake := &acptest.Fake{
			Legacy: true, Modes: []string{"https://agentclientprotocol.com/session-modes#agent", "https://agentclientprotocol.com/session-modes#plan"},
			Turn: func(turn *acptest.Turn, _ string) {
				turn.Message("Looking.")
				turn.ToolCall("call-1", "read", "Read parser.go", map[string]any{"path": "parser.go"})
				turn.ToolResult("call-1", acp.ToolCompleted, "package parser")
				turn.Message("1. Fix the parser.")
			},
		}
		f := turn(t, agent.PhasePlan, "", fakeACPSpec(), fake)
		settings := fake.Settings()
		require.Len(t, settings, 1)
		assert.JSONEq(t, `"session/set_mode"`, string(settings[0]["method"]))
		assert.JSONEq(t, `"https://agentclientprotocol.com/session-modes#plan"`, string(settings[0]["modeId"]))
		plans := sent[agent.PlanRevised](f, agent.KindPlanRevised)
		require.Len(t, plans, 1, "the final message, not the one before the tool call")
		assert.Equal(t, "1. Fix the parser.", plans[0].Text)
		done := sent[agent.TurnCompleted](f, agent.KindTurnCompleted)
		require.Len(t, done, 1)
		assert.Equal(t, plans[0].RevisionID, done[0].PlanRevision)
	})

	t.Run("PlanNotChecked", func(t *testing.T) {
		spec := fakeACPSpec()
		spec.ACP.PlanVersions, spec.ACP.PlanMode = nil, ""
		fake := &acptest.Fake{}
		f := turn(t, agent.PhasePlan, "", spec, fake)
		assert.Equal(t, []agent.TurnFailed{{Reason: "mode_unsupported"}}, failed(f))
		assert.Empty(t, fake.Sessions())
	})

	t.Run("PlanModeMissing", func(t *testing.T) {
		f := turn(t, agent.PhasePlan, "", fakeACPSpec(), &acptest.Fake{Modes: []string{"build"}})
		assert.Equal(t, []agent.TurnFailed{{Reason: "mode_unsupported"}}, failed(f))
	})

	t.Run("ReviewNotChecked", func(t *testing.T) {
		spec := fakeACPSpec()
		spec.ACP.PlanVersions, spec.ACP.PlanMode = nil, ""
		f := turn(t, agent.PhaseReview, "", spec, &acptest.Fake{})
		assert.Equal(t, []agent.TurnFailed{{Reason: "mode_unsupported"}}, failed(f), "a review runs only in a checked planning mode")
	})

	t.Run("LoginRequired", func(t *testing.T) {
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), &acptest.Fake{LoginRequired: true})
		assert.Equal(t, []agent.TurnFailed{{Reason: "login_required"}}, failed(f))
	})

	t.Run("SignInPrompt", func(t *testing.T) { // Gemini CLI waits for its sign-in's code before it answers initialize
		spec := fakeACPSpec()
		spec.ACP.SignInPrompt = `Please visit the following URL to authorize`
		fake := &acptest.Fake{SignInWait: "\x1b[1mPlease visit the following URL to authorize the application: https://accounts.example/o\x1b[0m"}
		f := turn(t, agent.PhaseBuild, "", spec, fake)
		assert.Equal(t, []agent.TurnFailed{{Reason: "login_required"}}, failed(f))
	})

	t.Run("RefusedForSignIn", func(t *testing.T) { // the sandbox found no sign-in and started nothing
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), &acptest.Fake{Refused: fmt.Errorf("%w: exit status 2", runner.ErrLoginRequired)})
		assert.Equal(t, []agent.TurnFailed{{Reason: "login_required"}}, failed(f))
	})

	t.Run("RejectEndsCancelled", func(t *testing.T) {
		// OpenCode ends a prompt whose tool call was refused as cancelled
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			turn.Ask("call-1", "execute", "rm -rf build", map[string]any{"command": "rm -rf build"})
			turn.Update(map[string]any{
				"sessionUpdate": acp.UpdateToolCallUpdate, "toolCallId": "call-1", "status": "in_progress",
				"content": []any{map[string]any{"type": "content", "content": map[string]string{"type": "text", "text": "late output"}}},
			})
			turn.Stop(acp.StopCancelled)
		}}
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), fake)
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1)
		results := sent[agent.ToolResult](f, agent.KindToolResult)
		require.Len(t, results, 1, "the refusal ended the call, which the agent never did")
		assert.Equal(t, agent.ToolDenied, results[0].Status)
		f.mu.Lock()
		defer f.mu.Unlock()
		assert.NotContains(t, f.bodies.String(), "late output", "nothing streams for a call that ended")
	})

	t.Run("Refusal", func(t *testing.T) {
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) { turn.Stop(acp.StopRefusal) }})
		assert.Equal(t, []agent.TurnFailed{{Reason: "engine_error"}}, failed(f), "the model refused: trying again won't help")
	})

	t.Run("OwnLimit", func(t *testing.T) {
		// the agent stopped on its own limit: what it did stays, and a plan cut short isn't proposed
		f := turn(t, agent.PhasePlan, "", fakeACPSpec(), &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			turn.Message("1. Fix the")
			turn.Stop(acp.StopMaxTurnRequests)
		}})
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1)
		assert.Empty(t, sent[agent.PlanRevised](f, agent.KindPlanRevised))
		assert.Len(t, sent[agent.MessageAgent](f, agent.KindMessageAgent), 1)
	})

	t.Run("CancelledByItself", func(t *testing.T) {
		f := turn(t, agent.PhaseBuild, "", fakeACPSpec(), &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) { turn.Stop(acp.StopCancelled) }})
		assert.Equal(t, []agent.TurnFailed{{Reason: "engine_error", Retryable: true}}, failed(f))
	})
}

// TestACPApprovals: a permission request goes to the approval gate, which answers the agent's allow-once option or
// refuses with its reject-once one; allow always never reaches the agent, Anorak's grants cover only commands by their
// text and edits, and an interrupt cancels the request it waits on.
func TestACPApprovals(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	build := func(t *testing.T) *fakeServer {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Branch, f.lease.BaseBranch, f.lease.Decisions = agent.PhaseBuild, "task/1-fix", "main", agent.ApprovalOptions()
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
		return f
	}
	command := map[string]any{"command": "make test"}

	t.Run("AllowAndGrant", func(t *testing.T) {
		f := build(t)
		answerApprovals(f, func(tool string) agent.ApprovalDecision {
			return map[string]agent.ApprovalDecision{"Bash": agent.AllowTask, "web_lookup": agent.AllowOnce}[tool]
		})
		var answers []string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			turn.ToolCall("call-1", "execute", "make test", command)
			answers = append(answers, turn.Ask("call-1", "execute", "make test", command))
			turn.ToolResult("call-1", acp.ToolCompleted, "PASS")
			answers = append(answers, turn.Ask("call-2", "execute", "make test", command)) // the grant covers it
			answers = append(answers, turn.Ask("call-3", "other", "web_lookup", map[string]any{"q": "x"}))
		}}
		runACP(t, f, nil, fakeACPSpec(), fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, []string{acp.OptionAllowOnce, acp.OptionAllowOnce, acp.OptionAllowOnce}, answers, "never allow_always, which the agent could keep")
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 2, "the grant answered the second command")
		assert.Equal(t, agent.ApprovalRequested{RequestID: approvals[0].RequestID, CallID: "call-1", Tool: "Bash", Summary: "make test", Options: agent.ApprovalOptions()}, approvals[0])
		assert.Equal(t, "web_lookup", approvals[1].Tool)
		assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, approvals[1].Options, "no grant stands for a call the agent names")
	})

	t.Run("GooseOwnTools", func(t *testing.T) { // goose sends its tool calls without a kind, its tool in their _meta
		f := build(t)
		answerApprovals(f, func(tool string) agent.ApprovalDecision {
			if tool == "Bash" {
				return agent.AllowTask
			}
			return agent.AllowOnce
		})
		first := func(turn *acptest.Turn, id, title, tool, ext string, input any) {
			turn.Update(map[string]any{
				"sessionUpdate": acp.UpdateToolCall, "toolCallId": id, "title": title, "status": "pending", "rawInput": input,
				"_meta": map[string]any{"goose": map[string]any{"toolCall": map[string]any{"toolName": tool, "extensionName": ext}}},
			})
		}
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			first(turn, "call-1", "running the tests", "shell", "developer", command)
			turn.Ask("call-1", "", "developer: shell · make test", command)
			first(turn, "call-2", "again", "shell", "developer", command)
			turn.Ask("call-2", "", "developer: shell · make test", command) // the grant covers it
			turn.ToolCall("call-3", "", "edit · notes", map[string]any{"path": "notes"})
			turn.Ask("call-3", "", "edit · notes", map[string]any{"path": "notes"}) // a tool's title alone names nothing
			first(turn, "call-4", "shell · make test", "shell", "other_ext", command)
			turn.Ask("call-4", "", "other ext: shell · make test", command)
		}}
		spec := fakeACPSpec()
		spec.Name, spec.FromList = "goose", true
		runACP(t, f, nil, spec, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
		require.Len(t, approvals, 3, "the grant answered the second command")
		assert.Equal(t, "Bash", approvals[0].Tool)
		assert.Equal(t, "make test", approvals[0].Summary)
		assert.Contains(t, approvals[0].Options, agent.AllowTask)
		for _, a := range approvals[1:] {
			assert.NotEqual(t, "Bash", a.Tool, a.CallID)
			assert.NotEqual(t, "Edit", a.Tool, a.CallID)
			assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, a.Options, a.CallID)
		}
	})

	t.Run("Reject", func(t *testing.T) {
		f := build(t)
		answerApprovals(f, func(string) agent.ApprovalDecision { return agent.Deny })
		var answer string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			answer = turn.Ask("call-1", "edit", "Edit parser.go", map[string]any{"path": "parser.go"})
			turn.ToolResult("call-1", acp.ToolFailed, "The user declined this tool call")
			turn.Stop(acp.StopCancelled) // as OpenCode ends it
		}}
		runACP(t, f, nil, fakeACPSpec(), fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, acp.OptionRejectOnce, answer)
		results := sent[agent.ToolResult](f, agent.KindToolResult)
		require.Len(t, results, 1)
		assert.Equal(t, agent.ToolDenied, results[0].Status)
	})

	t.Run("RefusedWithoutCard", func(t *testing.T) {
		for name, tc := range map[string]struct {
			mode    agent.Phase
			options []acp.PermissionOption
		}{
			"Plan":        {mode: agent.PhasePlan},
			"NoAllowOnce": {mode: agent.PhaseBuild, options: []acp.PermissionOption{{OptionID: "a", Kind: acp.OptionAllowAlways}, {OptionID: "r", Kind: acp.OptionRejectOnce}}},
		} {
			t.Run(name, func(t *testing.T) {
				f := build(t)
				f.lease.Mode = tc.mode
				var answer string
				fake := &acptest.Fake{PermissionOptions: tc.options, Turn: func(turn *acptest.Turn, _ string) {
					answer = turn.Ask("call-1", "execute", "rm -rf build", map[string]any{"command": "rm -rf build"})
				}}
				runACP(t, f, nil, fakeACPSpec(), fake)
				require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
				assert.Equal(t, acp.OptionRejectOnce, answer)
				assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
			})
		}
	})

	t.Run("InterruptWhileAsking", func(t *testing.T) {
		f := build(t)
		f.renew = func(agent.RenewRequest) (int, any) {
			resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			if slices.Contains(f.kinds(), agent.KindApprovalRequested) {
				resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
			}
			return 200, resp
		}
		var answer string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			answer = turn.Ask("call-1", "execute", "make deploy", map[string]any{"command": "make deploy"})
			turn.WaitCancel()
		}}
		runACP(t, f, nil, fakeACPSpec(), fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "the person ended the step")
		assert.Equal(t, acp.OutcomeCancelled, answer, "a pending request is answered cancelled, as ACP asks")
		assert.Equal(t, 1, fake.Cancels())
	})

	t.Run("AskAfterInterrupt", func(t *testing.T) {
		// a call the agent asks about once the prompt is cancelled is cancelled too, even one an earlier grant covers
		f := build(t)
		earlier := uuid.Must(uuid.NewV7()).String()
		f.conversation = append(f.conversation,
			envelope(agent.KindToolCall, agent.ActorAgent, agent.ToolCall{CallID: "call-0", Tool: "Bash", Title: "make test", Input: json.Value(`{"command":"make test"}`)}),
			envelope(agent.KindApprovalRequested, agent.ActorAgent, agent.ApprovalRequested{RequestID: earlier, CallID: "call-0", Tool: "Bash", Options: []agent.ApprovalDecision{agent.AllowTask}}),
			envelope(agent.KindApprovalAnswered, agent.ActorUser, agent.ApprovalAnswered{RequestID: earlier, Decision: agent.AllowTask}))
		f.renew = func(agent.RenewRequest) (int, any) {
			resp := agent.RenewResponse{ExpiresAt: time.Now().Add(time.Minute)}
			if slices.Contains(f.kinds(), agent.KindMessageAgent) {
				resp.Commands, resp.Cursor = []agent.Command{{ID: "stop-step", Seq: 1, Op: agent.CommandInterrupt}}, 1
			}
			return 200, resp
		}
		var answers []string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			turn.Message("Testing.")
			turn.ToolCall("call-1", "think", "Thinking", nil) // ends the message, so it goes out
			turn.WaitCancel()
			answers = append(answers, turn.Ask("call-2", "execute", "make test", command), turn.Ask("call-3", "execute", "make deploy", map[string]any{"command": "make deploy"}))
		}}
		runACP(t, f, nil, fakeACPSpec(), fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, []string{acp.OutcomeCancelled, acp.OutcomeCancelled}, answers)
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), "no card after the interrupt")
	})
}

// TestACPResume: after a runner restart, a turn that reached the agent's session resumes it on a checked version,
// with session/resume or else session/load, whose replay stays out; otherwise the turn's next attempt starts over.
func TestACPResume(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	resumeFrom := func(t *testing.T, f *fakeServer, st map[string]any) *runner.Config {
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
		require.NoError(t, os.Mkdir(cfg.SpoolDir, 0o700))
		f.lease.Engine, f.lease.Mode, f.polled, f.noTasks = fakeACPSpec().Name, agent.PhaseBuild, true, true
		b, err := json.Marshal(map[string]any{"lease": f.lease, "engine_state": st})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(cfg.SpoolDir, f.lease.Attempt+".json"), b, 0o600))
		return cfg
	}
	reached := map[string]any{"session_id": "sess-7", "submitted": true}

	for name, fake := range map[string]*acptest.Fake{
		"Resume": {Resume: true, LoadSession: true},
		"Load":   {LoadSession: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeServer(t)
			fake.Turn = func(turn *acptest.Turn, _ string) { turn.Message("Carrying on.") }
			runACP(t, f, resumeFrom(t, f, reached), fakeACPSpec(), fake)
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
			sessions := fake.Sessions()
			require.Len(t, sessions, 1)
			assert.JSONEq(t, map[string]string{"Resume": `"session/resume"`, "Load": `"session/load"`}[name], string(sessions[0]["method"]))
			assert.JSONEq(t, `"sess-7"`, string(sessions[0]["sessionId"]))
			assert.Contains(t, string(sessions[0]["mcpServers"]), `"name":"anorak"`, "the tools bridge again")
			prompts := fake.Prompts()
			require.Len(t, prompts, 1)
			assert.Contains(t, prompts[0][0].Text, "Carry on with the turn where it left off")
			messages := sent[agent.MessageAgent](f, agent.KindMessageAgent)
			require.Len(t, messages, 1, "the replay stays out")
			assert.Equal(t, "Carrying on.", messages[0].Text)
			assert.Empty(t, sent[agent.ToolCall](f, agent.KindToolCall))
		})
	}

	t.Run("NotChecked", func(t *testing.T) {
		f := newFakeServer(t)
		spec := fakeACPSpec()
		spec.ACP.ResumeVersions = nil
		fake := &acptest.Fake{Resume: true}
		_, log := runACPLog(t, f, resumeFrom(t, f, reached), spec, fake)
		require.Eventually(t, func() bool { return strings.Contains(log.String(), "the engine can't resume") }, 5*time.Second, 10*time.Millisecond)
		assert.Empty(t, fake.Sessions(), "no session opened again")
	})

	for name, st := range map[string]map[string]any{
		"BeforeTheTurn":   {"session_id": "sess-7"},
		"AfterPublishing": {"session_id": "sess-7", "submitted": true, "published": true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeServer(t)
			fake := &acptest.Fake{Resume: true}
			args, log := runACPLog(t, f, resumeFrom(t, f, st), fakeACPSpec(), fake)
			require.Eventually(t, func() bool { return strings.Contains(log.String(), "the engine can't resume") }, 5*time.Second, 10*time.Millisecond)
			assert.Empty(t, args, "the agent never started")
		})
	}
}

// TestACPKeptSession: on a version the engine list says was checked to continue, the folder's next turn of the task
// continues the kept session with session/resume, its prompt the turn's rules and what happened since. A completed
// compaction, a long pause, changed instructions or a state the turn's end didn't save start new; a session the agent
// no longer has, or a version nobody checked, starts new in the same attempt. An agent from the ACP list never continues.
func TestACPKeptSession(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	sb := &fakeSandbox{}
	var conv []agent.Envelope
	add := func(turn string, kind agent.Kind, actor agent.ActorType, data any) {
		e := envelope(kind, actor, data)
		e.Turn, e.Seq = turn, int64(len(conv)+1)
		conv = append(conv, e)
	}
	add("", agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Find the bug", AutoTitle: true, Text: "Find the bug", Mode: agent.PhaseBuild})
	note, instructions, records, mode := "Prefers short PRs.", "", true, agent.PhaseBuild
	plain := func(turn *acptest.Turn, _ string) {
		turn.Usage(1080, 200_000)
		turn.PromptUsage(acp.Usage{InputTokens: 400, CachedReadTokens: 600, OutputTokens: 80})
		turn.Message("Done.")
	}
	compaction := func(meta any) map[string]any { return map[string]any{"fake/compaction": meta} }
	fake := &acptest.Fake{Resume: true, Turn: plain}
	engineFor := func(spec agent.Engine) *acp.Engine {
		spec.ACP.VersionArgs, spec.ACP.Status.Args = []string{"--version"}, []string{"status"}
		e := &acp.Engine{Spec: spec, Logins: []agent.Login{agent.LoginSubscription}, ClientVersion: "1.2.3"}
		_, _ = e.CheckConnection(t.Context(), func(context.Context, bool, ...string) ([]byte, error) { return []byte("fake 1.0.0"), nil }) // as a host's check at its start
		return e
	}
	spec := fakeACPSpec()
	spec.ACP.ContinueVersions, spec.ACP.SessionGone, spec.ACP.CompactionMeta = []string{"1.0."}, "^session not found", "fake/compaction"
	engine := engineFor(spec)
	var items []agent.ContextItem
	type ran struct {
		methods []string // of the sessions it opened
		said    string   // its first prompt
		log     string
	}
	// run runs the task's next build turn, for the person's message text, on a host with the switch or without
	run := func(keep bool, text string) ran {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Branch, f.lease.BaseBranch, f.lease.CredentialOwner = mode, "task/1-fix", "main", 2
		f.lease.Instructions, f.lease.KeptSessions, f.lease.TaskReferences = instructions, records, true
		f.lease.Engine = engine.Spec.Name
		f.lease.Tasks = &agent.TaskSnapshot{Tasks: []agent.TaskSummary{{Index: 2, Title: "Add a cache", Status: agent.StatusRunning}}}
		f.memory = &agent.MemorySnapshot{Head: "abc", Notes: []agent.MemoryNote{{Note: "user", Entries: []string{note}, Gauge: "USER 1% — 18/1,375"}}}
		if text != "" {
			add("", agent.KindMessageUser, agent.ActorUser, agent.MessageUser{Text: text, Mode: mode})
		}
		add(f.lease.Turn, agent.KindTurnStarted, agent.ActorSystem, agent.TurnStarted{Mode: mode})
		f.conversation = slices.Clone(conv)
		sb.start = func([]string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
		}
		sessions, prompts := len(fake.Sessions()), len(fake.Prompts())
		cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool"), KeepSessions: new(keep)}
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
		assert.Equal(t, agent.Usage{InputTokens: 400, CacheReadTokens: 600, OutputTokens: 80}, *completed[0].Claims.Usage)
		add(f.lease.Turn, agent.KindTurnCompleted, agent.ActorRunner, agent.TurnCompleted{Title: "Bug fix"})
		var r ran
		for _, s := range fake.Sessions()[sessions:] {
			var method string
			require.NoError(t, json.Unmarshal(s["method"], &method))
			r.methods = append(r.methods, method)
		}
		require.Len(t, fake.Prompts()[prompts:], 1, "a single prompt of a single session got the message")
		r.said, r.log = fake.Prompts()[prompts][0].Text, out.String()
		return r
	}
	// told is the names of what the folder's kept session was told
	told := func() []string {
		require.NotNil(t, sb.session)
		assert.Equal(t, "fakeacp", sb.session.Engine)
		var st struct {
			SessionID string            `json:"session_id"`
			Ended     bool              `json:"ended"`
			Told      map[string]string `json:"told"`
		}
		require.NoError(t, json.Unmarshal(sb.session.State, &st))
		assert.Equal(t, "sess-1", st.SessionID)
		assert.True(t, st.Ended)
		return slices.Sorted(maps.Keys(st.Told))
	}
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
	assert.Equal(t, []string{"session/new"}, r.methods)
	assert.Subset(t, told(), []string{"memory", "rules.task", "rules.mode", "turn.branch", "turn.title"})
	session, opening, ok := strings.Cut(r.said, "</anorak_instructions>\n\n")
	require.True(t, ok, r.said)
	assert.Contains(t, session, "This is a build turn")
	assert.NotContains(t, session, "task/1-fix", "the branch is the turn's rules")
	rules, rest := turnRules(opening)
	assert.Contains(t, rules, "The task's branch is task/1-fix, from main")
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.Contains(t, r.log, "session=new\n")
	assert.Regexp(t, `the turn's tokens".* input=400 cache_write=0 cache_read=600 output=80 prompts=1\n`, r.log)
	recorded("first")

	add("", agent.KindCheckpoint, agent.ActorRunner, agent.Checkpoint{SHA: "abc", Branch: "task/1-fix"})
	records = false
	r = run(true, "Now add a test")
	assert.Equal(t, []string{"session/resume"}, r.methods)
	assert.Empty(t, of(agent.ContextSession), "an older server takes none of the record")
	rules, rest = turnRules(r.said)
	assert.Contains(t, rules, "The task's branch is task/1-fix")
	assert.Equal(t, "What happened in the task since your last turn, oldest first.\n\n<conversation>\n[checkpoint: abc on task/1-fix]\n</conversation>\n\nNow add a test", rest)
	assert.Contains(t, r.log, "session=continued")
	assert.Regexp(t, `the kept session continues"[^\n]* gone=rules\.title\n`, r.log)

	records, note = true, "Prefers long PRs."
	fake.Turn = func(turn *acptest.Turn, text string) {
		turn.SessionInfo(compaction(map[string]any{"status": "started", "reason": "auto"}))
		turn.SessionInfo(compaction(map[string]any{"status": "failed", "reason": "auto"}))
		turn.SessionInfo(compaction("compacted"))
		turn.SessionInfo(map[string]any{"other/compaction": map[string]any{"status": "completed"}})
		plain(turn, text)
	}
	r = run(true, "And the docs")
	assert.Equal(t, []string{"session/resume"}, r.methods)
	recorded()
	assert.Empty(t, of(agent.ContextCompaction), "only a compaction it says it finished, under its own key")
	tasks := of(agent.ContextTasksSnapshot)
	require.Len(t, tasks, 1)
	assert.Equal(t, agent.ContextKept, tasks[0].Reason, "the session has the task list, which the turn didn't give again")
	_, rest = turnRules(r.said)
	assert.True(t, strings.HasPrefix(rest, "Your memory of the person"), rest)
	assert.Regexp(t, `the kept session continues"[^\n]* changed=block\.memory\n`, r.log)

	fake.Turn = func(turn *acptest.Turn, text string) {
		turn.Usage(150_000, 200_000)
		turn.SessionInfo(compaction(map[string]any{"status": "completed", "reason": "auto", "messageId": "msg-1"}))
		plain(turn, text)
	}
	r = run(true, "Read the logs")
	assert.Equal(t, []string{"session/resume"}, r.methods)
	assert.Regexp(t, `the engine compacted the session"[^\n]* trigger=auto before=150000\n`, r.log)
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextCompaction, Trigger: "auto", BeforeTokens: 150_000}}, of(agent.ContextCompaction))
	fake.Turn = plain
	r = run(true, "Next")
	assert.Equal(t, []string{"session/new"}, r.methods, "the summary dropped the first prompt's instructions")
	assert.Contains(t, r.said, "The task's conversation so far")
	assert.Contains(t, r.log, `session="new, not continued" why=compacted`+"\n")
	recorded("compacted")

	edit(func(st map[string]any) {
		assert.EqualValues(t, 1080, st["context"], "the latest usage_update's")
		delete(st, "at")
	})
	r = run(true, "Look again")
	assert.Equal(t, []string{"session/new"}, r.methods, "a session of unknown age starts new")
	recorded("state")
	edit(func(st map[string]any) { st["at"], st["context"] = time.Now().Add(-6*time.Minute), 46_000 })
	r = run(true, "After lunch")
	assert.Equal(t, []string{"session/new"}, r.methods, "a big session whose cache ran out starts new")
	assert.Contains(t, r.log, `session="new, not continued" why=pause`+"\n")
	recorded("pause")
	edit(func(st map[string]any) { st["at"], st["context"] = time.Now().Add(-6*time.Minute), 44_000 })
	r = run(true, "Small one")
	assert.Equal(t, []string{"session/resume"}, r.methods, "a small one continues")

	engine.Spec.ACP.CompactionDrop = true
	fake.Turn = func(turn *acptest.Turn, text string) {
		plain(turn, text)
		turn.Usage(100_000, 200_000)
	}
	r = run(true, "Read it all")
	assert.Equal(t, []string{"session/resume"}, r.methods)
	assert.Empty(t, of(agent.ContextCompaction))
	fake.Turn, fake.ResumeUsage = plain, 150
	r = run(true, "Then this")
	fake.ResumeUsage = 0
	assert.Equal(t, []string{"session/resume"}, r.methods)
	assert.Equal(t, []agent.ContextItem{{Kind: agent.ContextCompaction, BeforeTokens: 100_000, AfterTokens: 1080}}, of(agent.ContextCompaction), "the kept session's context, which its agent shortened without saying so, not one it gave before the prompt")
	assert.Regexp(t, `the engine compacted the session"[^\n]* before=100000\n`, r.log)
	r = run(true, "And this")
	assert.Equal(t, []string{"session/new"}, r.methods)
	recorded("compacted")

	mode = agent.PhasePlan
	r = run(true, "Plan the next part")
	assert.Equal(t, []string{"session/new"}, r.methods, "a session keeps the agent it started as, which an ACP engine may pick by the mode")
	assert.Contains(t, r.log, `session="new, not continued" why=rules.mode`+"\n")
	recorded("rules")
	r = run(true, "Plan more")
	assert.Equal(t, []string{"session/resume"}, r.methods)
	recorded()
	mode = agent.PhaseBuild
	r = run(true, "Build it")
	assert.Equal(t, []string{"session/new"}, r.methods)
	recorded("rules")

	instructions = "Answer in haiku."
	r = run(true, "Check it")
	assert.Equal(t, []string{"session/new"}, r.methods, "the session keeps its first prompt's instructions")
	session, _, _ = strings.Cut(r.said, "</anorak_instructions>")
	assert.True(t, strings.HasSuffix(session, "Answer in haiku.\n"), session)
	assert.Contains(t, r.log, `session="new, not continued" why=rules.instructions`)
	recorded("instructions")

	edit(func(st map[string]any) { delete(st, "ended") })
	r = run(true, "Once more")
	assert.Equal(t, []string{"session/new"}, r.methods, "a state the turn's end didn't save isn't continued")
	recorded("state")

	fake.Gone = "session not found: sess-1"
	r = run(true, "And again")
	assert.Equal(t, []string{"session/resume", "session/new"}, r.methods)
	assert.Contains(t, r.said, "The task's conversation so far")
	assert.Contains(t, r.log, `session="new after a failed continue"`)
	recorded("gone")
	fake.Gone = "Internal error"
	r = run(true, "Read it")
	assert.Equal(t, []string{"session/resume", "session/new"}, r.methods)
	recorded("continue_failed")
	fake.Gone = ""

	fake.Version = "1.1.0"
	r = run(true, "Upgraded")
	assert.Equal(t, []string{"session/new"}, r.methods, "the agent's version since the host's check was never checked to continue")
	recorded("continue_failed")
	var st map[string]any
	require.NoError(t, json.Unmarshal(sb.session.State, &st))
	assert.Nil(t, st["ended"], "nor does its session keep its end")
	r = run(true, "Still upgraded")
	assert.Equal(t, []string{"session/new"}, r.methods)
	assert.Empty(t, of(agent.ContextSession), "an engine that doesn't continue sends no record")
	assert.Nil(t, sb.session)
	fake.Version = ""

	r = run(false, "Last")
	assert.Equal(t, []string{"session/new"}, r.methods)
	assert.NotContains(t, r.said, "<turn_rules>", "without the switch the rules are all the first prompt's, as before")
	assert.Nil(t, sb.session, "a turn on a host without the switch keeps no session")
	assert.Empty(t, of(agent.ContextSession), "nor says how its session started")

	listed, list := spec, *spec.ACP
	listed.FromList, listed.ACP = true, &list
	engine = engineFor(listed)
	for _, text := range []string{"From the list", "Again from the list"} {
		r = run(true, text)
		assert.Equal(t, []string{"session/new"}, r.methods, "an agent from the ACP list never continues")
		assert.NotContains(t, r.said, "<turn_rules>")
		assert.Empty(t, of(agent.ContextSession))
		assert.Nil(t, sb.session)
	}
}

// TestACPTools: Anorak's tools reach the agent through the tools bridge, an MCP server passed on session/new. The
// bridge shows each call under the tool's own name and drops the agent's report of it; a report no bridge call matches
// shows as the agent named it. A tool that asks asks the driver about every call and runs only what they allowed.
// Review turns run in the planning mode with submit_review, and node turns with the node's tools alone, on a checked
// version with its node arguments; without the bridge both are refused.
func TestACPTools(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, 50*time.Millisecond, 50*time.Millisecond, time.Second))
	failed := func(f *fakeServer) []agent.TurnFailed { return sent[agent.TurnFailed](f, agent.KindTurnFailed) }
	remove := map[string]any{"pipeline_id": 3, "trigger_id": "push"}

	for _, decision := range []agent.ApprovalDecision{agent.AllowOnce, agent.Deny} {
		t.Run("Build"+string(decision), func(t *testing.T) {
			f := newFakeServer(t)
			f.lease.Mode, f.lease.PipelineTools, f.lease.ToolCards, f.lease.Decisions = agent.PhaseBuild, true, true, agent.ApprovalOptions()
			f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "CI", Text: "Drop the push trigger", AllowAll: true})}
			answerApprovals(f, func(string) agent.ApprovalDecision { return decision })
			var listed, changed, again string
			var listedErr, changedErr bool
			var both [2]bool
			fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
				turn.ToolCall("c1", "other", "anorak_list_tasks", map[string]any{})
				listed, listedErr = turn.CallTool("list_tasks", map[string]any{})
				turn.ToolResult("c1", acp.ToolCompleted, listed)
				var wg sync.WaitGroup // the same call twice at once
				for i := range both {
					wg.Go(func() { _, both[i] = turn.CallTool("list_tasks", map[string]any{}) })
				}
				wg.Wait()
				turn.ToolCall("c2", "other", "anorak-remove_pipeline_trigger", remove)
				changed, changedErr = turn.CallTool("remove_pipeline_trigger", remove)
				turn.ToolResult("c2", acp.ToolCompleted, changed)
				again, _ = turn.CallTool("remove_pipeline_trigger", remove)
				turn.ToolCall("own-1", "other", "anorak_list_tasks", map[string]any{"all": true}) // the agent's own, named like one
				turn.ToolResult("own-1", acp.ToolCompleted, "mine")
			}}
			opts := make(chan runner.StartOptions, 4)
			runACP(t, f, nil, fakeACPSpec(), fake, func(sb *fakeSandbox) { sb.startOpts = opts })
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
			assert.Contains(t, (<-opts).Tools, "remove_pipeline_trigger", "the bridge's tools, which the program's rules may name")

			var servers []acp.MCPServer
			require.NoError(t, json.Unmarshal(fake.Sessions()[0]["mcpServers"], &servers))
			require.Len(t, servers, 1)
			assert.Equal(t, runner.BridgeServerName, servers[0].Name)
			assert.Equal(t, "anorak-stub", servers[0].Command)
			require.Len(t, servers[0].Env, 1)
			assert.Equal(t, runner.BridgeTokenEnv, servers[0].Env[0].Name)

			assert.False(t, listedErr, listed)
			assert.Contains(t, listed, "Reference only")
			assert.Equal(t, [2]bool{false, false}, both, "both identical calls answered")
			allowed := decision == agent.AllowOnce
			assert.Equal(t, !allowed, changedErr, changed)
			assert.Equal(t, int32(util.Iif(allowed, 2, 0)), f.removals.Load(), again)

			calls := sent[agent.ToolCall](f, agent.KindToolCall)
			var tools []string
			for _, c := range calls {
				tools = append(tools, c.Tool)
			}
			assert.Equal(t, []string{"list_tasks", "list_tasks", "list_tasks", "remove_pipeline_trigger", "remove_pipeline_trigger", "anorak_list_tasks"}, tools,
				"the bridge's calls under the tools' names, the agent's reports of them dropped, and its own call as it named it")
			approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
			require.Len(t, approvals, 2, "every call asks")
			assert.Equal(t, calls[3].CallID, approvals[0].CallID, "the card names the bridge's call")
			assert.Equal(t, "remove_pipeline_trigger", approvals[0].Tool)
			assert.Equal(t, []string{"pin", "seal"}, []string{approvals[0].Pin, approvals[0].Seal}, "the server's card, sealed")
			assert.Equal(t, []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, approvals[0].Options)
			results := sent[agent.ToolResult](f, agent.KindToolResult)
			require.Len(t, results, 6)
			assert.Equal(t, util.Iif(allowed, agent.ToolOK, agent.ToolDenied), results[3].Status)
		})
	}

	t.Run("BridgeAsks", func(t *testing.T) { // an engine asking before each call of Anorak's tools reports it as a command
		f := newFakeServer(t)
		f.lease.Mode, f.lease.Decisions, f.lease.AskPermission = agent.PhaseBuild, agent.ApprovalOptions(), true
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Hi", Text: "hello"})}
		headline := func(text string) (map[string]any, map[string]any) {
			args := map[string]any{"headline": text}
			return map[string]any{"ServerName": runner.BridgeServerName, "ToolName": "set_headline", "Arguments": args}, args
		}
		var asked [3]string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			report, args := headline("Said hello")
			turn.ToolCall("h1", "execute", "MCP Tool set_headline", report)
			asked[0] = turn.Ask("h1", "execute", "MCP Tool set_headline", report)
			out, _ := turn.CallTool("set_headline", args)
			turn.ToolResult("h1", acp.ToolCompleted, out)
			report, args = headline("Said hello again")
			asked[1] = turn.Ask("h2", "execute", "MCP Tool set_headline", report) // reported first by its ask
			out, _ = turn.CallTool("set_headline", args)
			turn.ToolResult("h2", acp.ToolCompleted, out)
			ask := map[string]any{"method": "DELETE", "path": "/api/v1/repos/o/r?token=hunter2", "reason": "Clean up"}
			report = map[string]any{"ServerName": runner.BridgeServerName, "ToolName": agent.ToolAskPermission, "Arguments": ask}
			asked[2] = turn.Ask("h3", "execute", "MCP Tool ask_permission", report)
			turn.ToolResult("h3", acp.ToolFailed, "gave up") // never reached the bridge
			turn.Message("Hello.")
		}}
		spec := fakeACPSpec()
		spec.ACP.BridgeAsks = true
		runACP(t, f, nil, spec, fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Equal(t, [3]string{acp.OptionAllowOnce, acp.OptionAllowOnce, acp.OptionAllowOnce}, asked)
		calls := sent[agent.ToolCall](f, agent.KindToolCall)
		var tools []string
		for _, c := range calls {
			tools = append(tools, c.Tool)
		}
		assert.Equal(t, []string{"set_headline", "set_headline", agent.ToolAskPermission}, tools, "each once, under the tool's name, not as a command")
		assert.Contains(t, string(calls[2].Input), "Clean up", "the one that never reached the bridge, by its arguments")
		assert.NotContains(t, string(calls[2].Input), "hunter2", "masked as the tool masks its input")
		results := sent[agent.ToolResult](f, agent.KindToolResult)
		require.Len(t, results, 3)
		assert.Equal(t, agent.ToolResult{CallID: calls[2].CallID, Status: agent.ToolError, Output: "gave up"}, results[2])
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
	})

	for _, withdraws := range []bool{true, false} {
		t.Run(fmt.Sprintf("CancelledWhileAsking/withdraws=%v", withdraws), func(t *testing.T) {
			// the agent gives a call up while its card waits: the card goes, the next call is asked about, and the turn ends
			f := newFakeServer(t)
			f.lease.Mode, f.lease.PipelineTools, f.lease.ToolCards, f.lease.Decisions, f.lease.WithdrawApprovals = agent.PhaseBuild, true, true, agent.ApprovalOptions(), withdraws
			f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "CI", Text: "Drop the push trigger"})}
			f.renew = func(agent.RenewRequest) (int, any) { // answers every card but the first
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
			var cancelErr error
			var changed string
			var changedErr bool
			fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
				cancelErr = turn.CancelToolCall("remove_pipeline_trigger", remove, func() {
					assert.Eventually(t, func() bool { return slices.Contains(f.kinds(), agent.KindApprovalRequested) }, 5*time.Second, 10*time.Millisecond)
				})
				changed, changedErr = turn.CallTool("remove_pipeline_trigger", remove)
			}}
			runACP(t, f, nil, fakeACPSpec(), fake)
			require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f), "no card left unanswered")
			require.NoError(t, cancelErr)
			assert.False(t, changedErr, changed)
			assert.Equal(t, int32(1), f.removals.Load(), "the call given up never ran")
			assert.Len(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested), 2, "the slot was free for the next card")
			results := sent[agent.ToolResult](f, agent.KindToolResult)
			require.Len(t, results, 2)
			assert.Equal(t, agent.ToolResult{CallID: results[0].CallID, Status: agent.ToolDenied, Output: "The agent gave the call up."}, results[0])
			voided := sent[agent.ApprovalVoided](f, agent.KindApprovalVoided)
			if !withdraws {
				assert.Empty(t, voided, "an older server refuses it")
				return
			}
			approvals := sent[agent.ApprovalRequested](f, agent.KindApprovalRequested)
			assert.Equal(t, []agent.ApprovalVoided{{RequestID: approvals[0].RequestID, Reason: agent.VoidGivenUp}}, voided, "the card comes off the person's screen")
			var cards []int
			kinds := f.kinds()
			for i, k := range kinds {
				if k == agent.KindApprovalRequested {
					cards = append(cards, i)
				}
			}
			at := slices.Index(kinds, agent.KindApprovalVoided)
			assert.True(t, cards[0] < at && at < cards[1], "withdrawn before the next card")
		})
	}

	t.Run("PlanListsNoChanges", func(t *testing.T) {
		f := newFakeServer(t)
		f.lease.Mode, f.lease.PipelineTools, f.lease.ToolCards = agent.PhasePlan, true, true
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "CI", Text: "Drop the push trigger"})}
		var tools []string
		var changed string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			tools, _ = turn.ListTools()
			changed, _ = turn.CallTool("remove_pipeline_trigger", remove)
			turn.Message("1. Drop it.")
		}}
		runACP(t, f, nil, fakeACPSpec(), fake)
		require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
		assert.Contains(t, tools, "list_pipelines")
		assert.NotContains(t, tools, "remove_pipeline_trigger")
		assert.Contains(t, changed, "no such tool")
		assert.Zero(t, f.removals.Load())
		assert.Empty(t, sent[agent.ApprovalRequested](f, agent.KindApprovalRequested))
	})

	review := func(t *testing.T, fake *acptest.Fake) *fakeServer {
		f := newFakeServer(t)
		change := agent.ReviewRange{BaseSHA: "aaa", HeadSHA: "bbb"}
		f.lease.Mode, f.lease.Branch, f.lease.Review = agent.PhaseReview, "task/1-fix", &change
		f.conversation = []agent.Envelope{
			envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Cache", Text: "Add a cache", Mode: agent.PhaseBuild}),
			envelope(agent.KindReviewRequested, agent.ActorSystem, agent.ReviewRequested{Reviewer: agent.Copy{AIModel: agent.AIModel{Engine: fakeACPSpec().Name}}, ReviewRange: change}),
		}
		runACP(t, f, nil, fakeACPSpec(), fake)
		waitEnd(t, f)
		return f
	}

	t.Run("Review", func(t *testing.T) {
		var answer string
		var refused string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			refused = turn.Ask("call-1", "execute", "git push", map[string]any{"command": "git push"})
			answer, _ = turn.CallTool("submit_review", map[string]any{"verdict": "sign_off", "summary": "Fine."})
			turn.Message("Reviewed.")
		}}
		f := review(t, fake)
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1, answer)
		settings := fake.Settings()
		require.Len(t, settings, 1)
		assert.JSONEq(t, `"plan"`, string(settings[0]["value"]), "the planning mode")
		assert.Contains(t, fake.Prompts()[0][0].Text, "This is a review turn")
		assert.Equal(t, acp.OptionRejectOnce, refused, "a review changes nothing")
		assert.Equal(t, []agent.ReviewCompleted{{Verdict: agent.VerdictSignOff, Summary: "Fine."}}, sent[agent.ReviewCompleted](f, agent.KindReviewCompleted))
	})

	noBridge := func(acp.MCPServer) (io.ReadWriteCloser, error) { return nil, errors.New("no bridge") }

	t.Run("ReviewWithoutBridge", func(t *testing.T) {
		f := review(t, &acptest.Fake{Dial: noBridge})
		assert.Equal(t, []agent.TurnFailed{{Reason: "mode_unsupported"}}, failed(f))
	})

	nodeSpec := func() agent.Engine {
		spec := fakeACPSpec()
		spec.NodeTurns, spec.NodeVersions, spec.ACP.NodeArgs = true, []string{"1.0."}, []string{"--tools", "anorak_*"}
		return spec
	}
	node := func(t *testing.T, spec agent.Engine, fake *acptest.Fake) (*fakeServer, chan []string) {
		f := newFakeServer(t)
		f.lease.Mode = agent.PhaseNode
		f.lease.Node = &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}}, MaxTurns: 10, Commit: strings.Repeat("a", 40)}
		f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorSystem, agent.TaskCreated{Title: "Check", Text: "Find the word", Mode: agent.PhaseNode})}
		args := runACP(t, f, nil, spec, fake)
		waitEnd(t, f)
		return f, args
	}

	t.Run("Node", func(t *testing.T) {
		var tools []string
		var refused string
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			tools, _ = turn.ListTools()
			refused = turn.Ask("call-1", "execute", "ls", map[string]any{"command": "ls"})
			turn.CallTool("submit_outputs", map[string]any{"verdict": "ok"})
			turn.Message("Done.")
		}}
		f, args := node(t, nodeSpec(), fake)
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1)
		assert.Equal(t, []string{"acp", "--tools", "anorak_*"}, <-args, "the node's arguments turn the agent's own tools off")
		assert.Contains(t, tools, "submit_outputs")
		for _, name := range []string{"close_task", "set_headline", "list_tasks", "list_pipelines"} {
			assert.NotContains(t, tools, name, "the node's tools alone")
		}
		assert.Equal(t, acp.OptionRejectOnce, refused)
		assert.Equal(t, []agent.NodeCompleted{{Outputs: map[string]json.Value{"verdict": json.Value(`"ok"`)}}}, sent[agent.NodeCompleted](f, agent.KindNodeCompleted))
	})

	t.Run("NodeWithEnv", func(t *testing.T) { // the engine's environment turns its tools off, as OpenCode's does
		spec := fakeACPSpec()
		spec.NodeTurns, spec.NodeVersions, spec.ACP.Env = true, []string{"1.0."}, func(string, bool) []string { return nil }
		fake := &acptest.Fake{Turn: func(turn *acptest.Turn, _ string) {
			turn.CallTool("submit_outputs", map[string]any{"verdict": "ok"})
			turn.Message("Done.")
		}}
		f, args := node(t, spec, fake)
		require.Len(t, sent[agent.TurnCompleted](f, agent.KindTurnCompleted), 1)
		assert.Equal(t, []string{"acp"}, <-args)
	})

	t.Run("NodeFreeModels", func(t *testing.T) { // OpenCode's free models refuse a request without OpenCode's own tools
		f, _ := node(t, nodeSpec(), &acptest.Fake{Turn: freeLimit})
		assert.Equal(t, []agent.TurnFailed{{Reason: agent.FailFreeModelsRefused}}, failed(f), "named, and not retried")
	})

	for name, c := range map[string]struct {
		spec agent.Engine
		fake *acptest.Fake
	}{
		"NodeNotChecked":    {nodeSpec(), &acptest.Fake{Version: "2.0.0"}},
		"NodeWithoutArgs":   {fakeACPSpec(), &acptest.Fake{}},
		"NodeWithoutBridge": {nodeSpec(), &acptest.Fake{Dial: noBridge}},
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := node(t, c.spec, c.fake)
			assert.Equal(t, []agent.TurnFailed{{Reason: "node_unsupported"}}, failed(f))
			assert.Empty(t, c.fake.Prompts())
		})
	}
}

// TestACPConnections: the host asks an ACP engine's program its version and each person's sign-in, with the commands
// the engine list gives it, and says when the program can't start, until a check finds it again.
func TestACPConnections(t *testing.T) {
	t.Cleanup(runner.SetTimings(time.Minute, time.Minute, time.Minute, time.Second))
	t.Cleanup(runner.SetHeartbeat(20 * time.Millisecond))
	t.Cleanup(runner.SetConnectionCheck(20 * time.Millisecond))
	f := newFakeServer(t)
	f.polled = true
	beats := make(chan agent.HeartbeatRequest, 64)
	f.heartbeat = func(req agent.HeartbeatRequest) (int, any) {
		select {
		case beats <- req:
		default:
		}
		return 200, agent.RunnerConfig{ID: 1, Protocol: 1}
	}
	spec := fakeACPSpec()
	spec.ACP.VersionArgs, spec.ACP.MinVersion = []string{"--version"}, "1.0.0"
	spec.ACP.Status = agent.SignInStatus{Args: []string{"auth", "status"}, Rules: []agent.SignInRule{
		{Match: `^signed out`}, {Match: `^signed in`, Login: agent.LoginSubscription},
	}}
	var missing atomic.Bool
	fake := &acptest.Fake{NoVersion: true, Efforts: []string{"low", "high"}}
	sb := &fakeSandbox{start: func([]string) (*runner.Process, error) {
		stdin, stdout, wait := fake.Pipe()
		return runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) }), nil
	}, engineOut: func(person int64, args []string) ([]byte, error) {
		switch {
		case missing.Load():
			return nil, fmt.Errorf("sandbox engine: %w", runner.ErrProgramMissing)
		case slices.Equal(args, []string{"--version"}):
			return []byte("fake 1.0.4\n"), nil
		case person == 2:
			return []byte("signed in\n"), nil
		}
		return []byte("signed out\n"), nil
	}}
	engine := &acp.Engine{Spec: spec, Logins: []agent.Login{agent.LoginSubscription}}
	cfg := &runner.Config{URL: f.srv.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runner.New(cfg, []runner.Engine{engine}, io.Discard).WithSandbox(sb).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})
	until := func(ok func(agent.HeartbeatRequest) bool) agent.HeartbeatRequest {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case req := <-beats:
				if ok(req) {
					return req
				}
			case <-deadline:
				t.Fatal("no such heartbeat")
			}
		}
	}
	first := until(func(req agent.HeartbeatRequest) bool { return len(req.Connections) == 2 })
	assert.Equal(t, []agent.ConnectionReport{{Person: 2, Engine: "fakeacp", Connected: true, Login: agent.LoginSubscription}, {Person: 4, Engine: "fakeacp"}}, first.Connections)
	require.Len(t, first.Capabilities.Engines, 1)
	assert.Equal(t, "1.0.4", first.Capabilities.Engines[0].Version, "known before any turn")
	assert.Empty(t, first.Capabilities.Engines[0].Problem)

	missing.Store(true)
	gone := until(func(req agent.HeartbeatRequest) bool { return req.Capabilities.Engines[0].Problem != "" })
	assert.Equal(t, agent.EngineMissing, gone.Capabilities.Engines[0].Problem)
	missing.Store(false)
	until(func(req agent.HeartbeatRequest) bool { return req.Capabilities.Engines[0].Problem == "" })

	// an agent whose initialize names no version runs as the version the check found: its effort was checked
	f.mu.Lock()
	f.lease.Engine, f.lease.Mode, f.lease.Effort, f.lease.Branch, f.lease.BaseBranch = spec.Name, agent.PhaseBuild, "high", "task/1-fix", "main"
	f.conversation = []agent.Envelope{envelope(agent.KindTaskCreated, agent.ActorUser, agent.TaskCreated{Title: "Fix", Text: "Fix it"})}
	f.polled = false
	f.mu.Unlock()
	require.Equal(t, agent.KindTurnCompleted, waitEnd(t, f))
	assert.JSONEq(t, `"high"`, string(fake.Settings()[0]["value"]))
}

// TestACPListModels: the agent's models from its model option, its default first, each with the efforts it takes on a
// checked version, in a session in the probe's folder that it deletes after; the older models list; and what fails.
func TestACPListModels(t *testing.T) {
	list := func(t *testing.T, fake *acptest.Fake, dir string) ([]agent.ModelInfo, error) {
		models, err := (&acp.Engine{Spec: fakeACPSpec(), ClientVersion: "1.2.3"}).ListModels(t.Context(), func(_ context.Context, a ...string) (*runner.Process, error) {
			assert.Equal(t, []string{"acp"}, a)
			stdin, stdout, wait := fake.Pipe()
			p := runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) })
			p.Dir = dir
			return p, nil
		})
		return models, err
	}
	t.Run("config option", func(t *testing.T) {
		fake := &acptest.Fake{
			Models: []string{"p/a", "p/b", "p/c"}, Model: "p/b", Close: true, Delete: true,
			ModelEfforts: map[string][]string{"p/a": {"low", "high", "default"}, "p/b": {"max"}, "p/c": {"medium"}},
		}
		models, err := list(t, fake, "/sandbox/reviews/x")
		require.NoError(t, err)
		assert.Equal(t, []agent.ModelInfo{
			{ID: "p/b", Name: "p/b", Efforts: []string{"max"}, Default: true}, {ID: "p/a", Name: "p/a", Efforts: []string{"low", "high"}}, {ID: "p/c", Name: "p/c", Efforts: []string{"medium"}},
		}, models)
		assert.JSONEq(t, `"/sandbox/reviews/x"`, string(fake.Sessions()[0]["cwd"]))
		assert.JSONEq(t, `[]`, string(fake.Sessions()[0]["mcpServers"]))
		assert.Len(t, fake.Settings(), 2, "the default's efforts came with the session")
		assert.Equal(t, []string{acp.MethodSessionDelete}, fake.Forgets(), "deleted, which takes what a close leaves")
	})
	t.Run("older models list", func(t *testing.T) {
		fake := &acptest.Fake{Legacy: true, Models: []string{"x", "y"}, Model: "y", Efforts: []string{"low"}, Close: true}
		models, err := list(t, fake, "/sandbox/reviews/x")
		require.NoError(t, err)
		assert.Equal(t, []agent.ModelInfo{{ID: "y", Name: "y", Default: true}, {ID: "x", Name: "x"}}, models)
		assert.Empty(t, fake.Settings())
		assert.Equal(t, []string{acp.MethodSessionClose}, fake.Forgets())
	})
	t.Run("efforts unchecked", func(t *testing.T) {
		fake := &acptest.Fake{Version: "2.0.0", Models: []string{"p/a"}, Efforts: []string{"low"}}
		models, err := list(t, fake, "/sandbox/reviews/x")
		require.NoError(t, err)
		assert.Equal(t, []agent.ModelInfo{{ID: "p/a", Name: "p/a", Default: true}}, models)
		assert.Empty(t, fake.Settings(), "no model switched to")
		assert.Empty(t, fake.Forgets(), "nothing offered")
	})
	t.Run("fails", func(t *testing.T) {
		_, err := list(t, &acptest.Fake{LoginRequired: true}, "/sandbox/reviews/x")
		assert.ErrorContains(t, err, "sign-in")
		fake := &acptest.Fake{}
		_, err = list(t, fake, "")
		assert.Error(t, err, "a session needs the folder")
		assert.Empty(t, fake.Sessions())
	})
}

// TestACPHello: an admin's check hears the agent's version, its terminal sign-in and, when it opens a session unasked,
// its modes; a list agent's connection check opens a session.
func TestACPHello(t *testing.T) {
	start := func(fake *acptest.Fake) runner.ProbeStart {
		return func(_ context.Context, _ ...string) (*runner.Process, error) {
			stdin, stdout, wait := fake.Pipe()
			p := runner.NewProcess(stdin, stdout, wait, func() error { return kill(stdin, stdout) })
			p.Dir = "/sandbox/reviews/x"
			return p, nil
		}
	}
	e := &acp.Engine{Spec: fakeACPSpec(), ClientVersion: "1.2.3"}
	fake := &acptest.Fake{
		Version: "1.62.0", Modes: []string{"auto", "approve"}, Delete: true,
		AuthMethods: []any{map[string]any{"id": "oauth", "name": "Browser"}, map[string]any{"id": "t", "type": "terminal", "args": []string{"configure"}}},
	}
	hello, err := e.Hello(t.Context(), start(fake))
	require.NoError(t, err)
	assert.Equal(t, runner.ACPHello{Version: "1.62.0", SignIn: []string{"configure"}, Modes: []string{"auto", "approve"}}, hello)
	assert.Equal(t, []string{acp.MethodSessionDelete}, fake.Forgets())

	older := &acptest.Fake{LoginRequired: true, AuthMethods: []any{map[string]any{"id": "x", "_meta": map[string]any{"terminal-auth": map[string]any{"args": []string{"login"}}}}}}
	hello, err = e.Hello(t.Context(), start(older))
	require.NoError(t, err, "most agents wait for a sign-in before a session")
	assert.Equal(t, []string{"login"}, hello.SignIn)
	assert.Empty(t, hello.Modes)

	conn, err := e.CheckSession(t.Context(), start(&acptest.Fake{}))
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{Connected: true, Login: agent.LoginSubscription}, conn)
	conn, err = e.CheckSession(t.Context(), start(&acptest.Fake{LoginRequired: true}))
	require.NoError(t, err)
	assert.False(t, conn.Connected)
}
