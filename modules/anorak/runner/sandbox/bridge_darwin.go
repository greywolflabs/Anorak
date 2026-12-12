// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"errors"
	"net"

	"golang.org/x/sys/unix"
)

// peerPID is the process at the other end of a unix socket connection, as the kernel saw it connect.
func peerPID(c *net.UnixConn) (int, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid int
	var pidErr error
	if err := raw.Control(func(fd uintptr) { pid, pidErr = unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID) }); err != nil {
		return 0, err
	}
	return pid, pidErr
}

// parentOf is a process's parent, and when it started, in microseconds.
func parentOf(pid int) (int, int64, error) {
	p, alive, err := procOf(pid)
	switch {
	case err != nil:
		return 0, 0, err
	case !alive:
		return 0, 0, errors.New("the process is gone")
	}
	return p.ppid, p.start, nil
}
