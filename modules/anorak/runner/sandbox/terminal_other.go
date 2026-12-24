// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package sandbox

import (
	"bufio"
	"context"
	"io"
)

func (layout) terminalServer(context.Context, *AdminConfig, string, int, *bufio.Reader, io.Writer) error {
	return errUnsupported
}

func (layout) terminalEnsure(context.Context, *AdminConfig, string, string, int64, int64, string, string, int) (*TerminalEnsureResponse, error) {
	return nil, errUnsupported
}

func (layout) terminalWindow(*AdminConfig, string, int64, string, string, int) error {
	return errUnsupported
}

func (layout) terminalClose(context.Context, *AdminConfig, string, int64, string, string, bool) (*TerminalCloseResponse, error) {
	return nil, errUnsupported
}

func (layout) terminalAttach(context.Context, *AdminConfig, string, int64, string, string, int, int, io.Reader, io.Writer) error {
	return errUnsupported
}

func (layout) engineLogin(*AdminConfig, string, int, []string, int, int, io.Reader, io.Writer) error {
	return errUnsupported
}
