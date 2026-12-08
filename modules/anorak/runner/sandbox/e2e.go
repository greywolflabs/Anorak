// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build (anorak_saved_work_test || anorak_terminal_test) && linux

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"slices"

	"gitea.dev/modules/anorak/runner"
)

// e2eLauncherEnv makes an end-to-end test's binary run the launcher instead of its tests.
const e2eLauncherEnv = "ANORAK_SANDBOX_E2E_LAUNCHER"

// NewCurrentUserForE2E is a sandbox for an end-to-end test that runs as the current account: its launcher is the
// test binary itself, run again as RunE2ELauncher expects, and it skips the checks that the config is root's and the
// account in no extra group, which a test can't meet. It tests lifecycles, as a save's or a terminal's, not the
// boundary between accounts, which the sandbox's own tests cover.
// The returned restore puts the checks back, also when it fails.
func NewCurrentUserForE2E(configPath string) (*UnixUser, func(), error) {
	oldTrust, oldGroups := trustConfig, checkGroups
	restore := func() { trustConfig, checkGroups = oldTrust, oldGroups }
	trustConfig = func(string) error { return nil }
	checkGroups = func(*user.User) error { return nil }
	u, err := NewUnixUser(configPath)
	if err != nil {
		return nil, restore, err
	}
	u.launcher = func(ctx context.Context, _ string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^$", "--"}, args...)...) //nolint:forbidigo // the test binary as the launcher, as the sandbox's tests do
		cmd.Env = append(os.Environ(), e2eLauncherEnv+"=1")
		return cmd
	}
	return u, restore, nil
}

// HoldRemovalsForE2E calls hold at the start of every removal the record's kept word allows, before any lock, and
// returns the restore.
func HoldRemovalsForE2E(hold func(runner.InventoryEntry)) func() {
	old := beforeFinishRemoval
	beforeFinishRemoval = hold
	return func() { beforeFinishRemoval = old }
}

// RunE2ELauncher runs the launcher on the arguments after "--" and exits, when the test binary was started as one;
// otherwise it returns at once. An end-to-end test calls it before anything else runs.
func RunE2ELauncher() {
	if os.Getenv(e2eLauncherEnv) == "" {
		return
	}
	trustConfig = func(string) error { return nil }
	checkGroups = func(*user.User) error { return nil }
	reentry = func() ([]string, []string, error) { // tmux runs a window's launcher as this binary too
		exe, err := os.Executable()
		return []string{exe, "-test.run=^$", "--"}, []string{e2eLauncherEnv + "=1"}, err
	}
	err := Launch(context.Background(), os.Args[slices.Index(os.Args, "--")+1:], os.Stdin, os.Stdout)
	if exit, ok := errors.AsType[*ExitError](err); ok {
		os.Exit(exit.Code)
	}
	if err != nil {
		_, _ = os.Stderr.WriteString(err.Error() + "\n")
		os.Exit(2)
	}
	os.Exit(0)
}

// WatchMirrorDrainsForE2E calls watch after every drain of a mirror's save, saying whether it froze its tasks, and
// returns the restore.
func WatchMirrorDrainsForE2E(watch func(frozen bool)) func() {
	old := afterMirrorDrain
	afterMirrorDrain = watch
	return func() { afterMirrorDrain = old }
}
