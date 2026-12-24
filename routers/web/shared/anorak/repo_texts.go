// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import "gitea.dev/services/context"

// repoTextNames are the texts of tasks that change several repos (docs/anorak/agents.md, "Added repos"), each under
// agents.repos.<name>: the prompt box's picker and lines, the task page's Repos card and its chat lines.
var repoTextNames = []string{
	"add", "add_title", "add_named", "filter", "picked_head", "add_head", "label_more_private", "label_more_open",
	"label_same", "vis_public", "vis_internal", "vis_private", "picker_failed", "preview_failed", "retry", "picker_empty", "picker_note",
	"blocked_not_available", "blocked_pipeline_task", "blocked_project_mode", "blocked_same_files", "why_no_push", "why_no_agents",
	"why_private_home_open", "why_archived", "why_mirror", "why_hidden", "why_fleet", "why_pipelines", "why_in_task",
	"why_too_many", "why_no_base", "why_collision", "why_other", "refused_head", "remove_it", "remove",
	"warn_private_head", "warn_private_body", "open_head", "open_body", "open_branch", "open_pull", "open_from_issue",
	"open_from_task", "edit", "name_label", "err_name_needed", "err_name_changed", "err_too_many", "err_exists",
	"err_private", "err_refused", "err_collision", "err_merge_running", "err_moved", "err_incomplete", "err_has_pull",
	"err_no_checkpoint", "menu", "remove_from_task", "cancel", "card_title", "card_count", "card_order", "home_tag",
	"drag", "ahead_behind", "merged_at", "merged", "mergeable", "conflict", "checks_success", "checks_pending",
	"checks_failure", "blocker_missing", "blocker_collision", "blocker_not_ready", "restore", "merge_all", "merge_rest",
	"running", "running_any", "finished", "wait_hidden", "wait_no_pull", "wait_closed", "wait_conflict", "wait_failed",
	"wait_checks", "stopped_after", "stopped_any", "stopped_merged", "stopped_merged_one", "stopped_next", "stopped_status",
	"stopped_status_not_mergeable", "stopped_status_checks", "reason_pr_changed", "reason_checks",
	"reason_not_mergeable", "reason_no_permission", "reason_merge_failed", "reason_other", "reason_short_pr_changed",
	"reason_short_checks", "reason_short_not_mergeable", "reason_short_no_permission", "reason_short_merge_failed",
	"ask_fix", "ask_fix_text", "line_added", "line_removed", "line_ordered_by", "line_ordered", "line_pr_opened",
	"line_pr_merged", "line_merge_started", "line_merge_stopped", "line_merge_finished", "line_unknown",
	"line_stopped_pr_changed", "line_stopped_checks", "line_stopped_not_mergeable", "line_stopped_no_permission",
	"line_stopped_merge_failed",
}

// AddRepoTexts adds the texts of tasks that change several repos to texts, as repos_<name>.
func AddRepoTexts(ctx *context.Context, texts map[string]string) {
	for _, name := range repoTextNames {
		texts["repos_"+name] = ctx.Locale.TrString("agents.repos." + name)
	}
}
