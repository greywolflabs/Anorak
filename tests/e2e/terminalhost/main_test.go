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
	"net"
	"net/http"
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
	// Pictures gives the host a fake preview browser (pictureHost), so its Preview shows the app as a picture.
	Pictures bool `json:"pictures,omitempty"`
}

// appName is the name this binary runs under as a task's app (serveApp).
const appName = "anorak-e2e-app"

func TestMain(*testing.M) {
	if filepath.Base(os.Args[0]) == appName {
		serveApp()
	}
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
	bin := filepath.Join(c.Root, "bin")
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Mkdir(bin, 0o700); err != nil {
		return err
	}
	if err := os.Symlink(exe, filepath.Join(bin, appName)); err != nil {
		return err
	}
	cfgPath := filepath.Join(c.Root, "sandbox.json")
	b, err = json.Marshal(sandbox.AdminConfig{
		Users: map[string]string{strconv.FormatInt(c.Person, 10): me.Username}, Root: filepath.Join(c.Root, "s"),
		Engines: map[string]string{"sh": "/bin/sh", "claude": claude}, Path: bin + ":" + os.Getenv("PATH"), Tmux: tmux, Previews: true,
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
	var box runner.Sandbox = sb
	if c.Pictures {
		box = newPictureHost(sb)
	}
	return runner.New(cfg, engines, os.Stderr).WithSandbox(box).Run(ctx)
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
		if strings.Contains(lastText(s.Turn.Conversation, agent.KindMessageUser, agent.KindTaskCreated), "suggest") { // replies the reply box offers by number
			call := "call-" + uuid.NewString()
			s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "suggest_replies", Title: "Suggested replies", Input: json.Value(`{"replies":["Use a growing wait","Keep it as it is"]}`)})
			s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolOK})
		}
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
	if strings.Contains(lastText(s.Turn.Conversation, agent.KindTaskCreated), "preview") {
		previewTurn(s)
		return
	}
	if strings.Contains(lastText(s.Turn.Conversation, agent.KindTaskCreated), "in the background") {
		unfollowedTurn(s)
		return
	}
	if strings.Contains(lastText(s.Turn.Conversation, agent.KindTaskCreated), "sub-agent") {
		subAgentTurn(s)
		return
	}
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

// previewTurn starts the task's app with start_app, under its card, on its Settings page.
func previewTurn(s *runnertest.Session) {
	defer s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	i := slices.IndexFunc(s.Turn.Tools, func(t runner.Tool) bool { return t.Name == agent.ToolStartApp })
	if i < 0 {
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "I have no app tools."})
		return
	}
	tool, in, call := &s.Turn.Tools[i], json.Value(`{"command":["`+appName+`"],"path":"/settings","wait":30}`), "call-"+uuid.NewString()
	ctx := context.Background()
	allowed, err := tool.Ask(ctx, call, in, func(card runner.Asked) (string, bool, error) {
		request := uuid.Must(uuid.NewV7()).String()
		s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
			RequestID: request, CallID: call, Tool: tool.Name, Summary: card.Summary, Options: agent.ToolOptions(tool.Name), Pin: card.Pin, Seal: card.Seal,
		})
		answer, ok := s.WaitAnswer()
		return request, ok && answer.Decision != agent.Deny, nil
	})
	if err != nil || !allowed {
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "I didn't start the app."})
		return
	}
	if _, err := tool.Call(ctx, in); err != nil {
		s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "The app didn't start: " + err.Error()})
		return
	}
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "I started the app. It's open on the Settings page."})
}

