// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"net/http"
	"time"
)

// SetTimings shortens the lease timings for a test and returns the restore.
func SetTimings(ttl, renew, approval, margin time.Duration) func() {
	old := []time.Duration{leaseTTL, RenewEvery, approvalRenew, renewMargin}
	leaseTTL, RenewEvery, approvalRenew, renewMargin = ttl, renew, approval, margin
	return func() { leaseTTL, RenewEvery, approvalRenew, renewMargin = old[0], old[1], old[2], old[3] }
}

// SetHeartbeat shortens how often the runner reports in, and returns the restore.
func SetHeartbeat(every time.Duration) func() {
	old := heartbeatEvery
	heartbeatEvery = every
	return func() { heartbeatEvery = old }
}

// SetSaveTimeouts shortens the bounds on save calls and uploads, and returns the restore.
func SetSaveTimeouts(call, upload time.Duration) func() {
	oldCall, oldUpload := saveCallTimeout, saveUploadTimeout
	saveCallTimeout, saveUploadTimeout = call, upload
	return func() { saveCallTimeout, saveUploadTimeout = oldCall, oldUpload }
}

// SetSaveTransport sends a client's save calls through rt.
func SetSaveTransport(c *Client, rt http.RoundTripper) { c.saves.Transport = rt }

// SetTurnSaveTimings shortens the waits between a same-files save's tries, and returns the restore.
func SetTurnSaveTimings(retry, buildIn time.Duration) func() {
	oldRetry, oldBuildIn := turnSaveRetry, turnSaveBuildIn
	turnSaveRetry, turnSaveBuildIn = retry, buildIn
	return func() { turnSaveRetry, turnSaveBuildIn = oldRetry, oldBuildIn }
}

func SetConnectionCheck(every time.Duration) func() {
	old := connectionCheckEvery
	connectionCheckEvery = every
	return func() { connectionCheckEvery = old }
}

// SignInEnded ends the person's sign-in terminal for the engine, as when one closes.
func SignInEnded(r *Runner, person int64, engine string) {
	r.signInEnded(connKey{person: person, engine: engine})
}
