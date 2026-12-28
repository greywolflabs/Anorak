// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"context"

	"gitea.dev/modules/system"
)

// Forget drops the last ask, the kept results and the line, for the e2e harness's reset between its runs.
func Forget(ctx context.Context) error {
	askMu.Lock()
	defer askMu.Unlock()
	if err := system.AppState.Set(ctx, &AskState{}); err != nil {
		return err
	}
	keepMu.Lock()
	defer keepMu.Unlock()
	if err := system.AppState.Set(ctx, &KeptResults{}); err != nil {
		return err
	}
	setUpgrading("")
	return nil
}
