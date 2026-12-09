// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestOpenPTY opens a pseudo-terminal that a program in a session of its own takes as its controlling terminal: it has
// the size asked for and follows a resize, carries what is typed and shown, and a read on the master ends once the
// program exits, or once the master is closed, as Go's poller has it.
func TestOpenPTY(t *testing.T) {
	master, slave, err := openPTY(24, 80)
	require.NoError(t, err)
	defer master.Close()
	cmd := exec.Command("/bin/sh", "-c", `stty size; read line; echo "got:$line"; stty size`)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
	err = cmd.Start()
	slave.Close()
	require.NoError(t, err)
	t.Cleanup(func() { _ = cmd.Process.Kill() })

	require.NoError(t, master.SetReadDeadline(time.Now().Add(10*time.Second)))
	var seen strings.Builder
	buf := make([]byte, 1024)
	read := func(want string) {
		t.Helper()
		for !strings.Contains(seen.String(), want) {
			n, err := master.Read(buf)
			require.NoError(t, err, "before %q showed: %q", want, seen.String())
			seen.Write(buf[:n])
		}
	}
	read("24 80")
	require.NoError(t, resizePTY(master, 30, 100))
	_, err = master.WriteString("hi\n")
	require.NoError(t, err)
	read("got:hi")
	read("30 100")
	require.NoError(t, cmd.Wait())
	for err == nil {
		_, err = master.Read(buf)
	}
	require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "the program's exit ends a read")

	other, otherSlave, err := openPTY(24, 80)
	require.NoError(t, err)
	defer otherSlave.Close()
	done := make(chan error, 1)
	go func() {
		_, err := other.Read(make([]byte, 16))
		done <- err
	}()
	select {
	case err := <-done:
		require.FailNow(t, "a read with nothing to read returned", "%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, other.Close())
	select {
	case err := <-done:
		require.ErrorIs(t, err, os.ErrClosed)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "closing the master didn't end its read")
	}
}
