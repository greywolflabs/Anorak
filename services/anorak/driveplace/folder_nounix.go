// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package driveplace

import "os"

func withFds(_, _ *os.File, fn func(fromFd, toFd int) error) error { return fn(-1, -1) }

func isNoSpace(error) bool { return false }

func isReadOnly(error) bool { return false }

func isNotEmpty(error) bool { return false }
