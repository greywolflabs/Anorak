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
	err := unix.Renameat2(fromFd, from, toFd, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.ENOTSUP) {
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
		t.ChangeTimeNs = st.Ctim.Nano()
		t.FileID = strconv.FormatUint(st.Dev, 10) + ":" + strconv.FormatUint(st.Ino, 10)
	}
	return t
}

func freeSpace(dir string) int64 {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return -1
	}
	return int64(st.Bavail) * st.Bsize
}

// fileSystem names the network file system dir is on, "" for any other.
func fileSystem(dir string) string {
	var st unix.Statfs_t
	if unix.Statfs(dir, &st) != nil {
		return ""
	}
	return fileSystemOf(uint32(st.Type)) //nolint:gosec // statfs f_type magics fit 32 bits
}

func fileSystemOf(magic uint32) string {
	switch magic {
	case unix.NFS_SUPER_MAGIC:
		return FileSystemNFS
	case unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.SMB_SUPER_MAGIC:
		return FileSystemSMB
	}
	return ""
}
