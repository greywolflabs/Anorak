// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package codex

import (
	"context"
	"errors"
	"strings"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCheckConnection reads `codex login status` as the CLI words it, and takes output it doesn't know for a failed
// check rather than a sign-out.
func TestCheckConnection(t *testing.T) {
	check := func(status string, statusErr error) (runner.Connection, error, string) {
		e := &Engine{}
		c, err := e.CheckConnection(t.Context(), func(_ context.Context, stderr bool, args ...string) ([]byte, error) {
			switch {
			case strings.Join(args, " ") == "--version" && !stderr:
				return []byte("codex-cli 0.167.2\n"), nil
			case strings.Join(args, " ") == "login status" && stderr: // where the CLI says it
				return []byte(status), statusErr
			}
			return nil, errors.New("not asked so")
		})
		return c, err, e.Version()
	}
	c, err, version := check("Logged in using ChatGPT\n", nil)
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{Connected: true, Login: agent.LoginSubscription}, c)
	assert.Equal(t, "0.167.2", version)
	c, err, _ = check("Logged in using an API key - sk-proj-***ABCDE\n", nil)
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{Connected: true, Login: agent.LoginAPIKey}, c)
	c, err, _ = check("WARNING: proceeding, even though we could not create PATH aliases\nNot logged in\n", errors.New("exit status 1"))
	require.NoError(t, err)
	assert.Equal(t, runner.Connection{}, c)
	_, err, _ = check("Something new\n", nil)
	assert.ErrorAs(t, err, new(*runner.CheckFailed))
	c, err, _ = check("Logged in using ChatGPT\n", errors.New("exit status 1"))
	assert.ErrorAs(t, err, new(*runner.CheckFailed), "a sign-in counts only from a command that succeeded")
	assert.False(t, c.Connected)
}

// TestNodeChecked: node turns run on the checked Codex releases only, never a prerelease of one.
func TestNodeChecked(t *testing.T) {
	for _, v := range []string{"0.167.2", "0.171.0", "0.172.0", "0.173.0", "0.173.4"} {
		assert.True(t, nodeChecked(v), v)
	}
	for _, v := range []string{"", "0.168.0", "0.170.0", "0.174.0", "0.1710.0", "0.173.0-alpha.1", "0.171.0-linux-x64", "v0.173.0"} {
		assert.False(t, nodeChecked(v), v)
	}
}
