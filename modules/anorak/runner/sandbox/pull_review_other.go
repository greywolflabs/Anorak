// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package sandbox

func keepCodexLogin(_, _ string) error { return nil }
