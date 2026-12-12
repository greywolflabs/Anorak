// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartBridge runs the tools bridge's listener as the person, in a new folder only their account opens, and the
// stub the agent would start: a stub of the agent's with the turn's token reaches the runner both ways; one without
// it, or one outside the agent's processes, as another turn's of the same account, never opens a connection; and the
// folder goes once the runner closes the listener's input.
func TestStartBridge(t *testing.T) {
	u, c := testSandbox(t, nil)
	u.stub = func(args ...string) (string, []string, map[string]string) {
		env := map[string]string{}
		for _, kv := range testLauncherEnv() {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		return os.Args[0], append([]string{"-test.run=^$", "--"}, args...), env
	}
	w := &workspace{u: u, osUser: c.Users["2"], person: 2}
	token := strings.Repeat("ab", 32)
	stderr := &syncWriter{}
	p, server, err := w.StartBridge(t.Context(), stderr, token, &runner.Process{PID: os.Getpid()}) // the stubs are the test's
	require.NoError(t, err)
	frames := bufio.NewScanner(p.Stdout)
	frame := func() runner.BridgeFrame {
		t.Helper()
		require.True(t, frames.Scan(), stderr.String())
		var fr runner.BridgeFrame
		require.NoError(t, json.Unmarshal(frames.Bytes(), &fr))
		return fr
	}
	assert.Equal(t, runner.BridgeFrame{Ready: true}, frame())

	id := server.Args[slices.Index(server.Args, "--exec")+1]
	dir := c.layout(c.Users["2"]).mcpDir(id)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "only the person's account opens it")

	start := func(token string) (*exec.Cmd, io.WriteCloser, *bufio.Scanner) {
		cmd := exec.Command(server.Command, server.Args...)
		cmd.Dir = t.TempDir()
		for k, v := range server.Env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Env = append(cmd.Env, runner.BridgeTokenEnv+"="+token)
		in, err := cmd.StdinPipe()
		require.NoError(t, err)
		out, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		return cmd, in, bufio.NewScanner(out)
	}

	stranger, _, strangerOut := start(strings.Repeat("cd", 32))
	assert.False(t, strangerOut.Scan(), "the listener closes a stub without the token")
	_ = stranger.Wait()

	stub, in, out := start(token)
	_, err = io.WriteString(in, `{"jsonrpc":"2.0","id":0,"method":"initialize"}`+"\n")
	require.NoError(t, err)
	opened := frame()
	assert.True(t, opened.Open, "the stranger's connection never opened: this one is the first frame after ready")
	assert.Equal(t, runner.BridgeFrame{Conn: opened.Conn, Data: `{"jsonrpc":"2.0","id":0,"method":"initialize"}`}, frame())
	reply, err := json.Marshal(&runner.BridgeFrame{Conn: opened.Conn, Data: `{"jsonrpc":"2.0","id":0,"result":{}}`})
	require.NoError(t, err)
	_, err = p.Stdin.Write(append(reply, '\n'))
	require.NoError(t, err)
	require.True(t, out.Scan())
	assert.JSONEq(t, `{"jsonrpc":"2.0","id":0,"result":{}}`, out.Text())

	require.NoError(t, p.Stdin.Close())
	assert.False(t, out.Scan(), "the stub's connection ends with the listener")
	require.NoError(t, stub.Wait())
	require.NoError(t, p.Wait(), stderr.String())
	assert.Eventually(t, func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) }, 5*time.Second, 10*time.Millisecond, "its folder goes with it")

	other := exec.Command("sleep", "30") // another turn's engine, of the same account
	require.NoError(t, other.Start())
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	p, server, err = w.StartBridge(t.Context(), stderr, token, &runner.Process{PID: other.Process.Pid})
	require.NoError(t, err)
	frames = bufio.NewScanner(p.Stdout)
	assert.Equal(t, runner.BridgeFrame{Ready: true}, frame())
	outsider, outsiderIn, outsiderOut := start(token)
	_, _ = io.WriteString(outsiderIn, `{"jsonrpc":"2.0","id":0,"method":"initialize"}`+"\n")
	assert.False(t, outsiderOut.Scan(), "the listener closes a stub outside the engine's processes, token or not")
	_ = outsider.Wait()
	require.NoError(t, p.Stdin.Close())
	assert.False(t, frames.Scan(), "no connection opened")
	require.NoError(t, p.Wait(), stderr.String())
}
