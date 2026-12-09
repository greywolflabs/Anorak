// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_terminal_test && linux

package terminalhost

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/runnertest"
	"gitea.dev/modules/json"

	"github.com/google/uuid"
)

// homepageEngine makes e the engine of the homepage's recording (tools/homepage): Claude with its models, on a host
// named as the docs name the built-in one, whose turns tell the story the recording shows. It returns the host's name.
func homepageEngine(e *runnertest.Engine) string {
	e.Script, e.Version = homepageTurn, "2.1.323"
	e.Models = []agent.ModelInfo{
		{ID: "claude-opus-5-5", Name: "Opus 5.5", Efforts: e.Efforts, Default: true},
		{ID: "claude-sonnet-5-5", Name: "Sonnet 5.5", Efforts: e.Efforts},
	}
	return "Built-in"
}

func homepageTurn(s *runnertest.Session) {
	lease := s.Turn.Lease
	switch {
	case s.Turn.MemoryReview: // nothing to remember from a recording
		s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
	case lease.Node != nil:
		nodeTurn(s)
	case lease.Mode == agent.PhaseReview:
		reviewTurn(s)
	case lease.Mode != agent.PhaseBuild:
		planTurn(s)
	case lease.Fix != nil:
		changeTurn(s, fixChange)
	case strings.Contains(lastText(s.Turn.Conversation, agent.KindTaskCreated), "old copy of the site"):
		deleteTurn(s)
	default:
		changeTurn(s, toggleChange)
	}
}

// wait paces the turn as a model's would read, and reports false once the runner stopped it
func wait(s *runnertest.Session, d time.Duration) bool {
	select {
	case <-time.After(d):
		return true
	case <-s.Stopped():
		return false
	}
}

// stream shows text arriving in pieces, as a model's reply does before it becomes a message
func stream(s *runnertest.Session, pieces ...string) bool {
	for i, p := range pieces {
		if !s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, Start: i == 0, Text: p}) || !wait(s, 220*time.Millisecond) {
			return false
		}
	}
	return s.Delta(runner.Delta{Kind: agent.KindDeltaMessage, End: true})
}

func planTurn(s *runnertest.Session) {
	if !stream(s, "Reading ", "the settings page ", "and how it renders.") {
		return
	}
	revision := uuid.Must(uuid.NewV7()).String()
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "The settings page is built in `src/settings.ts`. Here's a plan:"})
	s.Event(agent.KindPlanRevised, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "1. Add `src/theme.ts`, which applies the theme and keeps the choice in local storage\n" +
		"2. Add a Theme button to the settings page that switches between light and dark\n" +
		"3. Test that the choice is remembered"})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{PlanRevision: revision})
}

// change is what a Work turn writes, commits and says
type change struct {
	files   map[string]string
	commit  string
	tests   string
	message string
}

var toggleChange = change{
	files: map[string]string{
		"src/theme.ts": `const key = 'theme';

export function savedTheme(): string {
  return localStorage.getItem(key) ?? 'light';
}

export function applyTheme(theme: string) {
  document.documentElement.dataset.theme = theme;
  localStorage.setItem(key, theme);
}
`,
		"src/theme.test.ts": `import {expect, test} from 'vitest';
import {applyTheme, savedTheme} from './theme.ts';

test('the choice is remembered', () => {
  applyTheme('dark');
  expect(savedTheme()).toBe('dark');
});
`,
		"src/settings.ts": `import {renderPage} from './page.ts';
import {applyTheme, savedTheme} from './theme.ts';

export function settingsPage(root: HTMLElement) {
  renderPage(root, 'Settings', [
    {label: 'Display name', input: 'text', name: 'name'},
    {label: 'Email notifications', input: 'checkbox', name: 'email'},
  ]);
  const toggle = document.createElement('button');
  toggle.innerHTML = ` + "`Theme: <b>${savedTheme()}</b>`" + `;
  toggle.addEventListener('click', () => {
    applyTheme(savedTheme() === 'dark' ? 'light' : 'dark');
    toggle.innerHTML = ` + "`Theme: <b>${savedTheme()}</b>`" + `;
  });
  root.append(toggle);
}
`,
	},
	commit:  "feat: dark mode toggle on the settings page",
	tests:   "✓ src/theme.test.ts (1)\n✓ src/settings.test.ts (3)\n\nTests  4 passed (4)",
	message: "Added a Theme button to the settings page. It switches between light and dark, and the choice is kept for the next visit. The tests pass.",
}

