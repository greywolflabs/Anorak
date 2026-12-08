// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/agent/agenttest"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/require"
)

// TestAgentRunnerErrors has a server answer every runner command with an error that quotes secrets: what the CLI
// reports holds none of them.
func TestAgentRunnerErrors(t *testing.T) {
	var quoted strings.Builder
	for _, fx := range agenttest.SecretFixtures {
		if fx.Secret != agenttest.RegisteredSecret { // a secret only while an attempt with that token runs
			quoted.WriteString(fx.Text + " ")
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_ = json.NewEncoder(w).Encode(agent.ProtocolError{Code: "internal", Message: quoted.String()})
	}))
	defer srv.Close()
	dir := t.TempDir()
	path := filepath.Join(dir, "runner.json")
	require.NoError(t, (&runner.Config{URL: srv.URL, UUID: "u", Token: "t", SpoolDir: filepath.Join(dir, "spool")}).Save(path))
	for _, args := range [][]string{
		{"agent-runner", "register", "--runner-config", filepath.Join(dir, "new.json"), "--url", srv.URL, "--token", "x"},
		{"agent-runner", "run", "--runner-config", path},
		{"agent-runner", "unregister", "--runner-config", path},
	} {
		err := newAgentRunnerCommand().Run(t.Context(), args)
		require.Error(t, err, args[1])
		agenttest.AssertNoSecrets(t, err.Error())
	}
}

// TestAgentRunnerUnregister retires the host rather than deleting it: its config stays for `agent-runner run` to
// finish, and goes only once the spool says the server deleted the host. An older server's immediate deletion keeps it
// for the host's admin.
func TestAgentRunnerUnregister(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcf9"
	answer := http.StatusAccepted
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodDelete || r.URL.Path != agent.RunnerAPIPrefix+"/runner" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(answer)
		if answer == http.StatusAccepted {
			_ = json.NewEncoder(w).Encode(agent.RetirementProgress{Retirement: id})
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	path, spool := filepath.Join(dir, "runner.json"), filepath.Join(dir, "spool")
	require.NoError(t, (&runner.Config{URL: srv.URL, UUID: "u", Token: "t", SpoolDir: spool}).Save(path))
	unregister := func() {
		require.NoError(t, newAgentRunnerCommand().Run(t.Context(), []string{"agent-runner", "unregister", "--runner-config", path}))
	}

	unregister()
	require.FileExists(t, path, "kept while the host retires")
	kept, err := os.ReadFile(filepath.Join(spool, "retirement"))
	require.NoError(t, err)
	require.Equal(t, id, string(kept), "so no run polls again")

	state := filepath.Join(spool, "retirements", id)
	require.NoError(t, os.MkdirAll(state, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(state, "state.json"), []byte(`{"finalized":true}`), 0o600))
	calls = 0
	unregister()
	require.NoFileExists(t, path, "the server deleted the host")
	require.Zero(t, calls)

	answer = http.StatusNoContent // an older server
	other := filepath.Join(dir, "old.json")
	require.NoError(t, (&runner.Config{URL: srv.URL, UUID: "u", Token: "t", SpoolDir: filepath.Join(dir, "old-spool")}).Save(other))
	require.NoError(t, newAgentRunnerCommand().Run(t.Context(), []string{"agent-runner", "unregister", "--runner-config", other}))
	require.FileExists(t, other, "kept for its admin, who removes the host's work by hand")
}
