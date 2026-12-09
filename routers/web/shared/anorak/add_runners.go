// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"runtime"

	"gitea.dev/modules/json"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/runners"
	"gitea.dev/services/context"
)

// addRunnersTexts are the Add runners form's texts, each actions.fleet.deploy.<name>
var addRunnersTexts = []string{
	"title", "fleet_in", "reading", "kind", "kind_running", "fresh_short", "stays_short", "new_kind", "preset_ubuntu",
	"preset_ubuntu_note", "preset_ubuntu_22_04", "preset_custom", "from", "labels", "labels_hint", "add_label", "remove",
	"how_many", "fewer", "more", "was", "up_to", "cpus", "memory", "each_runner", "stays_up", "stays_up_hint", "fresh",
	"fresh_hint", "count_only", "edit_on_fleet", "this_machine", "after_deploy", "limits_enforced", "limits_not",
	"cpus_short", "memory_short", "of_cpus", "of_gib", "clash", "remove_it", "remove_busy", "remove_idle", "also_takes",
	"also_takes_preset", "confirm_limits", "confirm_capacity", "new_repo", "protected_note", "replace_note",
	"more_settings", "reload", "cancel", "deploy_change", "deploy_one", "deploy_n", "stale", "deploying_one", "deploying_n",
	"checked", "protected_opened", "protected_merge", "close", "open_pull", "made_repo", "saved", "removed",
	"remove_failed", "apply_failed", "building", "starting", "ready_of", "first_start", "open_fleet",
}

// AddRunnersOff is why this machine can never run Add runners' runner containers, in the viewer's words, or ""
func AddRunnersOff(ctx *context.Context) string {
	if !errors.Is(runners.Check(), runners.ErrUnsupported) {
		return ""
	}
	return ctx.Locale.TrString(util.Iif(runtime.GOOS == "darwin", "actions.runners.add_runners_off_macos", "actions.runners.add_runners_off_systemd"))
}

// AddRunnersData is what a page that opens the Add runners form gives it: where it reads and deploys, and its texts
func AddRunnersData(ctx *context.Context) string {
	texts := make(map[string]string, len(addRunnersTexts))
	for _, name := range addRunnersTexts {
		texts[name] = ctx.Locale.TrString("actions.fleet.deploy." + name)
	}
	data, _ := json.Marshal(map[string]any{
		"link":       setting.AppSubURL + "/-/admin/actions/fleet/deploy",
		"fleet_link": setting.AppSubURL + "/-/admin/actions/fleet",
		"texts":      texts,
	})
	return string(data)
}
