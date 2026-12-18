// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOpenCodeNamesTheBridge checks OpenCode's config lets the tools bridge's server alone through.
func TestOpenCodeNamesTheBridge(t *testing.T) {
	spec, _ := agent.EngineByName(agent.EngineOpenCode)
	for _, node := range []bool{false, true} {
		assert.Contains(t, spec.ACP.Env("", node)[0], `{"action":"mcp.use","resource":"`+runner.BridgeServerName+`","effect":"allow"}`)
	}
}

// TestGeminiNamesTheBridge checks Gemini CLI starts the tools bridge's server alone, and its policy allows its tools.
func TestGeminiNamesTheBridge(t *testing.T) {
	spec, _ := agent.EngineByName(agent.EngineGemini)
	assert.Contains(t, strings.Join(spec.ACP.Args, " "), "--allowed-mcp-server-names "+runner.BridgeServerName+" ")
	policy, err := agent.GeminiPolicy([]string{"read_diff"}, true)
	require.NoError(t, err)
	assert.Contains(t, string(policy), `"mcp_`+runner.BridgeServerName+`_read_diff"`)
}

func TestVersions(t *testing.T) {
	assert.Equal(t, "1.0.123", versionIn("GitHub Copilot CLI 1.0.123.\n"))
	assert.Equal(t, "2.3.0-beta.1+abc", versionIn("opencode v2.3.0-beta.1+abc"))
	assert.Empty(t, versionIn("opencode dev build"))
	for version, older := range map[string]bool{
		"2.2.7": false, "2.2.6": true, "2.10.0": false, "1.99.99": true, "3.0.0": false,
		"2.2.7-rc.1": true, "2.2.8-rc.1": false, "2.2.7+build.5": false, "garbage": false,
	} {
		assert.Equal(t, older, olderThan(version, "2.2.7"), version)
	}
}

