// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"bytes"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

// openPTY opens a pseudo-terminal of rows by cols: its master, non-blocking so that closing it ends a read or write
// in progress, and its slave, which the program the launcher starts takes as its controlling terminal. These are
// libSystem's posix_openpt, grantpt, unlockpt and ptsname, without cgo.
func openPTY(rows, cols uint16) (master, slave *os.File, err error) {
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte // what TIOCPTYGNAME fills, the slave's path
	err = unix.IoctlSetInt(fd, unix.TIOCPTYGRANT, 0)
	if err == nil {
		err = unix.IoctlSetInt(fd, unix.TIOCPTYUNLK, 0)
	}
	if err == nil {
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name[0]))); errno != 0 { //nolint:staticcheck // x/sys has no libSystem call for an ioctl that fills a buffer
			err = errno
		}
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, nil, err
	}
	master = os.NewFile(uintptr(fd), "ptmx")
	path, _, _ := bytes.Cut(name[:], []byte{0})
	if slave, err = os.OpenFile(string(path), os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0); err != nil {
		master.Close()
		return nil, nil, err
	}
	// macOS refuses a size, ENOTTY, until the slave is open; fd, as master.Fd() would make the master blocking
	if err = unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}); err != nil {
		slave.Close()
		master.Close()
		return nil, nil, err
	}
	return master, slave, nil
}
