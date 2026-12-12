// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// bridgeWorkspace runs the listener in the test, on a socket in a temporary folder.
type bridgeWorkspace struct {
	socket string
	served chan error
}

func (bridgeWorkspace) Dir() string { return "" }

func (bridgeWorkspace) Start(context.Context, io.Writer, string, ...string) (*Process, error) {
	return nil, os.ErrInvalid
}

func (w bridgeWorkspace) StartBridge(_ context.Context, _ io.Writer, token string, _ *Process) (*Process, *MCPStdio, error) {
	ln, err := net.Listen("unix", w.socket)
	if err != nil {
		return nil, nil, err
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	sctx, cancel := context.WithCancel(context.Background())
	go func() {
		w.served <- ServeBridge(sctx, ln, token, nil, inR, outW)
		_ = outW.Close()
	}()
	stop := func() error { cancel(); return nil }
	return NewProcess(inW, outR, func() error { return nil }, stop), &MCPStdio{Command: "stub", Env: map[string]string{"KEPT": "1"}}, nil
}

// stub is the agent's stub connected to the listener: its input and its output, as lines.
type stub struct {
	in   io.WriteCloser
	out  *bufio.Scanner
	done chan error
}

func dialStub(t *testing.T, socket, token string) *stub {
	c, err := net.Dial("unix", socket)
	require.NoError(t, err)
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &stub{in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1)}
	go func() {
		s.done <- DialBridge(c, token, inR, outW)
		_ = outW.Close()
	}()
	return s
}

// TestBridge carries lines both ways between the agent's stubs and the runner, one connection apart from another;
// a stub without the turn's token gets no connection, and closing the bridge ends the listener.
func TestBridge(t *testing.T) {
	ws := bridgeWorkspace{socket: filepath.Join(t.TempDir(), "s"), served: make(chan error, 1)}
	b, err := (&Worktree{ws: ws, quiet: true}).StartBridge(t.Context(), &Process{})
	require.NoError(t, err)
	server := b.Server()
	assert.Equal(t, BridgeServerName, server.Name)
	assert.Equal(t, "stub", server.Command)
	token := server.Env[BridgeTokenEnv]
	assert.Len(t, token, 64)
	assert.Equal(t, "1", server.Env["KEPT"])

	stranger := dialStub(t, ws.socket, "not the token")
	assert.False(t, stranger.out.Scan(), "a stub without the token is closed")
	<-stranger.done

	one, two := dialStub(t, ws.socket, token), dialStub(t, ws.socket, token)
	c1, err := b.Accept(t.Context())
	require.NoError(t, err)
	c2, err := b.Accept(t.Context())
	require.NoError(t, err)
	_, err = io.WriteString(one.in, `{"from":"one"}`+"\n")
	require.NoError(t, err)
	_, err = io.WriteString(two.in, `{"from":"two"}`+"\n")
	require.NoError(t, err)
	got := map[string]io.ReadWriteCloser{}
	for _, c := range []io.ReadWriteCloser{c1, c2} {
		sc := bufio.NewScanner(c)
		require.True(t, sc.Scan())
		got[sc.Text()] = c
	}
	require.Len(t, got, 2)
	_, err = io.WriteString(got[`{"from":"two"}`], `{"to":`)
	require.NoError(t, err)
	_, err = io.WriteString(got[`{"from":"two"}`], `"two"}`+"\n")
	require.NoError(t, err)
	require.True(t, two.out.Scan())
	assert.JSONEq(t, `{"to":"two"}`, two.out.Text(), "a line reaches its own stub, whole")

	long := strings.Repeat("\x01", bridgeLine) // the longest line, at its longest escaped
	go func() { _, _ = io.WriteString(two.in, long+"\n") }()
	sc := bufio.NewScanner(got[`{"from":"two"}`])
	sc.Buffer(nil, bridgeLine+1)
	require.True(t, sc.Scan(), sc.Err())
	assert.Equal(t, long, sc.Text(), "the longest line passes whole")

	require.NoError(t, got[`{"from":"one"}`].Close())
	assert.False(t, one.out.Scan(), "the runner's end closes the stub's connection")
	require.NoError(t, <-one.done)

	require.NoError(t, b.Close())
	require.NoError(t, <-ws.served)
	assert.False(t, two.out.Scan(), "closing the bridge ends every connection")
	_, err = b.Accept(t.Context())
	assert.ErrorIs(t, err, net.ErrClosed)
}
