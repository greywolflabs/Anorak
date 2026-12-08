// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !windows

package text

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"time"
)

// limitMemory can only watch the Go heap where the OS has no per-process limit to set (macOS): the process exits once
// the heap passes limit, which a single huge allocation can overshoot.
func limitMemory(limit int64) error {
	debug.SetMemoryLimit(limit)
	go func() {
		var m runtime.MemStats
		for range time.Tick(200 * time.Millisecond) {
			if runtime.ReadMemStats(&m); m.HeapAlloc > uint64(limit) {
				fmt.Fprintln(os.Stderr, "out of memory: the heap passed", limit, "bytes")
				os.Exit(exitMemory)
			}
		}
	}()
	return nil
}
