// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build !linux && !darwin

package sandbox

import (
	"sync"

	"gitea.dev/modules/anorak/agent"
)

// previewBrowsers is the host's preview browsers, none on a system with no box.
type previewBrowsers struct {
	mu     sync.Mutex
	report *agent.PreviewBrowserReport
}

// PreviewBrowserReport is nil: a system with no box has no preview browser.
func (u *UnixUser) PreviewBrowserReport() *agent.PreviewBrowserReport {
	u.pictures.mu.Lock()
	defer u.pictures.mu.Unlock()
	return u.pictures.report
}

func (u *UnixUser) checkPictures() {}
