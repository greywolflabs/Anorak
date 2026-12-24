// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package sandbox

import (
	"bufio"
	"io"
)

func (layout) appRun(*AdminConfig, string, int, *AppRunRequest, *bufio.Reader, io.Writer) error {
	return errUnsupported
}

func (layout) appForget(string) error { return errUnsupported }

func (layout) appOutput(string, io.Writer) error { return errUnsupported }
