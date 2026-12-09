// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_terminal_test && linux

// Package terminalhost is the agent host that the terminal page's end-to-end test (tests/e2e/agents-terminal.test.ts)
// attaches to: the real runner and sandbox, as the current account, with tmux, the runnertest engine and a fake claude
// to sign in to from Settings → Agents. Built with `make anorak-e2e-host`, the binary runs as the host, or as the
// sandbox's launcher when the sandbox starts it so.
package terminalhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/anorak/runner/sandbox"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// hostConfig is what the test gives the host, in a file only it reads, named by ANORAK_E2E_HOST_CONFIG: the server,
// a registration token, the person the host maps to the current account, a short private folder for the sandbox,
// whose tmux socket path must fit a Unix socket's, and "homepage" as script for the homepage's recording.
type hostConfig struct {
	URL    string `json:"url"`
	Token  string `json:"token"`
	Person int64  `json:"person"`
	Root   string `json:"root"`
	Script string `json:"script,omitempty"`
}

func TestMain(*testing.M) {
	sandbox.RunE2ELauncher()
	if err := runHost(); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "e2e host:", err)
		os.Exit(1)
	}
}

// runHost registers the host, says its ID on stdout as `host <id>`, and runs it until it is interrupted or terminated.
func runHost() error {
	path := os.Getenv("ANORAK_E2E_HOST_CONFIG")
	if path == "" {
		return errors.New("ANORAK_E2E_HOST_CONFIG names no config")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var c hostConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return err
	}
	me, err := user.Current()
	if err != nil {
		return err
	}
	tmux, err := exec.LookPath("tmux")
	if err != nil {
		return err
	}
	if tmux, err = filepath.Abs(tmux); err != nil {
		return err
	}
	claude := filepath.Join(c.Root, "claude")
	if err := os.WriteFile(claude, []byte(fakeClaude), 0o700); err != nil {
		return err
	}
	cfgPath := filepath.Join(c.Root, "sandbox.json")
	b, err = json.Marshal(sandbox.AdminConfig{
		Users: map[string]string{strconv.FormatInt(c.Person, 10): me.Username}, Root: filepath.Join(c.Root, "s"),
		Engines: map[string]string{"sh": "/bin/sh", "claude": claude}, Path: os.Getenv("PATH"), Tmux: tmux,
	})
	if err != nil {
		return err
	}
	if err := os.WriteFile(cfgPath, b, 0o600); err != nil {
		return err
	}
	sb, restore, err := sandbox.NewCurrentUserForE2E(cfgPath)
	defer restore()
	if err != nil {
		return err
	}
	spool := filepath.Join(c.Root, "spool")
	if err := os.Mkdir(spool, 0o700); err != nil {
		return err
	}
	sb.KeepRecordsIn(filepath.Join(spool, "workspace-records"))
	sb.KeepSavesIn(filepath.Join(spool, "saved-work"), 0, 0)
	people, err := sb.People()
	if err != nil {
		return err
	}
	engine, name := &runnertest.Engine{Name: "claude", Login: agent.LoginSubscription, Script: planningTurn, Efforts: []string{"low", "medium", "high"}}, "e2e"
	if c.Script == "homepage" {
		name = homepageEngine(engine)
	}
	engines := []runner.Engine{signInEngine{engine}}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := runner.RegisterRunner(ctx, c.URL, c.Token, name, 1, engines, people)
	if err != nil {
		return err
	}
	cfg.SpoolDir = spool
	_, _ = fmt.Fprintf(os.Stdout, "host %d\n", cfg.ID)
	return runner.New(cfg, engines, os.Stderr).WithSandbox(sb).Run(ctx)
}

// fakeClaude is the claude the host signs people in with: `auth login` asks for a code on its terminal and keeps the
// sign-in in a file beside it, `auth logout` forgets it, and `auth status` says which.
const fakeClaude = `#!/bin/sh
signed_in="$(dirname "$0")/signed-in"
case "$1 $2" in
"auth login")
	url=https://claude.com/cai/oauth/authorize?e2e=1
	printf 'Opening browser to sign in\r\n\033]8;;%s\033\\%s\033]8;;\033\\\r\nPaste code here if prompted > ' "$url" "$url"
	read -r code
	[ "$code" = e2e-code ] || { printf 'Invalid code\r\n'; exit 1; }
	: > "$signed_in"
	printf 'Login successful.\r\n' ;;
"auth logout") rm -f "$signed_in"; printf 'Successfully logged out.\r\n' ;;
"auth status") if [ -e "$signed_in" ]; then echo signed-in; else echo signed-out; fi ;;
esac
`