func TestCheckConnection(t *testing.T) {
	spec := agent.Engine{Name: "fakeacp", Display: "Fake ACP", ACP: &agent.ACP{
		VersionArgs: []string{"--version"}, MinVersion: "2.0.0",
		Status: agent.SignInStatus{Args: []string{"auth", "list"}, Rules: []agent.SignInRule{
			{Match: `(?m)^0 credentials`},
			{Match: `(?m)^● .* api$`, Login: agent.LoginAPIKey},
			{Match: `(?m)^[0-9]+ credentials`, Login: agent.LoginSubscription},
		}},
	}}
	check := func(t *testing.T, version, status string, statusErr error) (*Engine, runner.Connection, error, [][]string) {
		e := &Engine{Spec: spec}
		var runs [][]string
		conn, err := e.CheckConnection(t.Context(), func(_ context.Context, stderr bool, args ...string) ([]byte, error) {
			runs = append(runs, args)
			assert.False(t, stderr)
			if args[0] == "--version" {
				return []byte(version), nil
			}
			return []byte(status), statusErr
		})
		return e, conn, err, runs
	}

	e, conn, err, _ := check(t, "2.2.7\n", "\x1b[1m3 credentials\x1b[0m\n", nil)
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{Connected: true, Login: agent.LoginSubscription}, conn, "colours taken out")
	assert.Equal(t, "2.2.7", e.Info().Version, "known before any turn")
	assert.Empty(t, e.Info().Problem)

	_, conn, err, _ = check(t, "2.2.7", "● OpenAI api\n1 credentials\n", nil)
	require.NoError(t, err)
	assert.Equal(t, agent.LoginAPIKey, conn.Login, "the first rule that matches decides")

	_, conn, err, _ = check(t, "2.2.7", "0 credentials\n", errors.New("exit status 1"))
	require.NoError(t, err, "signed out may exit with an error, and still answer")
	assert.False(t, conn.Connected)

	_, _, err, _ = check(t, "2.2.7", "something new", nil)
	assert.ErrorContains(t, err, "unknown", "never read as signed out")
	assert.ErrorAs(t, err, new(*runner.CheckFailed), "the page says the check failed")

	_, conn, err, _ = check(t, "2.2.7", "3 credentials\n", errors.New("exit status 1"))
	assert.Error(t, err, "a sign-in counts only from a command that succeeded")
	assert.False(t, conn.Connected)

	loginFirst := &Engine{Spec: agent.Engine{Name: "fakeacp", ACP: &agent.ACP{
		VersionArgs: []string{"--version"},
		Status:      agent.SignInStatus{Args: []string{"auth"}, Rules: []agent.SignInRule{{Match: `api`, Login: agent.LoginAPIKey}, {Match: `signed out`}}},
	}}}
	conn, err = loginFirst.CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
		if args[0] == "--version" {
			return []byte("2.2.7\n"), nil
		}
		return []byte("warning: api changed\nsigned out\n"), errors.New("exit status 1")
	})
	require.NoError(t, err, "a failed command reads as signed out past a sign-in rule that matched first")
	assert.False(t, conn.Connected)

	agy, _ := agent.EngineByName(agent.EngineAntigravity)
	for answer, connected := range map[string]bool{"{\"quota\": []}\n": true, "{\"quota\": [": false, "Error: Please sign in to view account usage.": false} {
		conn, _ := (&Engine{Spec: agy}).CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("1.5.27\n"), nil
			}
			return []byte(answer), nil
		})
		assert.Equal(t, connected, conn.Connected, answer)
	}
	agyFails := func(line string) (runner.Connection, error) { // as agy 1.5.27 answers: nothing on its standard output
		return (&Engine{Spec: agy}).CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
			if args[0] == "--version" {
				return []byte("1.5.27\n"), nil
			}
			return nil, fmt.Errorf("%w: exit status 1", &runner.ProgramSaid{Line: line})
		})
	}
	conn, err = agyFails("Error: Please sign in to view account usage.")
	require.NoError(t, err, "its standard error says signed out")
	assert.Equal(t, runner.Connection{}, conn)
	conn, err = agyFails("Error: Eligibility check failed: Your current account is not eligible for Antigravity.")
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{Unusable: true, Note: "Error: Eligibility check failed: Your current account is not eligible for Antigravity."}, conn)
	_, err = agyFails("Error: the server is busy")
	assert.ErrorAs(t, err, new(*runner.CheckFailed))
	assert.Equal(t, "Error: the server is busy", runner.ProgramLine(err))
	_, err = agyFails(`{"quota": []}`)
	assert.ErrorAs(t, err, new(*runner.CheckFailed), "a sign-in counts only from a command that succeeded")

	_, _, err, _ = check(t, "dev build", "", nil)
	assert.ErrorContains(t, err, "no version")

	e, _, err, runs := check(t, "1.9.0", "3 credentials", nil)
	assert.ErrorContains(t, err, "older than 2.0.0")
	assert.Len(t, runs, 1, "no status asked of a program too old")
	assert.Equal(t, agent.EngineTooOld, e.Info().Problem)

	gemini, _ := agent.EngineByName(agent.EngineGemini)
	for answer, want := range map[string]runner.Connection{agent.StatusSignedIn: {Connected: true, Login: agent.LoginSubscription}, agent.StatusSignedOut: {}} {
		conn, err := (&Engine{Spec: gemini}).CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
			if len(args) > 0 {
				return []byte("0.73.0\n"), nil
			}
			return []byte(answer), nil // the sandbox's, from the file alone
		})
		require.NoError(t, err)
		assert.Equal(t, want, conn, answer)
	}
	_, err = (&Engine{Spec: gemini}).CheckConnection(t.Context(), func(_ context.Context, _ bool, args ...string) ([]byte, error) {
		if len(args) > 0 {
			return []byte("0.73.0\n"), nil
		}
		return []byte(agent.StatusNeedsSetup), nil
	})
	assert.ErrorIs(t, err, runner.ErrNeedsSetup)

	e = &Engine{Spec: agent.Engine{Name: "bare", ACP: &agent.ACP{}}}
	_, err = e.CheckConnection(t.Context(), func(context.Context, bool, ...string) ([]byte, error) {
		t.Fatal("nothing runs without the commands")
		return nil, nil
	})
	assert.True(t, err != nil && strings.Contains(err.Error(), "no version or status command"))
}

func TestOptionChoices(t *testing.T) {
	o := ConfigOption{Options: []ConfigOptValue{
		{Value: "a/one", Name: "A / One"},
		{Group: "b", Name: "B", Options: []ConfigOptValue{{Value: "b/two", Name: "B / Two"}, {Value: "b/three"}}},
	}}
	assert.Equal(t, []ConfigOptValue{{Value: "a/one", Name: "A / One"}, {Value: "b/two", Name: "B / Two"}, {Value: "b/three"}}, o.Choices())
	assert.Equal(t, []string{"a/one", "b/two", "b/three"}, o.Values())
}

