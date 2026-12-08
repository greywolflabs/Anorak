// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package websocket

// PublishAgentConnections tells the user's pages that one of their engine sign-ins changed; the page asks for the
// current state, so the event carries none.
func PublishAgentConnections(userID int64) {
	publishUserEvent(userID, func() []byte { return makeEventMessage(eventAgentConnections, "", nil) })
}
