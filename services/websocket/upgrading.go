// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package websocket

import "gitea.dev/services/pubsub"

const eventUpgrading = "upgrading" // keep in sync with web_src/js/types.ts

// UpgradingEvent says which release Anorak is upgrading to, empty when it isn't: every signed-in page's line.
func UpgradingEvent(version string) []byte {
	return makeEventMessage(eventUpgrading, "", struct {
		Version string `json:"version"`
	}{version})
}

// PublishUpgrading tells every open page, as each socket also listens to the site's topic.
func PublishUpgrading(version string) {
	if event := UpgradingEvent(version); event != nil {
		pubsub.DefaultBroker.Publish(pubsub.SiteTopic, event)
	}
}
