// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"gitea.dev/modules/anorak/runner"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testMCPEnv makes the test binary a stdio MCP server, the program the launcher's mcp starts.
const testMCPEnv = "ANORAK_SANDBOX_TEST_MCP_SERVER"

func serveTestMCP() {
	s := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
	object := map[string]any{"type": "object"}
	text := func(s string) *mcp.CallToolResult {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
	}
	s.AddTool(&mcp.Tool{Name: "where", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		dir, err := os.Getwd()
		return text(strings.Join([]string{dir, os.Getenv("GREETING"), os.Getenv("HOME"), os.Getenv("TMPDIR")}, "\n")), err
	})
	s.AddTool(&mcp.Tool{Name: "spawn", InputSchema: object}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		cmd := exec.Command("sleep", "300")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		return text(strconv.Itoa(cmd.Process.Pid)), nil
	})
	_ = s.Run(context.Background(), &mcp.StdioTransport{})
}

// TestStartMCP starts a program MCP server as the person, found on the config's path, in a new empty folder of the
// sandbox's that goes when it ends, with the header's environment under the sandbox's own; stopping it ends what it
// started. A program off the path, or a variable that loads code, is refused.
func TestStartMCP(t *testing.T) {
	bin := t.TempDir()
	exe, err := os.Executable()
	require.NoError(t, err)
	require.NoError(t, os.Symlink(exe, filepath.Join(bin, "test-mcp")))
	u, c := testSandbox(t, func(c *AdminConfig) { c.Path = bin + ":/usr/bin:/bin" })
	l := c.layout(c.Users["2"])
	t.Setenv("ANORAK_RUNNER_ONLY", "secret of the runner")
	stderr := &syncWriter{}
	p, err := u.StartMCP(t.Context(), 2, stderr, &runner.MCPStart{Command: "test-mcp", Env: map[string]string{testMCPEnv: "1", "GREETING": "hi there", "HOME": "/elsewhere"}})
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "anorak"}, nil)
	cs, err := client.Connect(t.Context(), &mcp.IOTransport{Reader: p.Stdout, Writer: p.Stdin}, nil)
	require.NoError(t, err, stderr.String())
	call := func(name string) string {
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name})
		require.NoError(t, err)
		require.Len(t, res.Content, 1)
		tc, ok := res.Content[0].(*mcp.TextContent)
		require.True(t, ok)
		return tc.Text
	}
	got := strings.Split(call("where"), "\n")
	require.Len(t, got, 4)
	dir := got[0]
	assert.Equal(t, filepath.Join(l.root, "mcp"), filepath.Dir(dir))
	assert.Equal(t, []string{"hi there", l.home(), dir}, got[1:], "the header's variables, under the sandbox's own")
	pid, err := strconv.Atoi(call("spawn"))
	require.NoError(t, err)
	require.NoError(t, cs.Close())
	require.NoError(t, p.Stop())
	_ = p.Wait()
	assert.Eventually(t, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }, 5*time.Second, 10*time.Millisecond, "what it started ends with it")
	assert.NoDirExists(t, dir, "its folder goes with it")
	assert.NotContains(t, stderr.String(), "secret of the runner")

	for name, start := range map[string]*runner.MCPStart{
		"isn't on the agent host's path":    {Command: "nope-mcp"},
		"isn't a program on the agent host": {Command: "/nope/mcp"},
		"neither a program name":            {Command: "../test-mcp"},
		`refuses the variable "LD_PRELOAD"`: {Command: "test-mcp", Env: map[string]string{"LD_PRELOAD": "/tmp/x.so"}},
	} {
		stderr := &syncWriter{}
		p, err := u.StartMCP(t.Context(), 2, stderr, start)
		require.NoError(t, err)
		_ = p.Stdin.Close()
		assert.Error(t, p.Wait(), name)
		assert.Contains(t, stderr.String(), name)
	}
}

type syncWriter struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

func (w *syncWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
