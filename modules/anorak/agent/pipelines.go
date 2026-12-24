// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"time"

	"gitea.dev/modules/json"
)

// PipelineList is a repo's pipelines, the rows behind its Pipelines list's start rules and shared pipelines, as the turn's driver or the API's caller sees them.
type PipelineList struct {
	Pipelines []PipelineSummary `json:"pipelines"`
}

// PipelineSummary is one pipeline of a PipelineList.
type PipelineSummary struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"` // names its commit status anorak/<name>
	Enabled bool   `json:"enabled"`
	// OffReason says why Anorak turned off a use of an org's pipeline repository in a member's own repository:
	// not_shared (it stopped sharing with members' own repositories) or no_team_read (the owner lost team read)
	OffReason string            `json:"off_reason,omitempty"`
	Source    PipelineSource    `json:"source"`
	Triggers  []PipelineTrigger `json:"triggers"`
	LastRun   *PipelineRunRef   `json:"last_run"`
	// StartRuleFile is set when the pipeline is a pipeline file's start rule in a linked pipeline repository: its
	// triggers, name, source and cancel_older change only in that file's on: and anorak: block; enabled changes here
	StartRuleFile string `json:"start_rule_file,omitempty"`
	Kind          string `json:"kind"` // own (StartRuleFile set) or shared: a use of a pipeline repository's file
}

// PipelineSource is where a pipeline's file is: a pipeline repo's ref and the file, or an older trigger's line of several.
type PipelineSource struct {
	Repo    *string `json:"repo"`     // the pipeline repo's full name, nil once the repo may no longer use it
	RefType string  `json:"ref_type"` // branch, version, tag or newest_tag
	Ref     string  `json:"ref"`      // an empty branch follows the pipeline repo's production; a version is its commit
	// AskUpdates offers a version's newer ones to the repository's admins
	AskUpdates bool   `json:"ask_updates,omitempty"`
	Pipelines  string `json:"pipelines"`
	File       string `json:"file,omitempty"` // set when Pipelines is one pipeline file
}

// PipelineTrigger is one event that runs a pipeline. Its ID is its type, which the Edit form keeps unique but a stored
// pipeline may repeat. A list leaves its settings out.
type PipelineTrigger struct {
	ID              string   `json:"id"`
	Type            string   `json:"type"`
	Branches        []string `json:"branches,omitzero"`
	Tags            []string `json:"tags,omitzero"`
	Paths           []string `json:"paths,omitzero"`
	ActivityTypes   []string `json:"activity_types,omitzero"`
	Labels          []string `json:"labels,omitzero"`
	Cron            []string `json:"cron,omitzero"`
	ReviewStates    []string `json:"review_states,omitzero"`
	PackageTypes    []string `json:"package_types,omitzero"`
	PackageNames    []string `json:"package_names,omitzero"`
	PackageVersions []string `json:"package_versions,omitzero"`
	MediaTypes      []string `json:"media_types,omitzero"`
	DriveKinds      []string `json:"drive_kinds,omitzero"`
	Commands        []string `json:"commands,omitzero"`
	Triggers        []string `json:"triggers,omitzero"`
	Results         []string `json:"results,omitzero"`
	EventTypes      []string `json:"event_types,omitzero"`
	If              []string `json:"if,omitzero"`     // one condition on the event
	Inputs          []string `json:"inputs,omitzero"` // the params the event fills, as name=value
}

