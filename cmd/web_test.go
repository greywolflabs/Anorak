// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package cmd

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"gitea.dev/modules/graceful"
	"gitea.dev/modules/setting"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const webPortTakenEnv = "ANORAK_TEST_WEB_PORT_TAKEN"

// serveOnTakenPort runs in TestWebExitsWhenPortTaken's child, beside a server that runs until shutdown as the SSH server does
func serveOnTakenPort(addr string) int {
	host, port, _ := net.SplitHostPort(addr)
	setting.Protocol, setting.HTTPAddr, setting.HTTPPort = setting.HTTP, host, port
	running := make(chan struct{})
	go graceful.GetManager().RunWithShutdownContext(func(ctx context.Context) {
		close(running)
		<-ctx.Done()
	})
	<-running
	if err := serveWeb(http.NotFoundHandler()); err != nil {
		fmt.Fprintln(os.Stderr, err) // the child's log has no writer
		return 1
	}
	return 0
}

func TestWebExitsWhenPortTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer taken.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	child := exec.CommandContext(ctx, os.Args[0])
	child.Env = append(os.Environ(), webPortTakenEnv+"="+taken.Addr().String())
	out, err := child.CombinedOutput()
	require.NoError(t, ctx.Err(), "web kept running on a taken port")
	var exitErr *exec.ExitError
	require.ErrorAs(t, err, &exitErr, "%s", out)
	assert.Equal(t, 1, exitErr.ExitCode())
	assert.Contains(t, string(out), "address already in use")
}
