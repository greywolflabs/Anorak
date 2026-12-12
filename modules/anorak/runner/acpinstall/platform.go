// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package acpinstall

import (
	"path/filepath"
	"runtime"
)

// Platform is the ACP list's name for this host's kind of machine, as linux-x86_64 or darwin-aarch64, with -musl on a
// musl Linux; empty for one the list has no name for.
func Platform() string {
	musl := false
	if runtime.GOOS == "linux" {
		m, _ := filepath.Glob("/lib/ld-musl-*.so.1")
		musl = len(m) > 0
	}
	return platform(runtime.GOOS, runtime.GOARCH, musl)
}

func platform(goos, goarch string, musl bool) string {
	arch := map[string]string{"amd64": "x86_64", "arm64": "aarch64"}[goarch]
	if arch == "" || goos != "linux" && goos != "darwin" && goos != "windows" {
		return ""
	}
	p := goos + "-" + arch
	if musl && goos == "linux" {
		p += "-musl"
	}
	return p
}
