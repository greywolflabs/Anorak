// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !unix

package sandbox

import "errors"

func (c *AdminConfig) useACPAgent(string, string, string) (func(), error) {
	return nil, errors.New("agents from the ACP list run on Linux and macOS hosts only")
}
