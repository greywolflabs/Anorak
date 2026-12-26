// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package claude

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/anorak/runner/conversation"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const help2_1 = `  --effort <level>                      Effort level for the current session
                                        (low, medium, high, xhigh, max)
  --environment <environment_id>        Create a new cloud session that runs on`

// TestEfforts: the efforts come from the CLI's --help, read again only when its version changes, and the arguments
// carry the model and a taken effort as single arguments.
func TestEfforts(t *testing.T) {
	assert.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, helpEfforts(help2_1))
	assert.Empty(t, helpEfforts("  --model <model>  Model for the current session"), "an older CLI without --effort")

	e := &Engine{}
	helps := 0
	version := "2.1.323"
	check := func() {
		_, err := e.CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
			switch strings.Join(args, " ") {
			case "--version":
				return []byte(version + " (Claude Code)\n"), nil
			case "--help":
				helps++
				return []byte(help2_1), nil
			case "auth status --json":
				return []byte(`{"loggedIn":false}`), nil
			}
			return nil, errors.New("not asked so")
		})
		require.NoError(t, err)
	}
	check()
	check()
	assert.Equal(t, 1, helps, "once per version")
	version = "2.1.400"
	check()
	assert.Equal(t, 2, helps)
	assert.Equal(t, []string{"low", "medium", "high", "xhigh", "max"}, e.Info().Efforts)

	turn := &runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseBuild, Model: "opus[1m]", Effort: "high"}}
	args, err := e.args(turn)
	require.NoError(t, err)
	assert.Contains(t, args, "--model=opus[1m]")
	assert.Contains(t, args, "--effort=high")
	turn.Lease.Effort = "extreme"
	_, err = e.args(turn)
	assert.ErrorIs(t, err, runner.ErrEffortUnsupported)
}

// TestCheckConnectionFailed: a sign-in counts only from `claude auth status` that succeeded; signed out also from one
// that failed.
func TestCheckConnectionFailed(t *testing.T) {
	check := func(status string) (runner.Connection, error) {
		return (&Engine{}).CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("2.1.323 (Claude Code)\n"), nil
			}
			if args[0] == "--help" {
				return []byte(help2_1), nil
			}
			return []byte(status), errors.New("exit status 1")
		})
	}
	c, err := check(`{"loggedIn":true,"authMethod":"claude.ai"}`)
	assert.ErrorAs(t, err, new(*runner.CheckFailed))
	assert.False(t, c.Connected)
	c, err = check(`{"loggedIn":false}`)
	require.NoError(t, err)
	assert.False(t, c.Connected)
}

// TestMainWindow: the main model's window, found by its name, as the only entry, or by a variant's prefix; never a
// helper model's.
func TestMainWindow(t *testing.T) {
	usage := map[string]ModelUsage{"claude-opus-5-5": {ContextWindow: 200_000}, "claude-haiku-5-5": {ContextWindow: 1_000_000}}
	assert.Equal(t, int64(200_000), mainWindow(usage, "claude-opus-5-5"))
	assert.Equal(t, int64(200_000), mainWindow(map[string]ModelUsage{"claude-opus-5-5[1m]": {ContextWindow: 200_000}}, "claude-opus-5-5"))
	assert.Equal(t, int64(1_000_000), mainWindow(map[string]ModelUsage{"claude-haiku-5-5": {ContextWindow: 1_000_000}}, ""), "the only entry")
	assert.Zero(t, mainWindow(usage, ""), "a helper model's isn't the main one's")
}

// TestTurnTokens: a turn claims what it added to the session's totals by model, which hold a compaction's request and
// a helper model's, else its results' usage.
func TestTurnTokens(t *testing.T) {
	used := Usage{InputTokens: 4, CacheCreationInputTokens: 9_572, CacheReadInputTokens: 33_340, OutputTokens: 88}
	base := map[string]tokens{"opus": {Input: 100, CacheWrite: 10_000, CacheRead: 50_000, Output: 500}}
	totals := map[string]tokens{
		"opus":  {Input: 104, CacheWrite: 19_572, CacheRead: 50_000 + 33_340 + 160_000, Output: 500 + 88 + 3_000},
		"haiku": {Input: 300, Output: 12},
	}
	assert.Equal(t, tokens{Input: 304, CacheWrite: 9_572, CacheRead: 193_340, Output: 3_100}, turnTokens(base, totals, used))
	assert.Equal(t, tokens{Input: 4, CacheWrite: 9_572, CacheRead: 33_340, Output: 88}, turnTokens(nil, map[string]tokens{"opus": {Input: 4, CacheWrite: 9_572, CacheRead: 33_340, Output: 88}}, used), "a new session's")
	assert.Equal(t, tokens{Input: 4, CacheWrite: 9_572, CacheRead: 33_340, Output: 88}, turnTokens(base, nil, used), "no result said the totals, as an older CLI")
	assert.Equal(t, tokens{Input: 4, CacheWrite: 9_572, CacheRead: 33_340, Output: 88}, turnTokens(base, map[string]tokens{"opus": {Input: 50, CacheWrite: 9_572, CacheRead: 33_340, Output: 88}}, used), "the CLI went on from lower totals than the session had")
}

// TestReviewGate: a review runs Anorak's own tools and refuses every other without asking.
// TestCacheKind: a session's cache writes are the 5-minute kind once any was, else the 1-hour kind once one was; reads
// and usage without the split leave the kind as it was.
func TestCacheKind(t *testing.T) {
	h, m := CacheCreation{Ephemeral1h: 500}, CacheCreation{Ephemeral5m: 500}
	for _, c := range []struct {
		writes []CacheCreation
		want   string
	}{
		{nil, ""},
		{[]CacheCreation{{}}, ""},
		{[]CacheCreation{h}, "1h"},
		{[]CacheCreation{m}, "5m"},
		{[]CacheCreation{{Ephemeral1h: 500, Ephemeral5m: 20}}, "5m"},
		{[]CacheCreation{m, h}, "5m"},
		{[]CacheCreation{h, m}, "5m"},
		{[]CacheCreation{h, {}}, "1h"},
	} {
		kind := ""
		for _, w := range c.writes {
			kind = cacheKind(kind, w)
		}
		assert.Equal(t, c.want, kind, "%+v", c.writes)
	}
	for _, c := range [][3]string{{"", "", ""}, {"1h", "", "1h"}, {"", "1h", "1h"}, {"1h", "5m", "5m"}, {"5m", "1h", "5m"}, {"5m", "", "5m"}} {
		assert.Equal(t, c[2], shorterCache(c[0], c[1]), "%q %q", c[0], c[1])
	}
}

func TestRequestTime(t *testing.T) {
	s := &session{out: make(chan runner.Output, 1), stopped: make(chan struct{})}
	answer := func(usage string) {
		s.assistant(&Message{Type: TypeAssistant, Raw: json.Value(`{"message":{"model":"m","content":[],"usage":` + usage + `}}`)})
	}
	before := state{At: time.Now().Add(-time.Hour), Context: 60_000, Cache: "1h"}
	st := before
	s.keepRequest(&st)
	assert.Equal(t, before, st, "a turn without a request keeps the kept session's")
	sized := `{"input_tokens":2,"cache_read_input_tokens":12000,"cache_creation_input_tokens":500,"cache_creation":{"ephemeral_5m_input_tokens":500}}`
	answer(sized)
	s.keepRequest(&st)
	assert.Equal(t, state{At: s.at, Context: 12502, Cache: "5m"}, st)
	answer(`{}`)
	s.keepRequest(&st)
	assert.Equal(t, "state", pauseWhy(st, time.Now()), "a session whose latest request didn't say its size starts new")
	answer(sized)
	s.keepRequest(&st)
	assert.Equal(t, int64(12502), st.Context)
}

func TestPauseWhy(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		kept state
		want string
	}{
		{state{Context: pauseContext + 1, Cache: "1h"}, "state"},
		{state{At: now.Add(-2 * time.Hour), Cache: "1h"}, "state"},
		{state{At: now.Add(time.Minute), Context: 10, Cache: "1h"}, "state"},
		{state{At: now.Add(-59 * time.Minute), Context: pauseContext + 1, Cache: "1h"}, ""},
		{state{At: now.Add(-61 * time.Minute), Context: pauseContext + 1, Cache: "1h"}, "pause"},
		{state{At: now.Add(-61 * time.Minute), Context: pauseContext, Cache: "1h"}, ""},
		{state{At: now.Add(-6 * time.Minute), Context: pauseContext + 1, Cache: "5m"}, "pause"},
		{state{At: now.Add(-6 * time.Minute), Context: pauseContext + 1}, "pause"},
		{state{At: now.Add(-4 * time.Minute), Context: pauseContext + 1}, ""},
	} {
		assert.Equal(t, c.want, pauseWhy(c.kept, now), "%+v", c.kept)
	}
}

func TestReviewGate(t *testing.T) {
	s := &session{memoryReview: true, own: map[string]runner.Tool{toolName("memory"): {}}, denied: map[string]bool{}}
	assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName("memory"), ToolUseID: "a"}).HookSpecificOutput.PermissionDecision)
	for _, tool := range []string{"Bash", "Read", "Edit", "ExitPlanMode", "mcp__other__x"} {
		assert.Equal(t, Deny, s.gate(&HookInput{ToolName: tool, ToolUseID: tool}).HookSpecificOutput.PermissionDecision, tool)
	}
	r, err := s.canUseTool(t.Context(), &CanUseTool{ToolName: "Bash"})
	require.NoError(t, err)
	assert.Equal(t, Deny, r.Behavior, "never asked")
}

// TestPlanGate: a planning turn asks about any tool but its reading ones, whatever the CLI's rules would allow; a build
// turn leaves them to the CLI.
func TestPlanGate(t *testing.T) {
	s := &session{mode: agent.PhasePlan, own: map[string]runner.Tool{toolName("publish_artifact"): {}}, denied: map[string]bool{}}
	for _, tool := range []string{"Read", "Grep", "Glob", "WebSearch", "Task", "ToolSearch"} {
		assert.Nil(t, s.gate(&HookInput{ToolName: tool, ToolUseID: tool}).HookSpecificOutput, tool)
	}
	assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName("publish_artifact"), ToolUseID: "p"}).HookSpecificOutput.PermissionDecision, "Anorak's own tools run")
	for _, tool := range []string{"Bash", "WebFetch", "KillShell", "SlashCommand", "mcp__other__x"} { // a fetch reaches any address
		assert.Equal(t, Ask, s.gate(&HookInput{ToolName: tool, ToolUseID: tool}).HookSpecificOutput.PermissionDecision, tool)
	}
	s.mode = agent.PhaseBuild
	assert.Nil(t, s.gate(&HookInput{ToolName: "Bash", ToolUseID: "b"}).HookSpecificOutput)
}

// TestOwnToolAnswers: a runner tool asks through the hook only while its group's answer makes it ask (Ask me); under Do
// it or Never the hook runs it as any of Anorak's own tools, also with the commands group at Never, and its call does
// what the answer says.
func TestOwnToolAnswers(t *testing.T) {
	s := &session{mode: agent.PhaseBuild, never: true, denied: map[string]bool{}, own: map[string]runner.Tool{
		toolName("run_pipeline"):    {Name: "run_pipeline", Asks: true},
		toolName("update_pipeline"): {Name: "update_pipeline"},
	}}
	assert.Equal(t, Ask, s.gate(&HookInput{ToolName: toolName("run_pipeline"), ToolUseID: "a"}).HookSpecificOutput.PermissionDecision, "Ask me")
	assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName("update_pipeline"), ToolUseID: "b"}).HookSpecificOutput.PermissionDecision, "Do it or Never: no card")
	r, err := s.canUseTool(t.Context(), &CanUseTool{ToolName: toolName("update_pipeline"), ToolUseID: "b"})
	require.NoError(t, err)
	assert.Equal(t, Allow, r.Behavior, "the call answers for itself")
}

// TestReviewArgs: a review's CLI has none of its own tools, only Anorak's MCP server, keeps nothing on disk and asks
// about anything, whatever the account's default and the lease's mode.
func TestReviewArgs(t *testing.T) {
	e := &Engine{}
	args, err := e.args(&runner.Turn{Lease: &agent.Lease{Mode: agent.PhasePlan, Model: "claude-sonnet-5-5"}, MemoryReview: true, Tools: []runner.Tool{{Name: "memory"}}}, "--session-id", "x")
	require.NoError(t, err)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, "--tools\x00\x00--strict-mcp-config\x00--no-session-persistence\x00--permission-mode\x00manual")
	assert.NotContains(t, joined, "plan")
	assert.Contains(t, args, "--model=claude-sonnet-5-5")
	assert.Contains(t, args, "--mcp-config")
	i := slices.Index(args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, args[i+1], "to keep the memory of the person it ran for")
}

// TestPlanArgs: a planning turn's CLI starts none of the account's or the repo's MCP servers, only Anorak's own, and asks
// before a command or a fetch whatever the account allows; a build turn keeps both.
func TestPlanArgs(t *testing.T) {
	e := &Engine{}
	tools := []runner.Tool{{Name: "list_tasks"}}
	args, err := e.args(&runner.Turn{Lease: &agent.Lease{Mode: agent.PhasePlan}, Tools: tools})
	require.NoError(t, err)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, "--permission-mode\x00plan\x00--strict-mcp-config\x00--settings\x00"+planSettings)
	assert.Contains(t, joined, "--mcp-config\x00"+toolServerConfig)
	args, err = e.args(&runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseBuild}, Tools: tools})
	require.NoError(t, err)
	assert.NotContains(t, args, "--strict-mcp-config")
	assert.NotContains(t, args, planSettings, "a build turn keeps the account's rules")
}

// TestReviewTurn: a review turn's CLI has its reading tools in plan mode and none of the account's MCP servers; it
// refuses everything else without asking, also what the person allowed for the task.
func TestReviewTurn(t *testing.T) {
	e := &Engine{}
	lease := &agent.Lease{Mode: agent.PhaseReview, Branch: "task/1-x", BaseBranch: "main", Instructions: "Look for injection."}
	args, err := e.args(&runner.Turn{Lease: lease, Tools: []runner.Tool{{Name: "submit_review"}}})
	require.NoError(t, err)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, "--permission-mode\x00plan\x00--tools\x00Bash,Glob,Grep,Read\x00--strict-mcp-config\x00--setting-sources\x00user")
	i := slices.Index(args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	rules, frame := strings.Index(args[i+1], "This is a review turn"), strings.Index(args[i+1], "The person's instructions for this agent follow.")
	require.GreaterOrEqual(t, rules, 0)
	assert.Less(t, rules, frame, "Anorak's rules, then the agent's instructions")
	assert.True(t, strings.HasSuffix(args[i+1], "\n\nLook for injection."))

	grants := conversation.Grants{}
	grants.AddAll()
	s := &session{mode: agent.PhaseReview, own: map[string]runner.Tool{toolName("submit_review"): {}}, denied: map[string]bool{}, grants: grants}
	assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName("submit_review"), ToolUseID: "a"}).HookSpecificOutput.PermissionDecision)
	for _, tool := range []string{"Bash", "Read", "Grep", "Glob"} {
		assert.Nil(t, s.gate(&HookInput{ToolName: tool, ToolUseID: tool, ToolInput: json.Value(`{"command":"rm -rf x"}`)}).HookSpecificOutput, "%s: plan mode decides, not the grants", tool)
	}
	for _, tool := range []string{"Edit", "Write", "ExitPlanMode", "WebFetch", "mcp__other__x"} {
		assert.Equal(t, Deny, s.gate(&HookInput{ToolName: tool, ToolUseID: tool}).HookSpecificOutput.PermissionDecision, tool)
	}
	r, err := s.canUseTool(t.Context(), &CanUseTool{ToolName: "Bash", Input: json.Value(`{"command":"git push"}`)})
	require.NoError(t, err)
	assert.Equal(t, Deny, r.Behavior, "never asked")
}

// TestNodeTurn: a node turn's CLI has none of its own tools, MCP servers, settings files or hooks, and a bounded number
// of turns; it runs only the runner's tools and refuses everything else without asking, also what the person allowed.
func TestNodeTurn(t *testing.T) {
	e := &Engine{}
	lease := &agent.Lease{Mode: agent.PhaseNode, Node: &agent.NodeTurn{Outputs: []agent.NodeOutput{{Name: "verdict", Type: agent.OutputText}}, MaxTurns: 7}}
	args, err := e.args(&runner.Turn{Lease: lease, Tools: []runner.Tool{{Name: "read_file"}, {Name: "submit_outputs"}}})
	require.NoError(t, err)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, "--tools\x00\x00--strict-mcp-config\x00--setting-sources\x00\x00--settings\x00{\"disableAllHooks\":true}\x00--disable-slash-commands\x00--permission-mode\x00manual\x00--max-turns=9")
	assert.Contains(t, joined, "--mcp-config")
	i := slices.Index(args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, args[i+1], "agent node of a pipeline")
	assert.NotContains(t, args, "--no-session-persistence", "an agent node's session resumes after a restart")
	_, err = e.args(&runner.Turn{Lease: &agent.Lease{Mode: agent.PhaseNode}})
	require.ErrorIs(t, err, runner.ErrNodeUnsupported)

	prompt := &agent.Lease{Mode: agent.PhaseNode, Node: &agent.NodeTurn{Outputs: lease.Node.Outputs, MaxTurns: 1, NoWorkspace: true}}
	args, err = e.args(&runner.Turn{Lease: prompt, Tools: []runner.Tool{{Name: "submit_outputs"}}})
	require.NoError(t, err)
	assert.Contains(t, strings.Join(args, "\x00"), "--tools\x00\x00--strict-mcp-config\x00--setting-sources\x00\x00--settings\x00{\"disableAllHooks\":true}\x00--disable-slash-commands\x00--permission-mode\x00manual\x00--max-turns=3\x00--no-session-persistence")
	i = slices.Index(args, "--append-system-prompt")
	assert.Contains(t, args[i+1], "prompt node of a pipeline", "a prompt node's turn has no folder to read")

	grants := conversation.Grants{}
	grants.AddAll()
	s := &session{mode: agent.PhaseNode, own: map[string]runner.Tool{toolName("read_file"): {}, toolName("submit_outputs"): {}}, denied: map[string]bool{}, grants: grants}
	for _, tool := range []string{"read_file", "submit_outputs"} {
		assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName(tool), ToolUseID: tool}).HookSpecificOutput.PermissionDecision, tool)
	}
	for _, tool := range []string{"Bash", "Read", "Grep", "Glob", "Edit", "Write", "WebFetch", "WebSearch", "Task", "AskUserQuestion", "mcp__other__x"} {
		assert.Equal(t, Deny, s.gate(&HookInput{ToolName: tool, ToolUseID: tool, ToolInput: json.Value(`{"command":"ls"}`)}).HookSpecificOutput.PermissionDecision, tool)
	}
	r, err := s.canUseTool(t.Context(), &CanUseTool{ToolName: "Bash", Input: json.Value(`{"command":"ls"}`)})
	require.NoError(t, err)
	assert.Equal(t, Deny, r.Behavior, "never asked")
}

// TestPullTurn: a pull request turn's CLI runs as a node turn's, bounded by the runner's 60 calls, and refuses all but
// the runner's tools without asking, also what the person allowed.
func TestPullTurn(t *testing.T) {
	e := &Engine{}
	lease := &agent.Lease{Mode: agent.PhaseReview, Repo: agent.LeaseRepo{Owner: "o", Name: "r"}, Review: &agent.ReviewRange{Pull: &agent.PullReview{Number: 7}}}
	args, err := e.args(&runner.Turn{Lease: lease, Tools: []runner.Tool{{Name: "read_diff"}, {Name: "submit_review"}}})
	require.NoError(t, err)
	joined := strings.Join(args, "\x00")
	assert.Contains(t, joined, "--tools\x00\x00--strict-mcp-config\x00--setting-sources\x00\x00--settings\x00{\"disableAllHooks\":true}\x00--disable-slash-commands\x00--permission-mode\x00manual\x00--max-turns=62")
	assert.NotContains(t, joined, "--permission-mode\x00plan", "not a task review's plan mode")
	assert.Contains(t, joined, "--no-session-persistence")
	_, err = e.Resume(t.Context(), &runner.Turn{Lease: lease})
	require.ErrorIs(t, err, runner.ErrResumeUnsupported, "it keeps no session to resume")
	i := slices.Index(args, "--append-system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Contains(t, args[i+1], "You review pull request #7 of the repository o/r")

	grants := conversation.Grants{}
	grants.AddAll()
	s := &session{mode: agent.PhaseReview, pull: true, own: map[string]runner.Tool{toolName("read_diff"): {}}, denied: map[string]bool{}, grants: grants}
	assert.Equal(t, Allow, s.gate(&HookInput{ToolName: toolName("read_diff"), ToolUseID: "a"}).HookSpecificOutput.PermissionDecision)
	for _, tool := range []string{"Bash", "Read", "Grep", "Glob", "Skill", "mcp__other__x"} {
		assert.Equal(t, Deny, s.gate(&HookInput{ToolName: tool, ToolUseID: tool, ToolInput: json.Value(`{"command":"ls"}`)}).HookSpecificOutput.PermissionDecision, tool)
	}
	r, err := s.canUseTool(t.Context(), &CanUseTool{ToolName: "Read", Input: json.Value(`{"file_path":"CLAUDE.md"}`)})
	require.NoError(t, err)
	assert.Equal(t, Deny, r.Behavior, "never asked")
}

// titleWorkspace starts a shell in place of the CLI, recording its arguments; the shell keeps its standard input in
// a file and answers with a title.
type titleWorkspace struct {
	args  []string
	stdin string
	hang  bool // a child keeps the output open and nothing answers
	flood bool // a good first line, then more than an answer may hold
}

func (w *titleWorkspace) Dir() string { return "" }

func (w *titleWorkspace) Start(ctx context.Context, _ io.Writer, _ string, args ...string) (*runner.Process, error) {
	w.args = args
	script := `cat > "$0"; echo; echo "Fix login redirect loop"`
	if w.hang {
		script = `(sleep 5 &); cat > "$0"; sleep 5`
	}
	if w.flood {
		script = `cat > "$0"; echo "Fix login loop"; head -c 8192 /dev/zero | tr '\0' 'x'; sleep 5`
	}
	cmd := exec.Command("sh", "-c", script, w.stdin)
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return runner.NewProcess(stdin, stdout, cmd.Wait, cmd.Process.Kill), nil
}

// TestOneShot: a title is one print-mode call on the job's model with none of the CLI's tools or MCP servers and
// nothing kept on disk, the title system prompt, and the request on standard input between its tags.
func TestOneShot(t *testing.T) {
	ws := &titleWorkspace{stdin: filepath.Join(t.TempDir(), "stdin")}
	title, err := (&Engine{}).OneShot(t.Context(), ws, runner.TitleCall(&agent.TitleJob{Model: "haiku", Text: "can you fix the login loop"}))
	require.NoError(t, err)
	assert.Equal(t, "Fix login redirect loop", title)
	joined := strings.Join(ws.args, "\x00")
	assert.Contains(t, joined, "--tools\x00\x00--strict-mcp-config\x00--setting-sources\x00\x00--settings\x00{\"disableAllHooks\":true}\x00--disable-slash-commands\x00--no-session-persistence\x00--permission-mode\x00manual")
	assert.Contains(t, ws.args, "--model=haiku")
	i := slices.Index(ws.args, "--system-prompt")
	require.GreaterOrEqual(t, i, 0)
	assert.Equal(t, agent.TitleSystemPrompt, ws.args[i+1])
	assert.NotContains(t, joined, "--mcp-config")
	got, err := os.ReadFile(ws.stdin)
	require.NoError(t, err)
	assert.Equal(t, "<request>\ncan you fix the login loop\n</request>\n", string(got))

	ws.flood = true
	_, err = (&Engine{}).OneShot(t.Context(), ws, runner.TitleCall(&agent.TitleJob{Model: "haiku", Text: "x"}))
	require.ErrorIs(t, err, runner.ErrAnswerLong, "an answer over the limit is refused, though it starts well")
	ws.flood = false

	ws.hang = true
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err = (&Engine{}).OneShot(ctx, ws, runner.TitleCall(&agent.TitleJob{Model: "haiku", Text: "x"}))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(start), 3*time.Second, "the call's end stops it, though a child keeps its output open")
}
