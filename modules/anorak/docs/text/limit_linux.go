// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package text

import (
	"os"
	"runtime/debug"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// limitMemory caps the address space at what the process maps now plus limit, as a Go binary maps a lot before it
// allocates anything; past it, allocations fail and the runtime exits with "out of memory".
func limitMemory(limit int64) error {
	debug.SetMemoryLimit(limit)
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	pages, err := strconv.ParseUint(strings.Fields(string(statm))[0], 10, 64)
	if err != nil {
		return err
	}
	size := pages*uint64(os.Getpagesize()) + uint64(limit)
	return unix.Setrlimit(unix.RLIMIT_AS, &unix.Rlimit{Cur: size, Max: size})
}
