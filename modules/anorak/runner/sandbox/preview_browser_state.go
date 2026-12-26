// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build linux || darwin

package sandbox

import (
	"sync"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/previewbrowser"
)

// previewBrowsers is the host's preview browsers (docs/anorak/agents.md, "The preview browser"): the last
// self-check's word on them, and the pictures open, nil while pictures are stopped.
type previewBrowsers struct {
	mu     sync.Mutex
	report *agent.PreviewBrowserReport
	open   *previewbrowser.Pictures
	cancel func()
}
