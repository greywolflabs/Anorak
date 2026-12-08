// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package websocket

import "gitea.dev/modules/json"

const (
	eventAgentConnections = "agent-connections" // keep in sync with web_src/js/types.ts
	eventAgentTasks       = "agent-tasks"
	eventAgentActivity    = "agent-activity" // a running task's tool changed, which only Home shows
)

// EventTypeFor returns the type of a broker payload's event when it is meant for sessionID, otherwise "".
func EventTypeFor(brokerPayload []byte, sessionID string) string {
	var m struct {
		EventType string `json:"eventType"`
	}
	if json.Unmarshal(EventForSession(brokerPayload, sessionID), &m) != nil {
		return ""
	}
	return m.EventType
}

func IsLogoutFor(brokerPayload []byte, sessionID string) bool {
	return EventTypeFor(brokerPayload, sessionID) == eventLogout
}