// signInEngine is the runnertest engine, signed in to as the fake claude says.
type signInEngine struct{ *runnertest.Engine }

func (signInEngine) CheckConnection(ctx context.Context, run runner.EngineRun) (runner.Connection, error) {
	out, err := run(ctx, false, "auth", "status")
	if err != nil || strings.TrimSpace(string(out)) != "signed-in" {
		return runner.Connection{}, err
	}
	return runner.Connection{Connected: true, Login: agent.LoginSubscription, Account: "max"}, nil
}

// planningTurn is how the engine answers a turn, as an engine planning a task does: text as it streams, the message it
// becomes, and a plan the turn ends with, or only an answer to a question. A building turn runs a command once the
// driver allows it.
func planningTurn(s *runnertest.Session) {
	if s.Turn.Lease.Mode == agent.PhaseBuild {
		buildingTurn(s)
		return
	}
	if asked(s.Turn.Conversation) {
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "In local storage, under the theme key."})
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
		return
	}
	if s.Turn.Lease.ContextItems {
		s.Event(agent.KindContextLoaded, agent.ContextLoaded{Items: []agent.ContextItem{
			{Kind: "instructions", Path: "AGENTS.md", Scope: agent.ContextScopeRepo, Reason: "session_start", Order: 1, Confirmed: true},
			{Kind: "instructions", Path: "~/.claude/CLAUDE.md", Scope: agent.ContextScopeUser, Reason: "session_start", Order: 2, Confirmed: true},
			{Kind: "skill", Name: "release-notes", Scope: agent.ContextScopeUser},
			{Kind: "mcp", Name: "github", Scope: agent.ContextScopeUser, Status: "connected", Confirmed: true},
		}})
	}
	revision := uuid.Must(uuid.NewV7()).String()
	s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: true, Text: "Reading the repo"})
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "Here's a **plan** for it."})
	s.Event(agent.KindPlanRevised, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "1. Add a toggle\n2. Remember the choice"})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: revision})
}

// asked reports whether the turn's instruction is a question
func asked(conv []agent.Envelope) bool {
	return strings.HasSuffix(strings.TrimSpace(lastText(conv, agent.KindMessageUser, agent.KindTaskCreated)), "?")
}

// lastText is the text of the conversation's last event of one of kinds
func lastText(conv []agent.Envelope, kinds ...agent.Kind) string {
	for _, e := range slices.Backward(conv) {
		if slices.Contains(kinds, e.Kind) {
			var d struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(e.Data, &d)
			return d.Text
		}
	}
	return ""
}

func buildingTurn(s *runnertest.Session) {
	if strings.Contains(lastText(s.Turn.Conversation, agent.KindTaskCreated), "font size") { // so a message or Stop lands mid-turn
		text := "Switching the font sizes"
		if lastText(s.Turn.Conversation, agent.KindMessageUser) != "" {
			text = "Switching to rem units" // a turn of its own, told apart from the first
		}
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: text}) // kept, unlike a delta the page may open after
		<-s.Stopped()
		return
	}
	request := uuid.Must(uuid.NewV7()).String()
	call := "call-" + request
	s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "bash", Title: "Ran pnpm test", Input: json.Value(`{"command":"pnpm test"}`)})
	s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
		RequestID: request, CallID: call, Tool: "bash", Summary: "pnpm test",
		Options: agent.Offered(s.Turn.Lease.Decisions),
	})
	answer, ok := s.WaitAnswer()
	if !ok {
		return
	}
	if answer.Decision == agent.Deny {
		s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolDenied})
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "Left the tests alone, as asked."})
	} else {
		s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolOK, Output: "42 passed"})
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "The toggle is in, and the tests pass."})
	}
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{Claims: &agent.RunnerClaims{ModelReported: "claude-sonnet-5-5", ContextWindow: &agent.ContextWindow{UsedTokens: 122_000, WindowTokens: 200_000}}})
}
