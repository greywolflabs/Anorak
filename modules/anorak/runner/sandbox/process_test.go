// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// superviseTestEnv makes the test binary one of TestSuperviseTree's helpers instead of running tests: checked in init,
// before Linux's TestMain, so neither it nor a test runs in a helper.
const superviseTestEnv = "ANORAK_SUPERVISE_TEST"

func init() {
	if role := os.Getenv(superviseTestEnv); role != "" {
		os.Exit(superviseHelper(role, os.Args[1:]))
	}
}

// superviseHelper is a launcher, holding an execution in a folder while it supervises a script as exec does
// ("launcher" with the folder, the execution, the runner's PID and the script); a process that starts an escapee in
// a session of its own, with its environment kept or cleared, says its PID once it is in place, and lingers a while
// before it exits, orphaning it ("fork:keep|clear:<duration>"); or the escapee, which ignores SIGTERM and runs until
// killed ("escapee").
func superviseHelper(role string, args []string) int {
	switch kind, rest, _ := strings.Cut(role, ":"); kind {
	case "launcher":
		runnerPID, _ := strconv.Atoi(args[2])
		stop := stopSignals()
		release, err := layout{root: args[0]}.holdExecution(args[1])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		cmd := exec.Command("/bin/sh", "-c", args[3], os.Args[0])
		cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = []string{"PATH=" + os.Getenv("PATH")}, os.Stdin, os.Stdout, os.Stderr
		code, err := superviseWith(cmd, runnerPID, superviseOpts{stop: stop})
		release()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		return code
	case "fork":
		keep, linger, _ := strings.Cut(rest, ":")
		d, _ := time.ParseDuration(linger)
		cmd := exec.Command(os.Args[0])
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		cmd.Env = []string{superviseTestEnv + "=escapee"}
		if keep == "keep" {
			cmd.Env = append(os.Environ(), cmd.Env...) // the later one wins
		}
		out, err := cmd.StdoutPipe()
		if err == nil {
			err = cmd.Start()
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		fmt.Print(line)
		time.Sleep(d)
		return 0
	case "escapee":
		signal.Ignore(syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT)
		fmt.Println(os.Getpid())
		for {
			time.Sleep(time.Hour)
		}
	}
	return 2
}

// TestSuperviseTree ends a supervised program with every process it started, also one that left its session and
// ignores SIGTERM, before the execution's lock says done: when the launcher is stopped, when the runner goes, and when
// the program ends by itself (once the test closes its input) after an escapee was orphaned at once with its
// environment kept, or after the launcher could see one with its environment cleared. Linux's subreaper inherits them;
// macOS follows them by parent and by the tag.
func TestSuperviseTree(t *testing.T) {
	gone := func(pid int) bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }
	for name, c := range map[string]struct {
		script  string
		trigger func(launcher, runner *exec.Cmd)
	}{
		"Stopped": {
			script:  superviseTestEnv + `=fork:keep:10s "$0" & exec sleep 300`,
			trigger: func(launcher, _ *exec.Cmd) { _ = launcher.Process.Signal(syscall.SIGTERM) },
		},
		"RunnerGone": {
			script:  superviseTestEnv + `=fork:keep:10s "$0" & exec sleep 300`,
			trigger: func(_, runner *exec.Cmd) { _ = runner.Process.Kill() },
		},
		"TaggedOrphan":       {script: superviseTestEnv + `=fork:keep:0s "$0"; read x`},
		"ClearedEnvironment": {script: superviseTestEnv + `=fork:clear:1s "$0"; read x`},
	} {
		t.Run(name, func(t *testing.T) {
			runner := exec.Command("sleep", "300")
			require.NoError(t, runner.Start())
			t.Cleanup(func() { _ = runner.Process.Kill(); _ = runner.Wait() })
			dir, id := t.TempDir(), make([]byte, 16)
			_, _ = rand.Read(id)
			execID := hex.EncodeToString(id)
			launcher := exec.Command(os.Args[0], dir, execID, strconv.Itoa(runner.Process.Pid), c.script)
			launcher.Env, launcher.Stderr = append(os.Environ(), superviseTestEnv+"=launcher"), os.Stderr
			stdin, err := launcher.StdinPipe()
			require.NoError(t, err)
			stdout, err := launcher.StdoutPipe()
			require.NoError(t, err)
			require.NoError(t, launcher.Start())
			line, err := bufio.NewReader(stdout).ReadString('\n')
			require.NoError(t, err)
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			require.NoError(t, err)
			t.Cleanup(func() { _ = syscall.Kill(pid, syscall.SIGKILL) })
			require.False(t, gone(pid))
			l := layout{root: dir}
			resp, err := l.probe([]string{execID})
			require.NoError(t, err)
			assert.True(t, resp.Running, "held while the escapee lives")

			if c.trigger != nil {
				c.trigger(launcher, runner)
			}
			_ = stdin.Close()
			_ = launcher.Wait()
			assert.Eventually(t, func() bool { return gone(pid) }, 5*time.Second, 10*time.Millisecond, "ended before the lock let go")
			resp, err = l.probe([]string{execID})
			require.NoError(t, err)
			assert.Equal(t, ProbeResponse{}, *resp, "done")
		})
	}
}