// serveApp is the task's app: a small site on a loopback port, with links and a button that changes the address itself.
func serveApp() {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(3)
	}
	_, _ = fmt.Fprintln(os.Stdout, "ready on", l.Addr())
	page := func(w http.ResponseWriter, r *http.Request) {
		title := "Home"
		if r.URL.Path == "/settings" {
			title = "Settings"
		}
		if r.URL.Path == "/crash" {
			_, _ = fmt.Fprint(os.Stderr, "\x1b[31mError: Cannot find module './theme'\x1b[0m\n    at src/pages/Settings.tsx:3:1\n")
			os.Exit(1)
		}
		switch r.URL.Path {
		case "/strict": // its own rules let no picture of it be drawn
			w.Header().Set("Content-Security-Policy", "default-src 'self'")
			title = "Strict"
		case "/notes.txt": // no page, so no helper either
			_, _ = fmt.Fprint(w, "Plain notes\n")
			return
		}
		_, _ = fmt.Fprintf(w, `<!doctype html><title>%s</title><h1>%s</h1><label><input type=checkbox> Dark mode</label>
<p><a href="/settings?tab=look">Look</a> <a href="/strict">Strict</a> <a href="/notes.txt">Notes</a>
<button onclick="history.pushState(null, '', '/themes#dark'); document.title = 'Themes'">Themes</button></p>`, title, title)
	}
	_ = http.Serve(l, http.HandlerFunc(page)) //nolint:gosec // the test's app, on loopback
	os.Exit(0)
}

// unfollowedTurn plays a Claude Code turn whose sub-agent runs in the background on an engine that gives no way to
// follow it: the launch's result is all the host sends.
func unfollowedTurn(s *runnertest.Session) {
	call := "agent-" + uuid.Must(uuid.NewV7()).String()
	s.Event(agent.KindToolCall, agent.ToolCall{
		CallID: call, Tool: "Agent", Title: "Agent · Watch the build", Input: json.Value(`{"description":"Watch the build","prompt":"Watch the build"}`),
		SubAgent: &agent.SubAgentCall{Name: "Watch the build", Type: "general-purpose", Background: true},
	})
	s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolOK, Output: "Async agent launched successfully.", SubAgent: &agent.SubAgentResult{LaunchedOnly: true}})
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "Started a watcher."})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
}

// subAgentTurn plays a Claude Code turn whose sub-agent reads files and starts one of its own, whose command waits on
// the driver's answer, so both run until it comes
func subAgentTurn(s *runnertest.Session) {
	id := uuid.Must(uuid.NewV7()).String()
	outer, read, inner, run := "agent-"+id, "read-"+id, "inner-"+id, "bash-"+id
	start := func(call, parent, name, kind string) {
		s.Event(agent.KindToolCall, agent.ToolCall{
			CallID: call, Tool: "Agent", Title: "Agent · " + name, Parent: parent, Input: json.Value(fmt.Sprintf(`{"description":%q,"prompt":%q}`, name, name)),
			SubAgent: &agent.SubAgentCall{Name: name, Type: kind, Model: "claude-haiku-4-5"},
		})
	}
	start(outer, "", "Map the code", "Explore")
	for i := range 5 { // as many as the chat shows, so the sub-agent it starts is behind "1 more step"
		call := fmt.Sprintf("%s-%d", read, i)
		s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "Read", Title: "README.md", Parent: outer, Input: json.Value(`{"file_path":"README.md"}`)})
		s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolOK, Output: "# repo"})
	}
	start(inner, outer, "Check the tests", "general-purpose")
	s.Event(agent.KindToolCall, agent.ToolCall{CallID: run, Tool: "bash", Title: "Ran pnpm test", Parent: inner, Input: json.Value(`{"command":"pnpm test"}`)})
	s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
		RequestID: id, CallID: run, Parent: inner, Tool: "bash", Summary: "pnpm test", Options: agent.Offered(s.Turn.Lease.Decisions),
	})
	answer, ok := s.WaitAnswer()
	if !ok {
		return
	}
	stepStatus, innerStatus := agent.ToolOK, agent.ToolOK
	if answer.Decision == agent.Deny {
		stepStatus, innerStatus = agent.ToolDenied, agent.ToolError
	}
	s.Event(agent.KindToolResult, agent.ToolResult{CallID: run, Status: stepStatus, Output: "42 passed"})
	s.Event(agent.KindToolResult, agent.ToolResult{CallID: inner, Status: innerStatus, Output: "The tests pass.", SubAgent: &agent.SubAgentResult{Steps: 1, DurationMS: 2000}})
	s.Event(agent.KindToolResult, agent.ToolResult{CallID: outer, Status: agent.ToolOK, Output: "It is a small repo.", SubAgent: &agent.SubAgentResult{Model: "claude-haiku-4-5", Steps: 7, DurationMS: 5000, Tokens: 1200}})
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "Mapped the code."})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
}
