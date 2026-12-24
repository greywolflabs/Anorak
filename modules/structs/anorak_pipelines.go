// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "gitea.dev/modules/anorak/agent"

// The pipelines API answers the pipeline tools' JSON, so its types are theirs.
type (
	PipelineList       = agent.PipelineList
	PipelineSummary    = agent.PipelineSummary
	PipelineSource     = agent.PipelineSource
	PipelineTrigger    = agent.PipelineTrigger
	PipelineRunRef     = agent.PipelineRunRef
	Pipeline           = agent.Pipeline
	PipelineChange     = agent.PipelineChange
	PipelineRunList    = agent.PipelineRunList
	PipelineRun        = agent.PipelineRun
	PipelineRunDetail  = agent.PipelineRunDetail
	PipelineName       = agent.PipelineName
	PipelineRunFile    = agent.PipelineRunFile
	PipelineRunJob     = agent.PipelineRunJob
	PipelineRunPreview = agent.PipelineRunPreview
	PipelineRunStarted = agent.PipelineRunStarted
	NodeTest           = agent.NodeTest
	NodeTestRequest    = agent.NodeTestRequest
	MCPTestRequest     = agent.MCPTestRequest
	MCPCheck           = agent.MCPCheck
	MCPCheckTool       = agent.MCPCheckTool
	MCPConnectHint     = agent.MCPConnectHint
	PipelineLinks      = agent.PipelineLinks
	PipelineLink       = agent.PipelineLink

	PipelineRepoSettings           = agent.PipelineRepoSettings
	EditPipelineRepoSettingsOption = agent.EditPipelineRepoSettingsOption
)

// AddPipelineTriggerOption adds a trigger of a type the pipeline doesn't have yet
type AddPipelineTriggerOption struct {
	// push, pull_request, pull_request_review, create, delete, workflow_dispatch, schedule, release, registry_package, drive, issues, issue_comment, workflow_run or repository_dispatch
	Type string `json:"type"`
	// Settings are by name as a pipeline read gives them: branches, tags, paths, activity_types, labels, cron, review_states, package_types, package_names, package_versions, media_types, drive_kinds, commands, triggers, results, event_types, if (one condition on the event, like github.event.sender_can_write) or inputs (the params the event fills, each name=value, like environment=${{ github.event.command.args }}). One left out or null sets no filter.
	Settings PipelineTriggerSettings `json:"settings,omitempty"`
}

// PipelineTriggerSettings change a trigger's settings by name: one left out keeps its values, one set to null clears it
type PipelineTriggerSettings map[string][]string

// UpdatePipelineOption changes a pipeline's own fields, in a pipeline read's shape: one left out keeps its value, null is refused
type UpdatePipelineOption struct {
	Name    *string `json:"name,omitempty"`
	Enabled *bool   `json:"enabled,omitempty"`
	// a partial source keeps the subfields it leaves out
	Source      *UpdatePipelineSourceOption `json:"source,omitempty"`
	CancelOlder *bool                       `json:"cancel_older,omitempty"`
	// replaces every param value, {} clears them
	Params map[string]any `json:"params,omitempty"`
}

// UpdatePipelineSourceOption changes where a pipeline's files come from
type UpdatePipelineSourceOption struct {
	// the pipeline repository's full name
	Repo *string `json:"repo,omitempty"`
	// branch (production: ref empty), version, tag or newest_tag
	RefType *string `json:"ref_type,omitempty"`
	// empty for production, a version's commit, a tag or a tag pattern
	Ref *string `json:"ref,omitempty"`
	// with a version: offer newer versions to the repository's admins
	AskUpdates *bool `json:"ask_updates,omitempty"`
	// the one pipeline file the pipeline runs
	Pipelines *string `json:"pipelines,omitempty"`
}

// CreatePipelineOption creates a pipeline, in a pipeline read's shape: null is refused, leave a field out for its default
type CreatePipelineOption struct {
	// 1 to 64 letters, digits, dots, dashes or underscores, unique in the repository
	Name string `json:"name"`
	// where the pipeline's file comes from; pipelines is required
	Source CreatePipelineSourceOption `json:"source"`
	// its triggers, one per type, each with settings as a pipeline read gives them; left out, copied from the pipeline file's on:
	Triggers []AddPipelineTriggerOption `json:"triggers,omitempty"`
	// true when left out
	Enabled *bool `json:"enabled,omitempty"`
	// false when left out
	CancelOlder *bool          `json:"cancel_older,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
}

// CreatePipelineSourceOption names where a new pipeline's file comes from
type CreatePipelineSourceOption struct {
	// the pipeline repository's full name; may be left out when the repository may use only one
	Repo string `json:"repo,omitempty"`
	// branch (production, when left out), version, tag or newest_tag
	RefType string `json:"ref_type,omitempty"`
	// empty for production, a version's commit (one of the pipeline repository's versions), a tag or a tag pattern
	Ref string `json:"ref,omitempty"`
	// with a version: offer newer versions to the repository's admins
	AskUpdates bool `json:"ask_updates,omitempty"`
	// the one pipeline file the pipeline runs, like ci/build.yml
	Pipelines string `json:"pipelines"`
}

// RunPipelineOption starts a run of a pipeline by hand, as Run now on its page: a debug run when ci_ref names another version than its own
type RunPipelineOption struct {
	// a branch or tag of the repository, by its full or short name; the default branch when left out
	Ref string `json:"ref,omitempty"`
	// a version's commit or, for a pipeline on tags, a tag of the pipeline repository; the pipeline's own when left out. A repository's own pipelines take only their own
	CIRef string `json:"ci_ref,omitempty"`
	// over the values the CI files and the pipeline give
	Params map[string]any `json:"params,omitempty"`
	// when given, refused with 409 unless ref is still at this commit
	ExpectedSHA string `json:"expected_sha,omitempty"`
	// when given, refused with 409 unless ci_ref is still at this commit
	ExpectedCISHA string `json:"expected_ci_sha,omitempty"`
	// when given, refused with 409 unless the pipeline is still at this version
	ExpectedVersion *int64 `json:"expected_version,omitempty"`
}
