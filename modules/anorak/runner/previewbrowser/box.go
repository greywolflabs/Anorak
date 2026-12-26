// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package previewbrowser

import (
	"strconv"

	"gitea.dev/modules/anorak/agent"
)

// BoxRequest is what the host asks a person's launcher for: one box with its preview browser, handed over on the
// host's socket.
type BoxRequest struct {
	Handover string `json:"handover"`
	Token    string `json:"token"`
	Slots    int    `json:"slots"`
}

// BoxResult is the launcher's word on its box, one JSON line each: Handed once the host has its way out, then Ended
// with why, as a reason the host reports.
type BoxResult struct {
	Handed bool                      `json:"handed,omitzero"`
	Ended  bool                      `json:"ended,omitzero"`
	State  agent.PreviewBrowserState `json:"state,omitzero"`
	Detail string                    `json:"detail,omitzero"`
}

// Flags are the preview browser's, besides the proxy the gate adds (docs/anorak/agents.md, "The preview browser"):
// DevTools over a pipe, a profile of its own, and nothing that calls Google or anyone else by itself. Never
// --no-sandbox.
func Flags(profile string) []string {
	return []string{
		"--remote-debugging-pipe",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-sync",
		"--disable-component-update",
		"--disable-background-networking",
		"--disable-default-apps",
		"--disable-domain-reliability",
		"--disable-client-side-phishing-detection",
		"--disable-breakpad",
		"--disable-crash-reporter",
		"--disable-field-trial-config",
		"--no-pings",
		"--disable-quic",
		"--safebrowsing-disable-auto-update",
		"--disable-features=OptimizationHints,MediaRouter,Translate,AutofillServerCommunication,CertificateTransparencyComponentUpdater,InterestFeedContentSuggestions,NetworkTimeServiceQuerying",
		"--force-webrtc-ip-handling-policy=disable_non_proxied_udp",
		"--mute-audio",
		"--hide-scrollbars",
		"--force-device-scale-factor=" + strconv.Itoa(agent.MaxPictureRatio), // else the screencast ignores a tab's emulated ratio and sends CSS pixels
	}
}
