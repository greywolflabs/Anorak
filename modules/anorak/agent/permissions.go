// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import "strconv"

// PermissionAnswer is a driver's answer for one group of what agents may do (docs/anorak/agents.md, "What agents may
// do"): Do it, Ask me or Never.
type PermissionAnswer string

const (
	PermissionDo    PermissionAnswer = "do"
	PermissionAsk   PermissionAnswer = "ask"
	PermissionNever PermissionAnswer = "never"
)

func (a PermissionAnswer) Valid() bool {
	return a == PermissionDo || a == PermissionAsk || a == PermissionNever
}

// The groups' keys.
const (
	GroupCommands     = "commands"
	GroupEveryday     = "everyday"
	GroupPipelines    = "pipelines"
	GroupDrive        = "drive"
	GroupConnections  = "connections"
	GroupRepoSettings = "repo_settings"
	GroupAccess       = "access"
	GroupSecrets      = "secrets"
	GroupDelete       = "delete"
	GroupSiteAdmin    = "site_admin"
)

type PermissionGroup struct {
	Key   string
	Name  string
	Start PermissionAnswer
	Risky bool // only marks the row in the settings box
}

// PermissionGroups are the groups in the order the settings box shows them, each with its starting setting.
var PermissionGroups = []PermissionGroup{
	{GroupCommands, "Run commands and edit files in the task's copy", PermissionAsk, false},
	{GroupEveryday, "Everyday work", PermissionDo, false},
	{GroupPipelines, "Pipelines and Actions", PermissionAsk, false},
	{GroupDrive, "Drive and artifacts", PermissionDo, false},
	{GroupConnections, "Your connected services", PermissionAsk, true},
	{GroupRepoSettings, "Repository settings", PermissionAsk, true},
	{GroupAccess, "People and access", PermissionAsk, true},
	{GroupSecrets, "Secrets and variables", PermissionAsk, true},
	{GroupDelete, "Delete and move", PermissionAsk, true},
	{GroupSiteAdmin, "Site administration", PermissionNever, true},
}

// PermissionGroupName is a group's name, or its key for an unknown one.
func PermissionGroupName(key string) string {
	for _, g := range PermissionGroups {
		if g.Key == key {
			return g.Name
		}
	}
	return key
}

// Permissions is every group's answer, keyed by group.
type Permissions map[string]PermissionAnswer

// Resolve is the full map: unknown groups and answers dropped, every other group at its starting setting, and
// commands, when it has none, from the older allow-all setting.
func (p Permissions) Resolve(allowAll bool) Permissions {
	full := make(Permissions, len(PermissionGroups))
	for _, g := range PermissionGroups {
		full[g.Key] = g.Start
		if a, ok := p[g.Key]; ok && a.Valid() {
			full[g.Key] = a
		} else if g.Key == GroupCommands && allowAll {
			full[g.Key] = PermissionDo
		}
	}
	return full
}

// ToolGroups name the group of each runner tool that changes something (docs/anorak/agents.md, "Runner tools"); the
// runner and the server's lease routes both follow the task's answer for it. ask_permission isn't here: it always
// asks, in the group of the request it carries.
var ToolGroups = map[string]string{
	"create_pipeline":                 GroupPipelines,
	"update_pipeline":                 GroupPipelines,
	"add_pipeline_trigger":            GroupPipelines,
	"update_pipeline_trigger":         GroupPipelines,
	"remove_pipeline_trigger":         GroupPipelines,
	"run_pipeline":                    GroupPipelines,
	"propose_pipeline_change":         GroupPipelines,
	"merge_pipeline_change":           GroupPipelines,
	"propose_runner_change":           GroupPipelines,
	"test_pipeline_node":              GroupPipelines,
	"test_mcp_server":                 GroupPipelines,
	"link_pipeline_repo":              GroupPipelines,
	"write_unsaved_pipeline_change":   GroupPipelines,
	"try_unsaved_pipeline_changes":    GroupPipelines,
	"save_unsaved_pipeline_changes":   GroupPipelines,
	"ask_unsaved_pipeline_changes":    GroupPipelines,
	"discard_unsaved_pipeline_change": GroupPipelines,
	"undo_pipeline_save":              GroupPipelines,
	"start_pipeline_change":           GroupEveryday,
	"create_issue":                    GroupEveryday,
	"set_steps":                       GroupEveryday,
	"publish_artifact":                GroupDrive,
	"docs_write":                      GroupDrive,
	"docs_move":                       GroupDrive,
	"docs_delete":                     GroupDrive, // to Deleted files, restorable
	"docs_restore":                    GroupDrive,
	"artifact_copy":                   GroupDrive,
	"artifact_delete":                 GroupDelete,   // for good
	ToolStartApp:                      GroupCommands, // it keeps running after the turn, as the driver
}

// AlwaysAsks are the runner tools of a group that ask on a card even when the driver's answer is Do it: putting the
// person's own unsaved changes live, or out of reach, and linking a pipeline repository, which makes its pipelines run
// with the repository's secrets, are theirs to say each time. Never still refuses them.
var AlwaysAsks = map[string]bool{
	"link_pipeline_repo":              true,
	"save_unsaved_pipeline_changes":   true,
	"ask_unsaved_pipeline_changes":    true,
	"discard_unsaved_pipeline_change": true,
	"undo_pipeline_save":              true,
}

// PermissionNeverMessage is what a refusal by a group's Never says, in the API's words.
func PermissionNeverMessage(group string) string {
	return strconv.Quote(PermissionGroupName(group)) + " is set to Never: agents don't do this for you."
}

// ApprovalHeader carries, on a runner's call that a card allowed, the approval's request_id, for the lease route's
// check of the tool's group.
const ApprovalHeader = "Anorak-Approval"