// PipelineRunRef is a pipeline's run, with the page that shows it.
type PipelineRunRef struct {
	ID     int64  `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
}

// Pipeline is one pipeline with its triggers' settings and what the reader may do with it. Params, the values its runs
// start with, and the triggers' Inputs are left out unless the reader may run or edit it, as its pages show them only then.
type Pipeline struct {
	PipelineSummary
	Version     int64          `json:"version"` // moves at every edit but enabling or disabling it
	Manual      bool           `json:"manual"`  // has the workflow_dispatch trigger
	CancelOlder bool           `json:"cancel_older"`
	CanEdit     bool           `json:"can_edit"`
	CanRun      bool           `json:"can_run"`
	Params      map[string]any `json:"params,omitzero"`
	// History is the pipeline's last changes and runs by hand, newest first, naming the fields each set, not values.
	History []PipelineChange `json:"history"`
	// Warnings come with a change's answer, such as what couldn't be copied from the file's on:.
	Warnings []string `json:"warnings,omitzero"`
}

// PipelineTriggerAddition is the body that adds a trigger to a pipeline. Settings are by name, as read_pipeline gives
// them: one left out or null sets no filter.
type PipelineTriggerAddition struct {
	Type     string                `json:"type"`
	Settings map[string]json.Value `json:"settings,omitzero"`
}

// PipelineCreateCheck is what a pipeline create_pipeline was given would be created from, as the server resolved it
// without creating it: Repo is the pipeline repository's full name, DefaultBranch its default branch now, which an empty
// branch Ref follows, and Triggers with their settings, default activity types filled in. TriggersFrom names the file
// whose on: they were copied from when create_pipeline left them out, and Warnings what it couldn't copy.
type PipelineCreateCheck struct {
	Repo          string            `json:"repo"`
	RefType       string            `json:"ref_type"`
	Ref           string            `json:"ref"`
	AskUpdates    bool              `json:"ask_updates,omitzero"`
	DefaultBranch string            `json:"default_branch"`
	Pipelines     string            `json:"pipelines"`
	Triggers      []PipelineTrigger `json:"triggers"`
	TriggersFrom  string            `json:"triggers_from,omitzero"`
	Warnings      []string          `json:"warnings,omitzero"`
}

// PipelineChange is one entry of a pipeline's history.
type PipelineChange struct {
	Action string    `json:"action"` // create, update, enable, disable, run (by hand) or event (a run that posts no commit status)
	At     time.Time `json:"at"`
	Doer   string    `json:"doer"`
	Task   int64     `json:"task,omitzero"`   // the agent task it came through
	RunID  int64     `json:"run_id,omitzero"` // the run it started
	Fields []string  `json:"fields"`
}

// PipelineRunList is a pipeline's latest runs, newest first.
type PipelineRunList struct {
	Runs []PipelineRun `json:"runs"`
}

// PipelineRun is one run of a pipeline. Times are RFC 3339.
type PipelineRun struct {
	ID         int64  `json:"id"`
	Status     string `json:"status"`              // running, success, failure or cancelled
	TriggerID  string `json:"trigger_id,omitzero"` // the trigger that started it, none for a debug run
	Event      string `json:"event"`               // the event its Actions runs got
	Manual     bool   `json:"manual"`              // started from the Run form or by an agent
	Debug      bool   `json:"debug"`               // posts its own status, never the pipeline's required one
	Draft      bool   `json:"draft,omitzero"`      // Try draft: someone's saved draft run once, posting no status
	Ref        string `json:"ref"`
	SHA        string `json:"sha"`
	StartedBy  string `json:"started_by,omitzero"` // a username
	Task       int64  `json:"task,omitzero"`       // the agent task that started it
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitzero"` // left out while it runs
	URL        string `json:"url"`
}

// PipelineRunDetail is one run with its stages and its Actions jobs.
type PipelineRunDetail struct {
	PipelineRun
	Pipeline   PipelineName        `json:"pipeline"`
	Message    string              `json:"message,omitzero"`      // why it didn't succeed
	File       string              `json:"file,omitempty"`        // the pipeline file it ran, when its line was that one file
	ApprovedBy string              `json:"approved_by,omitempty"` // who approved an outsider's run; its agent, prompt and tool nodes run as them
	Stages     [][]PipelineRunFile `json:"stages"`
	Jobs       []PipelineRunJob    `json:"jobs"`
}

