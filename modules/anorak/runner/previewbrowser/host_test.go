// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux

package previewbrowser

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"

	"gitea.dev/modules/json"

	"github.com/stretchr/testify/require"
)

// The host test runs the real preview browser: ANORAK_TEST_PREVIEW_BROWSER names its program, as
// `agent-runner preview-browser-setup` prints it, and ANORAK_TEST_PREVIEW_VERSION the version it is. The test binary
// stands in for the launcher and for the gate inside the box.
const (
	envProgram  = "ANORAK_TEST_PREVIEW_BROWSER"
	envVersion  = "ANORAK_TEST_PREVIEW_VERSION"
	envLauncher = "ANORAK_TEST_PREVIEW_LAUNCHER"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 3 && os.Args[1] == "agent-runner" && os.Args[2] == "preview-gate" {
		slots, _ := strconv.Atoi(os.Args[4])
		if err := RunGate(slots, os.Args[6], os.Args[7:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if program := os.Getenv(envLauncher); program != "" {
		in := bufio.NewReader(os.Stdin)
		line, err := in.ReadBytes('\n')
		var req BoxRequest
		if err == nil {
			err = json.Unmarshal(line, &req)
		}
		if err == nil {
			err = RunBox(context.Background(), program, &req, in, os.Stdout)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// testLaunch starts the test binary as the launcher, as the account the test runs as.
func testLaunch(t *testing.T) (Launch, string) {
	program := os.Getenv(envProgram)
	if program == "" {
		t.Skip(envProgram + " names no preview browser: the host test runs where one is set up")
	}
	return func(ctx context.Context) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
		cmd.Env = append(os.Environ(), envLauncher+"="+program)
		cmd.Stderr = os.Stderr
		return cmd
	}, os.Getenv(envVersion)
}

func TestPreviewBrowserHostCheck(t *testing.T) {
	launch, version := testLaunch(t)
	got, err := Check(t.Context(), launch, os.Getuid(), version)
	require.NoError(t, err)
	require.Equal(t, version, got)
}
