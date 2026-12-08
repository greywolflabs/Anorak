// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package runner

import (
	"fmt"
	"os"
	"syscall"
)

// checkPrivate requires a file or directory to belong to the runner's own OS user and to be closed to everyone else,
// since it holds the runner's token or a lease's.
func checkPrivate(path string, fi os.FileInfo) error {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Getuid() {
		return fmt.Errorf("%s belongs to another user", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s must be readable by its owner only: chmod go-rwx it", path)
	}
	return nil
}
