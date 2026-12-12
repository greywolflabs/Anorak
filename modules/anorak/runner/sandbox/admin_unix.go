// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build unix

package sandbox

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// rootOwned requires the file, and the directory it is in, to belong to root and be writable by no one else.
func rootOwned(path string) error {
	for _, p := range []string{path, filepath.Dir(path)} {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s must belong to root and be writable by root only", p)
		}
	}
	return nil
}

// rootOnlyChain requires the path and every directory above it to belong to root and be writable by no one else.
func rootOnlyChain(path string) error {
	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != 0 || fi.Mode().Perm()&0o022 != 0 || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s must belong to root and be writable by root only", p)
		}
		if filepath.Dir(p) == p {
			return nil
		}
	}
}

// ownedBy refuses a path that is a symlink or belongs to another uid, so an operation for an OS user the config no
// longer maps acts only on that account's own folders.
func ownedBy(uid int, paths ...string) error {
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			return err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok || int(st.Uid) != uid || fi.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s must belong to uid %d and not be a symlink", errNotOwned, p, uid)
		}
	}
	return nil
}

// freeBytes is the space an unprivileged process may still write on the filesystem holding dir.
func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return asInt64(st.Bavail) * asInt64(st.Bsize), nil
}

// asInt64 takes a Statfs_t field, whose integer type differs per platform; block counts and sizes fit an int64.
func asInt64[T ~int32 | ~uint32 | ~int64 | ~uint64](v T) int64 { return int64(v) }

// sameFilesystem reports whether a and b are on one filesystem, so space taken on one is taken on the other.
func sameFilesystem(a, b string) (bool, error) {
	var sa, sb syscall.Stat_t
	if err := syscall.Stat(a, &sa); err != nil {
		return false, err
	}
	if err := syscall.Stat(b, &sb); err != nil {
		return false, err
	}
	return sa.Dev == sb.Dev, nil
}

const openNonBlock = syscall.O_NONBLOCK // a FIFO swapped in never blocks the read
