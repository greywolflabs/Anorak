// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package acpinstall

import (
	"fmt"
	"os"
	"syscall"
)

// lockShared holds the file's shared lock until the function it answers runs; a read-only open is enough.
func lockShared(path string) (func(), error) { return lock(path, syscall.LOCK_SH) }

// lockExclusive takes the file's exclusive lock, or fails at once while anyone holds it.
func lockExclusive(path string) (func(), error) { return lock(path, syscall.LOCK_EX|syscall.LOCK_NB) }

func lock(path string, how int) (func(), error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	return func() { f.Close() }, nil
}