// PipelineName names the pipeline a run ran, as it was named then.
type PipelineName struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// PipelineRunFile is one file of a run's stage.
type PipelineRunFile struct {
	File   string `json:"file"`
	Status string `json:"status"`
}

// PipelineRunJob is one Actions job a run's file ran. A failed job's excerpt is its log's last lines, or log_hidden
// or log_note says why there is none.
type PipelineRunJob struct {
	Stage      int    `json:"stage"` // 1 is the first
	File       string `json:"file"`
	Name       string `json:"name"`
	Status     string `json:"status"`
	StartedAt  string `json:"started_at,omitzero"`
	FinishedAt string `json:"finished_at,omitzero"`
	LogExcerpt string `json:"log_excerpt,omitzero"`
	LogHidden  string `json:"log_hidden,omitzero"`
	LogNote    string `json:"log_note,omitzero"`
	// RunsOn is the job's runs-on labels, given with the excerpt.
	RunsOn []string `json:"runs_on,omitempty"`
	// MissingCommands are commands the excerpt says weren't found: a hint read from it, not a diagnosis.
	MissingCommands []string `json:"missing_commands,omitempty"`
}

// PipelineRunPreview is what a manual run of a pipeline would run now, for run_pipeline's approval card: the code ref
// and the CI ref with their commits, the pipeline file, the params it starts with before the call's own, and the
// pipeline's version.
type PipelineRunPreview struct {
	PipelineName
	Ref       string         `json:"ref"` // a full ref, refs/heads/<branch> or refs/tags/<tag>
	SHA       string         `json:"sha"`
	CIRepo    string         `json:"ci_repo"`
	CIRef     string         `json:"ci_ref"`
	CISHA     string         `json:"ci_sha"`
	Pipelines string         `json:"pipelines"`
	Params    map[string]any `json:"params"` // the pipeline's that the CI ref's file declares
	Version   int64          `json:"version"`
}

// PipelineRunRequest starts a manual run of what the driver approved: it is refused unless the refs are still at the
// expected commits and the pipeline at the expected version.
type PipelineRunRequest struct {
	Ref             string         `json:"ref"`
	CIRef           string         `json:"ci_ref"`
	Params          map[string]any `json:"params,omitzero"` // over the preview's
	ExpectedSHA     string         `json:"expected_sha"`
	ExpectedCISHA   string         `json:"expected_ci_sha"`
	ExpectedVersion int64          `json:"expected_version"`
}