var fixChange = change{
	files: map[string]string{
		"src/theme.ts": `const key = 'theme';

export function savedTheme(): 'light' | 'dark' {
  return localStorage.getItem(key) === 'dark' ? 'dark' : 'light';
}

export function applyTheme(theme: 'light' | 'dark') {
  document.documentElement.dataset.theme = theme;
  localStorage.setItem(key, theme);
}
`,
		"src/theme.test.ts": `import {expect, test} from 'vitest';
import {applyTheme, savedTheme} from './theme.ts';

test('the choice is remembered', () => {
  applyTheme('dark');
  expect(savedTheme()).toBe('dark');
});

test('anything else in storage reads as light', () => {
  localStorage.setItem('theme', '<img src=x onerror=alert(1)>');
  expect(savedTheme()).toBe('light');
});
`,
		"src/settings.ts": `import {renderPage} from './page.ts';
import {applyTheme, savedTheme} from './theme.ts';

export function settingsPage(root: HTMLElement) {
  renderPage(root, 'Settings', [
    {label: 'Display name', input: 'text', name: 'name'},
    {label: 'Email notifications', input: 'checkbox', name: 'email'},
  ]);
  const toggle = document.createElement('button');
  toggle.textContent = ` + "`Theme: ${savedTheme()}`" + `;
  toggle.addEventListener('click', () => {
    applyTheme(savedTheme() === 'dark' ? 'light' : 'dark');
    toggle.textContent = ` + "`Theme: ${savedTheme()}`" + `;
  });
  root.append(toggle);
}
`,
	},
	commit:  "fix: read back only light or dark, and set the button's text",
	tests:   "✓ src/theme.test.ts (2)\n✓ src/settings.test.ts (3)\n\nTests  5 passed (5)",
	message: "Only light and dark are read back from storage now, and the button sets its text instead of HTML. Added a test for a stored value that isn't a theme. The tests pass.",
}

// changeTurn writes c into the task's copy, runs the tests and commits and pushes, as a coding model does
func changeTurn(s *runnertest.Session, c change) {
	if !stream(s, "Making ", "the change.") {
		return
	}
	for _, name := range []string{"src/theme.ts", "src/settings.ts", "src/theme.test.ts"} {
		call := "call-" + uuid.Must(uuid.NewV7()).String()
		s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "Edit", Title: "Edited " + name, Input: json.Value(`{"file_path":"` + name + `"}`)})
		path := filepath.Join(s.Turn.Worktree.Dir(), name)
		err := os.MkdirAll(filepath.Dir(path), 0o755)
		if err == nil {
			err = os.WriteFile(path, []byte(c.files[name]), 0o644)
		}
		if !toolResult(s, call, err, "") || !wait(s, 250*time.Millisecond) {
			return
		}
	}
	call := "call-" + uuid.Must(uuid.NewV7()).String()
	s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "Bash", Title: "Ran pnpm test", Input: json.Value(`{"command":"pnpm test"}`)})
	if !wait(s, 500*time.Millisecond) || !toolResult(s, call, nil, c.tests) {
		return
	}
	call = "call-" + uuid.Must(uuid.NewV7()).String()
	script := "git add -A && git commit -qm " + quote(c.commit) + " && git push -q origin HEAD:refs/heads/" + quote(s.Turn.Lease.Branch)
	s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: "Bash", Title: "Committed and pushed", Input: json.Value(`{"command":"git commit && git push"}`)})
	if !toolResult(s, call, run(s, script), "") {
		return
	}
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: c.message})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{Claims: &agent.RunnerClaims{ModelReported: "claude-opus-5-5", ContextWindow: &agent.ContextWindow{UsedTokens: 48_000, WindowTokens: 200_000}}})
}

