// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package upgrade

import (
	"io/fs"
	"os"
)

func ownerIs(fs.FileInfo, int) bool { return false } // the helper runs on Linux, WSL2 and macOS only

func openNoFollow(string) (*os.File, error) { return nil, errUnsafe }