// DraftRunPreview is what trying a pipeline of the task's draft would run, for run_pipeline's card: the draft's
// pipeline repository, branch and head, the file, and this repository's ref with its commit.
type DraftRunPreview struct {
	Repo   string `json:"repo"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	File   string `json:"file"`
	Ref    string `json:"ref"` // a full ref
	SHA    string `json:"sha"`
}

// DraftRunRequest tries what the driver approved, refused unless the draft and the ref are still at those commits.
type DraftRunRequest struct {
	Repo         string         `json:"repo"`
	File         string         `json:"file"`
	Ref          string         `json:"ref"`
	Params       map[string]any `json:"params,omitzero"`
	ExpectedHead string         `json:"expected_head"`
	ExpectedSHA  string         `json:"expected_sha"`
}

// PipelineRunStarted is the run a PipelineRunRequest started. A run that couldn't start has its status and message.
type PipelineRunStarted struct {
	RunID   int64  `json:"run_id"`
	URL     string `json:"url"`
	Status  string `json:"status"`
	Message string `json:"message,omitzero"`
	Debug   bool   `json:"debug"` // the CI ref isn't the pipeline's own, so it posts its own status, never the required one
	Ref     string `json:"ref"`
	SHA     string `json:"sha"`
	CISHA   string `json:"ci_sha"`
}

// NodeTest is a test of one node of a pipeline file or of a repository's own workflow file, as the node tests API and
// read_pipeline_node_test answer it: the node run on its own
// as an Actions run of the code repository, as the person testing it.
type NodeTest struct {
	ID   int64  `json:"id"`
	Node string `json:"node"`
	File string `json:"file"`
	// Kind is node, or upto for the node's steps up to and including Step (1 is the first)
	Kind   string `json:"kind"`
	Step   int    `json:"step,omitzero"`
	CIRepo string `json:"ci_repo"`
	CISHA  string `json:"ci_sha"`
	// Repo is the code repository whose Actions run it is, with its Actions secrets
	Repo string `json:"repo"`
	// SourceRun is the pipeline run whose needs and inputs it was given, SourceActionRun a workflow file's run
	SourceRun       int64            `json:"source_run,omitzero"`
	SourceActionRun int64            `json:"source_action_run,omitzero"`
	Status          string           `json:"status"`
	ActionRunID     int64            `json:"action_run_id,omitzero"`
	URL             string           `json:"url,omitzero"`
	Jobs            []PipelineRunJob `json:"jobs"`
}

// NodeTestRequest starts a test of one node at a ref of the file's repository: Run is the pipeline run (or, for a
// repository's own workflow file, the Actions run) whose needs and inputs it is given, Commit the ref's commit the
// caller read ("" takes the ref's), Kind node or upto with Step the last step it runs (1 is the first).
type NodeTestRequest struct {
	RefType string `json:"ref_type"`
	Ref     string `json:"ref"`
	Commit  string `json:"commit,omitempty"`
	File    string `json:"file"`
	Node    string `json:"node"`
	Run     int64  `json:"run"`
	Kind    string `json:"kind,omitempty"`
	Step    int    `json:"step,omitempty"`
}

// MCPCheckTool is a tool an MCP server's Test connection names.
type MCPCheckTool struct {
	Name  string `json:"name"`
	Write bool   `json:"write,omitempty"`
}

// MCPCheck is what an MCP server's Test connection found: the server's first tools and how many it lists, or why
// Anorak couldn't list them.
type MCPCheck struct {
	Host    string          `json:"host,omitempty"`
	Tools   []MCPCheckTool  `json:"tools"`
	Total   int             `json:"total"`
	Error   string          `json:"error,omitempty"`
	AsYou   bool            `json:"as_you,omitempty"`  // listed with the viewer's own connection
	Connect *MCPConnectHint `json:"connect,omitempty"` // the viewer's own connection is missing or broken
}

// MCPConnectHint is a sign-in: person server the viewer hasn't connected, or whose connection needs reconnecting, and
// what Connect sends: the server file when it names the app to sign in through, which a code repo's secret completes.
type MCPConnectHint struct {
	Server     string `json:"server"`
	URL        string `json:"url"`
	Broken     bool   `json:"broken,omitempty"`
	CIRepoID   int64  `json:"ci_repo_id,omitempty"`
	CodeRepoID int64  `json:"code_repo_id,omitempty"`
}

// MCPTestRequest is an MCP server's Test connection: a server file of a pipeline repository the code repository
// links (by full name; "" takes the first it links), as Content says, or as it is at the ref when Content is left out.
type MCPTestRequest struct {
	CIRepo  string  `json:"ci_repo,omitempty"`
	File    string  `json:"file"`
	Content *string `json:"content,omitempty"`
	RefType string  `json:"ref_type,omitempty"`
	Ref     string  `json:"ref,omitempty"`
}

// PipelineLinks are a code repository's linked pipeline repositories, and those the caller may link it to, by full
// name.
type PipelineLinks struct {
	Linked   []PipelineLink `json:"linked"`
	Linkable []string       `json:"linkable"`
}

// PipelineLink is a linked pipeline repository.
type PipelineLink struct {
	FullName string `json:"full_name"`
}

// PipelineRepoSettings are a pipeline repository's settings, as its Settings › Pipelines shows them.
type PipelineRepoSettings struct {
	// only the repository's admins put changes live; false: everyone who can change its code
	AdminsPutLive bool `json:"admins_put_live"`
	// approvals production asks for before changes go live, 0 for none; null while review_custom
	ReviewApprovals *int64 `json:"review_approvals"`
	// production has protection rules set by hand that the setting can't show
	ReviewCustom bool `json:"review_custom"`
	// members' own repositories may use it through team read; only an organization's pipeline repository has it
	MembersOwnRepos *bool `json:"members_own_repos,omitempty"`
}

// EditPipelineRepoSettingsOption changes a pipeline repository's settings: one left out, or null, keeps its value.
type EditPipelineRepoSettingsOption struct {
	AdminsPutLive *bool `json:"admins_put_live,omitempty"`
	// 0, 1 or 2; replaces or removes the protection rule named after production, other rules covering it stay
	ReviewApprovals *int64 `json:"review_approvals,omitempty"`
	// only on an organization's pipeline repository
	MembersOwnRepos *bool `json:"members_own_repos,omitempty"`
}

// NodeTestsMax is how many node tests an attempt starts at most: each is an Actions run.
const NodeTestsMax = 10

// NodeTestPreview is what test_pipeline_node's card reads: the node of the file at the commit it would test, in the
// pipeline repository (or the task's repository for its own workflow file), pinned from a run of the task's repository.
type NodeTestPreview struct {
	Node            string `json:"node"`
	File            string `json:"file"`
	CIRepo          string `json:"ci_repo"`
	RefType         string `json:"ref_type"`
	Ref             string `json:"ref"`
	CISHA           string `json:"ci_sha"`
	Repo            string `json:"repo"`
	SourceRun       int64  `json:"source_run,omitzero"`
	SourceActionRun int64  `json:"source_action_run,omitzero"`
}

// NodeTestStart starts the test a test_pipeline_node card read: Run a pipeline run of the task's repository, or
// ActionsRun and File for its own workflow file, CIRef a branch or tag of the file's repository ("" for the run's own
// commit), and CISHA the commit the card read.
type NodeTestStart struct {
	Run        int64  `json:"run,omitzero"`
	ActionsRun int64  `json:"actions_run,omitzero"`
	File       string `json:"file,omitempty"`
	Node       string `json:"node"`
	CIRef      string `json:"ci_ref,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Step       int    `json:"step,omitempty"`
	CISHA      string `json:"ci_sha,omitempty"`
}

