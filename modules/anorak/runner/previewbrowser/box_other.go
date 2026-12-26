// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux

package previewbrowser

import (
	"context"
	"errors"
	"io"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// RunBox says the system has no box: macOS waits for its Seatbelt profile to be proved on a Mac (decision 4 of
// issue 1617), and other systems have no preview browser.
func RunBox(_ context.Context, _ string, _ *BoxRequest, _ io.Reader, stdout io.Writer) error {
	return json.NewEncoder(stdout).Encode(BoxResult{Ended: true, State: agent.PreviewBrowserUnsupported})
}

// RunGate has nothing to do outside Linux's box.
func RunGate(int, string, []string) error {
	return errors.New("the preview browser's box is Linux's")
}

// SetupBox does nothing where the box is unsupported.
func SetupBox(context.Context, string, []string) error { return nil }
