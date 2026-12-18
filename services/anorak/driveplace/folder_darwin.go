// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

func renameNoReplaceAt(fromFd int, from string, toFd int, to string) error {
	err := unix.RenameatxNp(fromFd, from, toFd, to, unix.RENAME_EXCL)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOTSUP) {
		return errNoRenameNoReplace
	} else if err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func fileToken(fi fs.FileInfo) Token {
	t := Token{Size: fi.Size(), ModTimeNs: fi.ModTime().UnixNano()}
	if fi.IsDir() {
		t.Size = 0
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		t.ChangeTimeNs = st.Ctimespec.Nano()
		t.FileID = strconv.FormatInt(int64(st.Dev), 10) + ":" + strconv.FormatUint(st.Ino, 10)
	}
	return t
}

func freeSpace(dir string) int64 {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// fileSystem names the network file system dir is on, "" for any other.
func fileSystem(dir string) string {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return ""
	}
	switch unix.ByteSliceToString(st.Fstypename[:]) {
	case "nfs":
		return FileSystemNFS
	case "smbfs":
		return FileSystemSMB
	}
	return ""
}
