// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

// Package upgrade is the server's side of the upgrade helper (docs/anorak/install.md "The upgrade helper"): whether
// the Upgrade button works here, the request an admin's click writes, and what the helper reports back.
package upgrade

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The helper's paths, as tools/install.sh sets them up; tests and the e2e harness point them elsewhere.
var (
	Base       = "/var/lib/anorak-upgrade"
	SourceFile = "/etc/anorak/install-source"
	BaseOwner  = 0 // root
)

// Where the install came from (install-source), as the install script records it.
const (
	SourceRelease = "release"
	SourceToken   = "token"
	SourceLocal   = "local"
	SourceUnknown = "unknown"
)

func requestsDir() string { return filepath.Join(Base, "requests") }
func statusDir() string   { return filepath.Join(Base, "status") }

// Source is where the install came from; unknown for an install from before, or one the script didn't set up.
func Source() string {
	data, err := readCapped(SourceFile, 64)
	if err != nil {
		return SourceUnknown
	}
	switch s := strings.TrimSpace(string(data)); s {
	case SourceRelease, SourceToken, SourceLocal:
		return s
	}
	return SourceUnknown
}

// ButtonWorks reports whether this server can be upgraded by the button (rule 4): installed from production's
// release by its own install.sh, which set the helper up.
func ButtonWorks() bool {
	return Source() == SourceRelease && HelperReady()
}

// HelperReady reports a helper folder as the install script leaves it: Base root's, requests/ the server's account's,
// neither a link nor writable by anyone else.
func HelperReady() bool {
	root, err := openRequests()
	if err != nil {
		return false
	}
	_ = root.Close()
	return true
}

var errUnsafe = errors.New("the upgrade helper's folder isn't as the install script leaves it")

// openRequests opens requests/ after checking it and Base, and checks the folder opened is the one checked, so
// what is made or removed through it stays inside it.
func openRequests() (*os.Root, error) {
	if !ownedDir(Base, BaseOwner) {
		return nil, errUnsafe
	}
	checked, err := os.Lstat(requestsDir())
	if err != nil || !ownedInfo(checked, os.Getuid()) {
		return nil, errUnsafe
	}
	root, err := os.OpenRoot(requestsDir())
	if err != nil {
		return nil, errUnsafe
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(checked, opened) {
		_ = root.Close()
		return nil, errUnsafe
	}
	return root, nil
}

func ownedDir(path string, uid int) bool {
	fi, err := os.Lstat(path)
	return err == nil && ownedInfo(fi, uid)
}

func ownedInfo(fi fs.FileInfo, uid int) bool {
	return fi.IsDir() && fi.Mode()&fs.ModeSymlink == 0 && fi.Mode().Perm()&0o022 == 0 && ownerIs(fi, uid)
}

// readCapped reads a plain file, never through a link, refusing one larger than max.
func readCapped(path string, maxBytes int64) ([]byte, error) {
	f, err := openNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Size() > maxBytes {
		return nil, errUnsafe
	}
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

// keyValues reads key=value lines; a later key replaces an earlier one, a line without = is skipped.
func keyValues(data []byte) map[string]string {
	kv := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			kv[k] = v
		}
	}
	return kv
}

func unix(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}
