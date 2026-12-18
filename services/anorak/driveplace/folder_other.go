// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package driveplace

import "io/fs"

func renameNoReplaceAt(int, string, int, string) error { return errNoRenameNoReplace }

func fileToken(fi fs.FileInfo) Token {
	if fi.IsDir() {
		return Token{ModTimeNs: fi.ModTime().UnixNano()}
	}
	return Token{Size: fi.Size(), ModTimeNs: fi.ModTime().UnixNano()}
}

func freeSpace(string) int64 { return -1 }

func fileSystem(string) string { return "" }
