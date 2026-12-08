// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build anorak_saved_work_test

package runner

import "time"

// SetE2ETimings shortens how often the runner reports in and retries a save step, for the saved-work end-to-end test,
// and returns the restore.
func SetE2ETimings(heartbeat, saveRetry time.Duration) func() {
	oldBeat, oldRetry := heartbeatEvery, saveRetryEvery
	heartbeatEvery, saveRetryEvery = heartbeat, saveRetry
	return func() { heartbeatEvery, saveRetryEvery = oldBeat, oldRetry }
}
