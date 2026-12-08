// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"

	"gitea.dev/services/context"
)

// terminalTexts are the states and controls of the terminal component, web_src/js/components/AgentTerminal.vue.
var terminalTexts = []string{
	"connecting", "preparing", "connected", "reconnecting", "interrupted", "ended", "reset", "overflow", "failed",
	"signed_out", "denied", "no_host", "no_own_host", "unsupported", "unmapped", "no_workspace", "offline", "busy", "timeout", "broken",
	"wrong_address", "reconnect", "sign_in", "input", "leave_hint", "code", "copy_code", "copy_code_label", "open_link", "open_root_url",
}

// TerminalTexts are the terminal component's texts, each under agents.terminal.<name>, but those named in own, which
// are under prefix<name>.
func TerminalTexts(ctx *context.Context, prefix string, own ...string) map[string]string {
	texts := make(map[string]string, len(terminalTexts))
	for _, name := range terminalTexts {
		key := "agents.terminal." + name
		if slices.Contains(own, name) {
			key = prefix + name
		}
		texts[name] = ctx.Locale.TrString(key)
	}
	return texts
}
