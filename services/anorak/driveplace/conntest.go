// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
)

// TestResult is what a connection test found. Err is the sorted error that stopped it: when Reached is false, the
// share couldn't be opened or listed; when only CanWrite is false, Anorak couldn't make a file there.
type TestResult struct {
	Reached  bool
	Files    int
	Folders  int
	Free     int64 // -1 when the share won't say
	CanWrite bool
	Err      error

	FileSystem string // a folder on the server's network file system: FileSystemNFS, FileSystemSMB or ""
}

// File systems a folder on the server can be a mounted share of.
const (
	FileSystemNFS = "nfs"
	FileSystemSMB = "smb"
)

// Test lists the top folder, reads the free space and makes and removes a .anorak-test- file with CreateOnly, which
// catches a share Anorak can't write to and a folder that can't make files safely. It never opens, changes or removes
// a file that was there before.
func Test(ctx context.Context, p Place) TestResult {
	list, err := p.List(ctx, "")
	if err != nil {
		return TestResult{Free: -1, Err: err}
	}
	r := TestResult{Reached: true}
	if fs, ok := p.(interface{ FileSystem() string }); ok {
		r.FileSystem = fs.FileSystem()
	}
	for _, e := range list {
		switch e.Kind {
		case KindFile:
			r.Files++
		case KindDir:
			r.Folders++
		}
	}
	if r.Free, err = p.Free(ctx); err != nil {
		r.Free = -1
	}
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	name := ".anorak-test-" + hex.EncodeToString(b)
	e, err := p.Write(ctx, name, strings.NewReader(""), 0, CreateOnly, nil)
	if err != nil {
		r.Err = err
		return r
	}
	if err := p.Remove(ctx, name, &e.Token); err != nil {
		r.Err = err
		return r
	}
	r.CanWrite = true
	return r
}