// MCPTestPreview is what test_mcp_server's card reads: the server file at the commit it would test and what testing
// it reaches.
type MCPTestPreview struct {
	CIRepo string `json:"ci_repo"`
	File   string `json:"file"`
	Ref    string `json:"ref"`
	CISHA  string `json:"ci_sha"`
	// Host is the server's address, or the program's command; Program says it starts on the agent host
	Host    string `json:"host"`
	Program bool   `json:"program,omitzero"`
	// AsYou says it signs in with the driver's own connection; Secrets names the Actions secrets it signs in with
	AsYou   bool     `json:"as_you,omitzero"`
	Secrets []string `json:"secrets,omitempty"`
	// Allowed says the driver allowed the program as it reads at CISHA; a program they didn't allow can't be tested
	Allowed bool `json:"allowed,omitzero"`
}

// PipelineLinkChange links or unlinks a pipeline repository as a link_pipeline_repo card read it: the repository's ID
// and whether it was linked then.
type PipelineLinkChange struct {
	Repo   string `json:"repo"`
	Unlink bool   `json:"unlink,omitzero"`
	RepoID int64  `json:"repo_id"`
	Linked bool   `json:"linked,omitzero"`
}

// PipelineLinkState is a pipeline repository as link_pipeline_repo's card reads it.
type PipelineLinkState struct {
	Repo    string `json:"repo"`
	RepoID  int64  `json:"repo_id"`
	Private bool   `json:"private,omitzero"`
	Linked  bool   `json:"linked,omitzero"`
}
