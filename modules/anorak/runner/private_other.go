// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package runner

import "os"

// checkPrivate has nothing to check where file modes don't keep other users out; the runner's sandbox needs Linux.
func checkPrivate(string, os.FileInfo) error { return nil }
