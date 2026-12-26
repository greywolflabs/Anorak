// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner/acpinstall"
)

// PreviewBrowserCard is the host page's line on its preview browser (docs/anorak/agents.md, "What the host reports"):
// its state and who fixes it, the site's admin through an upgrade for the built-in host and people's containers, the
// host's own admins otherwise.
type PreviewBrowserCard struct {
	*agent.PreviewBrowserReport
	Pin     string // the version this server pins
	Older   bool   // a host that runs apps but doesn't report its preview browser: an older version
	Upgrade bool   // fixed by upgrading Anorak, not on the host itself
	// Libraries are the Debian and Ubuntu packages the preview browser needs, for a host without them.
	Libraries string
}

// AgentHostPreviewBrowser is the host page's preview browser line, and false for a host that runs no apps.
func AgentHostPreviewBrowser(host *anorak_model.AgentRunner) (*PreviewBrowserCard, bool) {
	report := host.Capabilities.PreviewBrowser
	if report == nil && !slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviews) {
		return nil, false
	}
	card := &PreviewBrowserCard{
		PreviewBrowserReport: report, Pin: acpinstall.PreviewBrowser.Version, Older: report == nil,
		Upgrade: PreviewBrowserFixedByUpgrade(host), Libraries: strings.Join(agent.PreviewBrowserPackages, " "),
	}
	return card, true
}

// PreviewBrowserFixedByUpgrade reports whether the site's admin fixes the host's preview browser by upgrading Anorak:
// the built-in host and people's containers; a machine's own admins fix theirs.
func PreviewBrowserFixedByUpgrade(host *anorak_model.AgentRunner) bool {
	return host.Builtin || host.Level == anorak_model.HostLevelPerson
}

// PreviewBrowserReady reports whether the host shows pictures.
func PreviewBrowserReady(host *anorak_model.AgentRunner) bool {
	return slices.Contains(host.Capabilities.Extensions, agent.ExtensionPreviewBrowser)
}