// run runs script with sh in the task's copy, in the person's sandbox, where git has the lease's token
func run(s *runnertest.Session, script string) error {
	ctx, cancel := stopContext(s)
	defer cancel()
	p, err := s.Turn.Worktree.Start(ctx, "sh", "-c", script+" 2>&1")
	if err != nil {
		return err
	}
	_ = p.Stdin.Close()
	out, _ := io.ReadAll(p.Stdout)
	if err := p.Wait(); err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

// quote is v as one word for sh
func quote(v string) string {
	return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
}

func toolResult(s *runnertest.Session, call string, err error, output string) bool {
	if err != nil {
		return s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolError, Output: err.Error()})
	}
	return s.Event(agent.KindToolResult, agent.ToolResult{CallID: call, Status: agent.ToolOK, Output: output})
}

// stopContext ends when the runner stops the session
func stopContext(s *runnertest.Session) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-s.Stopped():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// reviewTurn asks for a change the first time and signs off once it's fixed
func reviewTurn(s *runnertest.Session) {
	input := `{"verdict":"sign_off","summary":"The saved theme is read back only as light or dark, and the button sets its text, so nothing from storage reaches the page as HTML. The new test covers it."}`
	if r := s.Turn.Lease.Review; r == nil || r.Round == 0 {
		input = `{"verdict":"changes_needed","summary":"The toggle works, but the saved theme reaches the page as HTML.",` +
			`"findings":[{"severity":"medium","file":"src/settings.ts","line":10,"text":"The saved theme is written into the page with innerHTML, so a value another script left in local storage runs as HTML. Set textContent, and read back only light or dark."}]}`
	}
	if !wait(s, 900*time.Millisecond) {
		return
	}
	for _, tool := range s.Turn.Tools {
		if tool.Name == "submit_review" {
			_, _ = tool.Call(context.Background(), json.Value(input))
		}
	}
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
}

// nodeTurn returns a pipeline agent node's outputs: a passing verdict and a summary, or a value of each other type
func nodeTurn(s *runnertest.Session) {
	out := map[string]any{}
	for _, o := range s.Turn.Lease.Node.Outputs {
		switch {
		case o.Name == "verdict":
			out[o.Name] = "pass"
		case o.Type == agent.OutputText:
			out[o.Name] = "The theme is read back only as light or dark and set as text, so nothing from storage reaches the page as HTML."
		case o.Type == agent.OutputBoolean:
			out[o.Name] = true
		case o.Type == agent.OutputNumber:
			out[o.Name] = 0
		default:
			out[o.Name] = []string{}
		}
	}
	b, _ := json.Marshal(out)
	if !stream(s, "Reading ", "the change.") {
		return
	}
	for _, tool := range s.Turn.Tools {
		if tool.Name == "submit_outputs" {
			_, _ = tool.Call(context.Background(), b)
		}
	}
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "No security problems in this change."})
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
}

// deleteTurn asks before deleting a repository, through Anorak's own ask_permission, and waits for the answer
func deleteTurn(s *runnertest.Session) {
	s.Event(agent.KindMessageAgent, agent.MessageAgent{Text: "The old site has moved to alex/website, so I'll delete alex/old-site as you asked."})
	input := json.Value(`{"method":"DELETE","path":"/api/v1/repos/alex/old-site","reason":"The site moved to alex/website on 3 December, and you asked me to remove the old copy."}`)
	for _, tool := range s.Turn.Tools {
		if tool.Name != agent.ToolAskPermission {
			continue
		}
		ctx, cancel := stopContext(s)
		defer cancel()
		call := "call-" + uuid.Must(uuid.NewV7()).String()
		s.Event(agent.KindToolCall, agent.ToolCall{CallID: call, Tool: tool.Name, Title: "Asked to delete alex/old-site", Input: input})
		allowed, err := tool.Ask(ctx, call, input, func(a runner.Asked) (string, bool, error) {
			request := uuid.Must(uuid.NewV7()).String()
			s.Event(agent.KindApprovalRequested, agent.ApprovalRequested{
				RequestID: request, CallID: call, Tool: tool.Name, Summary: a.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny},
				Permission: a.Permission, PermissionPin: a.PermissionPin, Pin: a.Pin, Seal: a.Seal,
			})
			answer, ok := s.WaitAnswer()
			return request, ok && answer.Decision.Allows(), nil
		})
		if err == nil && allowed {
			_, err = tool.Call(ctx, input)
		}
		if !toolResult(s, call, err, "") {
			return
		}
	}
	s.Event(agent.KindTurnCompleted, agent.TurnCompleted{})
}
