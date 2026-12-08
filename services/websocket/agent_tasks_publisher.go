// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package websocket

// PublishAgentTasks tells the users' pages that a task they may list changed state; the agents home asks for its list
// again, as the event carries nothing.
// PublishAgentActivity tells the users' Homes that a running task's latest tool changed.
func PublishAgentActivity(userIDs ...int64) {
	for _, id := range userIDs {
		publishUserEvent(id, func() []byte { return makeEventMessage(eventAgentActivity, "", nil) })
	}
}

func PublishAgentTasks(userIDs ...int64) {
	for _, id := range userIDs {
		publishUserEvent(id, func() []byte { return makeEventMessage(eventAgentTasks, "", nil) })
	}
}
