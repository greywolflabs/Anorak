// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package acpinstall

import "errors"

var errNoLocks = errors.New("agents from the ACP list run on Linux and macOS hosts only")

func lockShared(string) (func(), error) { return nil, errNoLocks }

func lockExclusive(string) (func(), error) { return nil, errNoLocks }
