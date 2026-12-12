// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestReadProcessTable checks what the darwin tree reads of a process on this Mac: its parent, user, group and start,
// its environment (another process of the same user), and the stopped and zombie states. It logs how long a read of
// the whole table takes.
func TestReadProcessTable(t *testing.T) {
	self, ok, err := procOf(os.Getpid())
	require.NoError(t, err)
	require.True(t, ok)
	child := exec.Command("/bin/sleep", "60")
	child.Env = []string{"PATH=/usr/bin:/bin", "ANORAK_TEST_MARK=x"}
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	require.NoError(t, child.Start())
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	pid := child.Process.Pid

	started := time.Now()
	procs, err := readTable()
	require.NoError(t, err)
	t.Logf("a read of the process table: %d processes in %v", len(procs), time.Since(started))
	find := func() procInfo {
		procs, _ := readTable()
		for _, p := range procs {
			if p.pid == pid {
				return p
			}
		}
		return procInfo{}
	}
	p := find()
	require.Equal(t, pid, p.pid, "the child is in the table")
	assert.Equal(t, os.Getpid(), p.ppid)
	assert.Equal(t, pid, p.pgid, "its own session and group")
	assert.Equal(t, os.Getuid(), p.uid)
	assert.GreaterOrEqual(t, p.start, self.start)
	assert.False(t, p.stopped)
	raw, err := readArgs(pid)
	require.NoError(t, err)
	env, err := procEnv(raw)
	require.NoError(t, err)
	assert.Contains(t, env, "ANORAK_TEST_MARK=x")

	require.NoError(t, syscall.Kill(pid, syscall.SIGSTOP))
	assert.Eventually(t, func() bool { return find().stopped }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, syscall.Kill(pid, syscall.SIGKILL))
	assert.Eventually(t, func() bool { return find().zombie }, 5*time.Second, 10*time.Millisecond, "not reaped until Wait")
}

func setTestProcRoot(string) {} // lsof reads the real table
