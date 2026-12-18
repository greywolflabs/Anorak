// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package driveplace

import (
	"errors"
	"os"
	"syscall"
)

// withFds runs fn with the descriptors of two open folders.
func withFds(from, to *os.File, fn func(fromFd, toFd int) error) error {
	fc, err := from.SyscallConn()
	if err != nil {
		return err
	}
	tc, err := to.SyscallConn()
	if err != nil {
		return err
	}
	var fnErr error
	if err := fc.Control(func(ffd uintptr) {
		if err := tc.Control(func(tfd uintptr) { fnErr = fn(int(ffd), int(tfd)) }); err != nil {
			fnErr = err
		}
	}); err != nil {
		return err
	}
	return fnErr
}

func isNoSpace(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func isReadOnly(err error) bool { return errors.Is(err, syscall.EROFS) }

func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST)
}