// TestBridgeAsk allows without a card only an engine's ask about a tool the turn's bridge serves, by the bridge's name.
func TestBridgeAsk(t *testing.T) {
	spec, _ := agent.EngineByName(agent.EngineAntigravity)
	s := &session{spec: spec, bridge: &runner.Bridge{}, tools: []runner.Tool{{Name: "read_diff"}}}
	ask := func(raw string) bool {
		name, _ := s.bridgeAsk(&SessionUpdate{RawInput: []byte(raw)})
		return name != ""
	}
	name, args := s.bridgeAsk(&SessionUpdate{RawInput: []byte(`{"ServerName": "` + runner.BridgeServerName + `", "ToolName": "read_diff", "Arguments": {"a": 1}}`)})
	assert.Equal(t, "read_diff", name)
	assert.JSONEq(t, `{"a": 1}`, string(args))
	assert.False(t, ask(`{"ServerName": "mine", "ToolName": "read_diff"}`))
	assert.False(t, ask(`{"ServerName": "`+runner.BridgeServerName+`", "ToolName": "run_pipeline"}`), "not served in this turn")
	assert.False(t, ask(`{"CommandLine": "ls"}`))
	opencode, _ := agent.EngineByName(agent.EngineOpenCode)
	s.spec = opencode
	assert.False(t, ask(`{"ServerName": "`+runner.BridgeServerName+`", "ToolName": "read_diff"}`), "an engine that doesn't declare it")
	s.spec, s.bridge = spec, nil
	assert.False(t, ask(`{"ServerName": "`+runner.BridgeServerName+`", "ToolName": "read_diff"}`), "no bridge")
}

// TestAntigravityVersions runs a newer Antigravity CLI's build turns, and nothing that needs a check, as its releases
// come almost daily.
func TestAntigravityVersions(t *testing.T) {
	spec, _ := agent.EngineByName(agent.EngineAntigravity)
	assert.True(t, checked("1.5.27", spec.NodeVersions))
	for _, v := range []string{"1.5.28", "1.5.270", "1.6.0"} {
		assert.False(t, checked(v, spec.NodeVersions) || checked(v, spec.ACP.PlanVersions) || checked(v, spec.ACP.ResumeVersions), v)
	}
	assert.False(t, (&Engine{Spec: spec}).tooOld("1.5.28"))
}

func TestGooseKind(t *testing.T) {
	goose := agent.Engine{Name: "goose", FromList: true}
	meta := func(tool, ext string) []byte {
		return []byte(`{"goose":{"toolCall":{"toolName":"` + tool + `","extensionName":"` + ext + `"}}}`)
	}
	cmd := []byte(`{"command":"git push"}`)
	assert.Equal(t, "execute", gooseKind(goose, &SessionUpdate{Title: "pushing", RawInput: cmd, Meta: meta("shell", "developer")}))
	assert.Equal(t, "execute", gooseKind(goose, &SessionUpdate{RawInput: cmd, Meta: meta("developer__shell", "")}))
	assert.Equal(t, "edit", gooseKind(goose, &SessionUpdate{Meta: meta("write", "developer")}))
	assert.Empty(t, gooseKind(goose, &SessionUpdate{RawInput: cmd, Meta: meta("shell", "other_ext")}), "another extension's shell")
	assert.Empty(t, gooseKind(goose, &SessionUpdate{Title: "edit · notes"}), "never from a title")
	assert.Empty(t, gooseKind(goose, &SessionUpdate{Meta: meta("shell", "developer"), RawInput: []byte(`{}`)}), "no command")
	assert.Empty(t, gooseKind(agent.Engine{Name: "opencode"}, &SessionUpdate{RawInput: cmd, Meta: meta("shell", "developer")}), "goose's only")
	tool, input := call(&SessionUpdate{Title: "pushing", RawInput: cmd}, "execute")
	assert.Equal(t, "Bash", tool)
	assert.JSONEq(t, `{"command":"git push"}`, string(input), "the whole command, not the title")
	tool, _ = call(&SessionUpdate{Kind: "read", Title: "x"}, "execute")
	assert.Equal(t, "Read", tool, "a kind the agent gives wins")
}
