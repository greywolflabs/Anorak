// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// AgentTask is an Anorak agent task, as its journal last left it
type AgentTask struct {
	Index      int64  `json:"index"`
	Title      string `json:"title"`
	BaseBranch string `json:"base_branch"`
	Branch     string `json:"branch"`
	Phase      string `json:"phase"`
	Status     string `json:"status"`
	Archived   bool   `json:"archived"` // a done task put away rather than completed
	CreatorID  int64  `json:"creator_id"`
	DriverID   int64  `json:"driver_id"`
	Engine     string `json:"engine"`
	Model      string `json:"model"`
	Effort     string `json:"effort"` // the reasoning effort the next turn asks for, empty for the engine's own
	// Agent is what the task runs as, the copy its latest turn took; Engine, Model and Effort are its
	Agent            *AgentTaskAgent `json:"agent"`
	LatestRevision   int             `json:"latest_revision"`
	ApprovedRevision int             `json:"approved_revision"`
	HeadSeq          int64           `json:"head_seq"`
	PendingApproval  string          `json:"pending_approval"`
	PRIndex          int64           `json:"pr_index"`
	Damaged          bool            `json:"damaged"`
	WorkspaceMode    string          `json:"workspace_mode"` // worktree or project, set when the task was created
	Created          time.Time       `json:"created_at"`
	Updated          time.Time       `json:"updated_at"`
	// PendingSaves are the saves of work the task used that aren't uploaded to the server yet
	PendingSaves []*AgentPendingSave `json:"pending_saves"`
	// Reviewers are the agents that review each build turn, when Reviews is on, each the copy it last took
	Reviewers []*AgentTaskAgent `json:"reviewers"`
	Reviews   bool              `json:"reviews"`
	// ReviewStalled is why the review loop stopped for the driver, until their next turn: rounds, disputed,
	// no_change, host_unsupported or not_connected
	ReviewStalled string `json:"review_stalled,omitempty"`
	// MCPAllowed is the digest of the repo's MCP servers (its .mcp.json) the driver allowed for the task, empty for none
	MCPAllowed string `json:"mcp_allowed,omitempty"`
	// NoIssue is why the task made no issue of its own when its driver couldn't post it: cant_sign_in, cant_read or blocked
	NoIssue string `json:"no_issue,omitempty"`
	// Pinned is whether you pinned the task, false signed out
	Pinned bool `json:"pinned"`
}

// AgentTaskAgent is one of the driver's agents as a task took it, without its instructions
type AgentTaskAgent struct {
	// the agent's ID, 0 for a one-off pick of a model
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
	// the model server of the task's agent host its model is on, empty for the engine's sign-in
	ModelServer string `json:"model_server"`
	// own or admin, set with model_server
	ModelServerSource string `json:"model_server_source"`
	// the agent was deleted since; the task keeps its copy
	Deleted bool `json:"deleted"`
}

// AgentTaskGit is where an agent task's work stands in git: its branch, the commits since its base, and how close it
// is to a pull request. Links are paths on this site, escaped.
type AgentTaskGit struct {
	// Branch is nil until the task's first build turn
	Branch *AgentGitBranch `json:"branch"`
	// Commits are newest first, at most 30
	Commits []*AgentGitCommit `json:"commits"`
	// More is how many commits since the base aren't listed
	More int `json:"more"`
	// Merge is how the branch would merge into its base now, nil when that doesn't apply
	Merge *AgentGitMerge `json:"merge,omitempty"`
	// Checks are the commit statuses of the branch's head
	Checks *AgentGitChecks `json:"checks,omitempty"`
	// Pull is the task's pull request, only for readers of the repo's pull requests
	Pull *AgentGitPull `json:"pull,omitempty"`
	// Blocker is what keeps the doer from opening a pull request, empty when nothing does: upstream (it opens upstream,
	// through Send upstream), no_branch, no_checkpoint, done, pull_exists, unknown (git didn't answer), nothing_ahead,
	// driver_only or no_permission
	Blocker string `json:"blocker,omitempty"`
	// Settling is true while something will change soon: a turn runs, checks are pending, or a new head has none yet
	Settling bool `json:"settling"`
	// CommitChecks are the listed commits' and the latest checkpoints' statuses by commit ID, those with any
	CommitChecks map[string]*AgentGitCommitChecks `json:"commit_checks,omitempty"`
	// CIBranches are the task's branches in pipeline repos its repo links to, those the reader can read
	CIBranches []*AgentGitCIBranch `json:"ci_branches,omitempty"`
	// FleetDraft is the task's draft of the instance's fleet, for readers of the fleet repository
	FleetDraft *AgentGitFleetDraft `json:"fleet_draft,omitempty"`
	// Repos are the task's added repos, in merge order, those whose code the reader can read
	Repos []*AgentGitTaskRepo `json:"repos,omitempty"`
	// ReposMerged is set for a task with added repos: whether every one of them, seen or not, has its pull request merged
	ReposMerged *bool `json:"repos_merged,omitempty"`
	// MergeAll is Merge all of a task with added repos: its latest run, and the click that starts one now
	MergeAll *AgentGitMergeAll `json:"merge_all,omitempty"`
}

// AgentGitMergeAll is a task's Merge all as one reader sees it
type AgentGitMergeAll struct {
	// Order is every repo of the task by ID in merge order, the task's own included, those whose code the reader can read
	Order []int64 `json:"order"`
	// Run and State (running, stopped or finished) are the latest run's, empty before the first
	Run   string `json:"run,omitempty"`
	State string `json:"state,omitempty"`
	// StoppedAt (owner/name) and Reason (pr_changed, checks, not_mergeable, no_permission or merge_failed) say where and
	// why it stopped, only for a reader of that repo's code and pull requests
	StoppedAt string `json:"stopped_at,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Merged are the repos (owner/name) whose pull requests the latest run pinned and are merged, those whose code and
	// pull requests the reader can read
	Merged []string `json:"merged,omitempty"`
	// Next is what a Merge all click sends now, only for a reader of every repo of the task while a pull request is open
	// and no run is under way
	Next *AgentMergeAllOption `json:"next,omitempty"`
	// Complete is whether the reader reads the code and pull requests of every repo of the task, so Order and Merged
	// are all of them
	Complete bool `json:"complete"`
	// MayReorder is whether the reader may set the merge order now: the task's driver, Complete, no run under way
	MayReorder bool `json:"may_reorder"`
}

// AgentMergeAllOption asks to merge a task's open pull requests in order, as the caller saw them
type AgentMergeAllOption struct {
	// Order is the repos, by ID, whose pull requests are open, in merge order
	Order []int64 `json:"order"`
	// PRs are those pull requests by repo ID
	PRs map[int64]AgentMergePick `json:"prs"`
}

// AgentMergePick is a pull request as a Merge all click saw it
type AgentMergePick struct {
	// PRID is the pull request's ID, not its number
	PRID int64 `json:"pr_id"`
	// Head is its head branch's commit
	Head string `json:"head"`
}

// AgentMergeOrderOption is the merge order of a task's repos
type AgentMergeOrderOption struct {
	// Order is every repo of the task by ID, its own included, each once
	Order []int64 `json:"order"`
}

// AgentGitTaskRepo is an added repo of a task as its Git card shows it
type AgentGitTaskRepo struct {
	// Repo is the added repo's owner/name
	Repo    string `json:"repo"`
	RepoID  int64  `json:"repo_id"`
	RepoURL string `json:"repo_url"`
	Branch  string `json:"branch"`
	URL     string `json:"url"`
	// Base is the branch its pull request goes to, by its name now
	Base       string `json:"base"`
	CompareURL string `json:"compare_url"`
	// State is reserved, creating, ready, collision or missing, as the task's record has the branch
	State string `json:"state"`
	// PublicName is the generic name of a repo more open than the task's, its branch's and pull request's
	PublicName string `json:"public_name,omitempty"`
	// Position is its place in the merge order, in which the task's own repo is 0
	Position int            `json:"position"`
	Ahead    int            `json:"ahead"`
	Behind   int            `json:"behind"`
	Merge    *AgentGitMerge `json:"merge,omitempty"`
	// Checks are the commit statuses of the branch's head
	Checks *AgentGitChecks `json:"checks,omitempty"`
	// Pull is its pull request, only for readers of the added repo's pull requests
	Pull *AgentGitPull `json:"pull,omitempty"`
	// Blocker is what keeps the doer from opening its pull request, empty when nothing does: not_ready, collision,
	// missing, no_branch, pull_exists, nothing_ahead, unknown, driver_only or no_pulls
	Blocker string `json:"blocker,omitempty"`
	// MorePrivate is set when some reader of the task's repo may be unable to read this one, as the add warned
	MorePrivate bool `json:"more_private,omitempty"`
}

// AgentTaskDiff is what an agent task's branch changed since it left its base, as its pull request shows it
type AgentTaskDiff struct {
	// BaseSHA is where the branch left its base: their merge base, a pull request's own, or where the task began
	BaseSHA      string `json:"base_sha"`
	HeadSHA      string `json:"head_sha"`
	BaseUpstream bool   `json:"base_upstream,omitempty"`
	// CompareURL is the repo's compare page for the same range, by commit ID, relative to the site
	CompareURL string `json:"compare_url"`
	// Files are the first 200 changed files, in git's order
	Files []*AgentDiffFile `json:"files"`
	// More is how many changed files aren't listed
	More int `json:"more"`
	// Additions and Deletions count the lines of every changed file, listed or not
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
}

// AgentDiffFile is a file an agent task's branch changed
type AgentDiffFile struct {
	Path string `json:"path"`
	// OldPath is where a renamed or copied file came from
	OldPath string `json:"old_path,omitempty"`
	// Status is added, deleted, modified, renamed, copied, typechanged or unknown
	Status    string `json:"status"`
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	// Binary files have no line counts and no patch
	Binary    bool `json:"binary,omitempty"`
	Submodule bool `json:"submodule,omitempty"`
}

// AgentTaskDiffFile is one changed file's patch, unified, at most 400 lines and 64 KiB
type AgentTaskDiffFile struct {
	Path      string `json:"path"`
	HeadSHA   string `json:"head_sha"`
	Patch     string `json:"patch"`
	Truncated bool   `json:"truncated,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
}

// AgentGitCommitChecks is the combined state of a commit's statuses
type AgentGitCommitChecks struct {
	State string `json:"state"`
	// Context names its only status, else the first one failing or pending
	Context string `json:"context,omitempty"`
}

// AgentGitBranch is an agent task's branch
type AgentGitBranch struct {
	Name string `json:"name"`
	Base string `json:"base"`
	// State is ok, merged, closed (its pull request was closed unmerged), deleted or missing
	State   string `json:"state"`
	HeadSHA string `json:"head_sha"`
	Ahead   int    `json:"ahead"`
	Behind  int    `json:"behind"`
	URL     string `json:"url"`
	// BaseUpstream is true when the branch counts from the upstream's base branch, as it started from it
	BaseUpstream bool   `json:"base_upstream,omitempty"`
	BaseURL      string `json:"base_url"`
	CompareURL   string `json:"compare_url"`
	CommitsURL   string `json:"commits_url"`
}

// AgentGitCommit is a commit of an agent task's branch
type AgentGitCommit struct {
	SHA     string    `json:"sha"`
	Summary string    `json:"summary"`
	Time    time.Time `json:"time"`
	URL     string    `json:"url"`
	// Build is the build turn that made it, counted from 1, 0 when none did
	Build int `json:"build"`
	// Checkpoint is true for the commit a turn's checkpoint recorded
	Checkpoint bool `json:"checkpoint"`
	// Note says where a commit no turn made came from: between_turns, running (the turn now running, no checkpoint
	// yet) or unsaved (after the last checkpoint)
	Note string `json:"note,omitempty"`
}

// AgentGitMerge is how a branch would merge into its base
type AgentGitMerge struct {
	// State is clean, conflict or unknown
	State string `json:"state"`
	// Files are some of the conflicting files
	Files []string `json:"files"`
	// MoreFiles is true when there are conflicting files past Files, or ones git didn't name
	MoreFiles bool `json:"more_files"`
}

// AgentGitChecks are a commit's statuses
type AgentGitChecks struct {
	SHA string `json:"sha"`
	// State is the combined state of all of them: success, pending, failure, error, warning, skipped, or none
	State    string           `json:"state"`
	Statuses []*AgentGitCheck `json:"statuses"`
	// More is how many aren't listed
	More int `json:"more"`
}

// AgentGitCheck is one commit status; URL is empty unless it is http(s) or on this site
type AgentGitCheck struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	Description string `json:"description"`
	URL         string `json:"url"`
	// StartedAt is when its latest run began, FinishedAt when it ended; see "The task's git" in docs/anorak/agents.md
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
}

// AgentGitCIBranch is a task's branch in a pipeline repo its repo links to (start_pipeline_change), and its pull request there
type AgentGitCIBranch struct {
	// Repo is the pipeline repo's owner/name
	Repo    string `json:"repo"`
	RepoURL string `json:"repo_url"`
	Branch  string `json:"branch"`
	URL     string `json:"url"`
	// DraftURL is the Pipelines page on the branch, the task's draft
	DraftURL string `json:"draft_url"`
	// Base is the pipeline repo's default branch, which its pull request goes to
	Base       string `json:"base"`
	CompareURL string `json:"compare_url"`
	// State is ok, or deleted once the branch is gone
	State  string `json:"state"`
	Ahead  int    `json:"ahead"`
	Behind int    `json:"behind"`
	// Checks are the commit statuses of the branch's head
	Checks *AgentGitChecks `json:"checks,omitempty"`
	// Pull is its pull request, only for readers of the pipeline repo's pull requests
	Pull *AgentGitPull `json:"pull,omitempty"`
	// Draft is the branch as the task's draft, what the chat's draft card shows
	Draft *AgentGitCIDraft `json:"draft,omitempty"`
}

// AgentGitCIDraft is a task's pipeline draft as its card in the chat shows it
type AgentGitCIDraft struct {
	// State is draft, waiting (a review was asked for), promoted (its pull request merged) or none (nothing to promote)
	State      string                   `json:"state"`
	Head       string                   `json:"head,omitempty"`
	Count      int                      `json:"count"`
	Pipelines  []*AgentGitDraftPipeline `json:"pipelines"`
	Waiting    []string                 `json:"waiting,omitempty"` // who a waiting draft's review was asked of
	Version    int                      `json:"version,omitempty"` // production's, once promoted
	Mine       bool                     `json:"mine"`              // the viewer drives the task, so the card's buttons are theirs
	OpenURL    string                   `json:"open_url"`
	PromoteURL string                   `json:"promote_url,omitempty"`
	TryURL     string                   `json:"try_url,omitempty"`
}

// AgentGitFleetDraft is a task's draft of the instance's fleet as its card in the chat shows it
type AgentGitFleetDraft struct {
	Branch string `json:"branch"`
	// State is draft, waiting (a review was asked for), promoted (its pull request merged) or none (nothing to promote)
	State   string              `json:"state"`
	Head    string              `json:"head,omitempty"`
	Behind  bool                `json:"behind,omitempty"` // production took changes since the draft started
	Files   []AgentGitFleetFile `json:"files"`
	Counts  []string            `json:"counts"`            // like "go 2 → 5"
	Waiting []string            `json:"waiting,omitempty"` // who a waiting draft's review was asked of
	Version int                 `json:"version,omitempty"` // production's, once promoted
	// OpenURL is the Fleet page's Edit tab on the draft for a site administrator, else the fleet repository's compare page
	OpenURL string `json:"open_url"`
	// EditURL, PromoteURL and TryURL are a site administrator's, while there is something to promote
	EditURL    string `json:"edit_url,omitempty"`
	PromoteURL string `json:"promote_url,omitempty"`
	TryURL     string `json:"try_url,omitempty"` // only when runner containers run on this machine
	// Promoters names the site administrators who promote it, for anyone else
	Promoters *AgentGitFleetPromoters `json:"promoters,omitempty"`
}

// AgentGitFleetFile is one file a task's fleet draft changes
type AgentGitFleetFile struct {
	Path string `json:"path"`
	Op   string `json:"op"` // create, update or delete
}

// AgentGitFleetPromoters names up to three active site administrators, and how many more there are
type AgentGitFleetPromoters struct {
	Names []string `json:"names"`
	More  int      `json:"more"`
}

// GetPipelines is the draft's pipelines, none for no draft.
func (d *AgentGitCIDraft) GetPipelines() []*AgentGitDraftPipeline {
	if d == nil {
		return nil
	}
	return d.Pipelines
}

// AgentGitDraftPipeline is one pipeline file a task's draft adds or changes
type AgentGitDraftPipeline struct {
	File     string `json:"file"`
	Name     string `json:"name"`
	Tag      string `json:"tag"` // newdraft or draft
	StartsOn string `json:"starts_on"`
	// RunsAs names who its agent, prompt and tool nodes act as: starter, or the when-no-starter people; empty without such nodes
	RunsAs    []string `json:"runs_as,omitempty"`
	Nodes     []string `json:"nodes"` // the first ones, in file order
	NodeCount int      `json:"node_count"`
	// Events are what starts it, for the page to name
	Events []AgentGitDraftEvent `json:"-"`
}

// AgentGitDraftEvent is one event that starts a draft's pipeline, with its branches or crons
type AgentGitDraftEvent struct {
	Type   string
	Detail []string
}

// AgentGitPull is an agent task's pull request
type AgentGitPull struct {
	Index int64  `json:"index"`
	Title string `json:"title"`
	// State is open, merged or closed
	State string `json:"state"`
	URL   string `json:"url"`
	// Checks is the state of its required checks as a merge weighs them while it is open, pending without any
	Checks           string `json:"checks,omitempty"`
	Approvals        int    `json:"approvals"`
	ChangesRequested int    `json:"changes_requested"`
	// MergedAt is when it merged, for a merged one
	MergedAt *time.Time `json:"merged_at,omitempty"`
}

// AgentPendingSave is a save of work an agent task used that isn't uploaded yet
type AgentPendingSave struct {
	// Operation and Reason are only for the task's driver and repo admins
	Operation string `json:"operation,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

// AgentEventPage is a page of a task's durable events, in seq order. Next is the seq to ask for after, 0 at the head.
type AgentEventPage struct {
	Events []map[string]any `json:"events"`
	Next   int64            `json:"next"`
}

// AgentCommandResult is what an agent task operation answered
type AgentCommandResult struct {
	Index    int64  `json:"index"`
	Seq      int64  `json:"seq"`
	Status   string `json:"status"`
	Replayed bool   `json:"replayed"`
	// PRIndex is the pull request Open pull request opened or recorded
	PRIndex int64 `json:"pr_index,omitempty"`
	// Title is the title a rename left, as the task keeps it
	Title string `json:"title,omitempty"`
	// Reason is why Open pull request left the task's own repo without one, when its added repos got theirs
	Reason string `json:"reason,omitempty"`
	// Repos are Open pull request's answer for each added repo the caller can read
	Repos []*AgentCommandRepoPull `json:"repos,omitempty"`
	// Run is the Merge all run a click started
	Run string `json:"run,omitempty"`
}

// AgentCommandRepoPull is an added repo's pull request as Open pull request answers it
type AgentCommandRepoPull struct {
	// Repo is the added repo's owner/name
	Repo string `json:"repo"`
	// PRIndex is its pull request, only for readers of its pull requests
	PRIndex int64 `json:"pr_index,omitempty"`
	// Reason is why this call opened none: not_ready, collision, missing, gone, removed, not_found, invalid,
	// added_repo_private, refused, no_pulls (the driver can't open pull requests there), nothing_ahead, no_branch,
	// no_base, unknown, forbidden or error
	Reason string `json:"reason,omitempty"`
}

// CreateAgentTaskOption starts a task with its first instruction
type CreateAgentTaskOption struct {
	Title      string `json:"title"`
	BaseBranch string `json:"base_branch"`
	// the ID of one of your agents the task runs as; with neither it nor engine, your first Coding agent
	Agent int64 `json:"agent,omitempty"`
	// instead of an agent, an engine to run as a one-off pick, with no instructions and the engine's default effort
	Engine string `json:"engine,omitempty"`
	// with engine: empty for the engine's default, else letters, digits and ._:/[]- not starting with a punctuation mark
	Model string `json:"model,omitempty"`
	// the IDs of your agents that review each build turn, at most 8; left out, your first 8 Reviewers
	Reviewers []int64 `json:"reviewers,omitempty"`
	Text      string  `json:"text"`
	// how the first turn runs: plan (the default) or build, which creates the task branch; the UI calls build Work and starts in it
	Mode string `json:"mode"`
	// Attachments are UUIDs of your uploads through the repo's agents attachments route, sent with the first instruction
	Attachments []string `json:"attachments,omitempty"`
	// the issues the task starts linked to, at most 10, each once
	Issues []AgentLinkIssueOption `json:"issues,omitempty"`
	// other repositories the task changes, at most 9, each once
	Repos []AgentTaskRepoOption `json:"repos,omitempty"`
}

// AgentTaskRepoOption adds a repository to a task, which then changes it on a branch of its own
type AgentTaskRepoOption struct {
	// the repository as owner/name: one you can push to and use agents in, not the task's own
	Repo string `json:"repo"`
	// in a repository more people can read than the task's, the generic name its branch and pull request take,
	// needed there
	Name string `json:"name,omitempty"`
	// that name as you were shown it, its number included (such as 17-add-refunds): when the add would now name it
	// otherwise it is refused with 409 name_changed, which gives the new one
	Expect string `json:"expect,omitempty"`
}

// AgentTaskRepoNameOption names one of a task's added repositories
type AgentTaskRepoNameOption struct {
	// the repository as owner/name, as it is now or as it was when added
	Repo string `json:"repo"`
}

// AgentLinkIssueOption links an issue to a task, or changes whether a linked one closes on merge
type AgentLinkIssueOption struct {
	// the ID of an issue (not a pull request) you can read, in any repository
	IssueID int64 `json:"issue_id"`
	// whether the task's pull request closes the issue on merge; on when left out
	Closes *bool `json:"closes,omitempty"`
}

// AgentIssueLink is a task's link to an issue you can read
type AgentIssueLink struct {
	IssueID int64 `json:"issue_id"`
	// the issue's repository as owner/name
	Repository string    `json:"repository"`
	Number     int64     `json:"number"`
	Title      string    `json:"title"`
	State      StateType `json:"state"`
	HTMLURL    string    `json:"html_url"`
	// whether the task's pull request closes the issue on merge
	Closes bool `json:"closes"`
}

// AgentLinkedTask is an agent task linked to an issue, which you can read
type AgentLinkedTask struct {
	// the task's repository as owner/name
	Repository string `json:"repository"`
	Index      int64  `json:"index"`
	Title      string `json:"title"`
	Status     string `json:"status"`
	HTMLURL    string `json:"html_url"`
	// whether the task's pull request closes the issue on merge
	Closes bool `json:"closes"`
}

// AgentLinkedTaskPage is a page of the agent tasks linked to an issue, newest first. Next is the before to ask for the
// next page with, 0 at the end.
type AgentLinkedTaskPage struct {
	Tasks []*AgentLinkedTask `json:"tasks"`
	Next  int64              `json:"next"`
}

// AgentEpic is an epic: an issue with a checklist of step issues and a project board, made by an agent task
type AgentEpic struct {
	Index int64  `json:"index"`
	State string `json:"state"` // ready, or incomplete when some steps couldn't be made
	// the task that made it, 0 once deleted or when you can't read the repository's tasks
	TaskIndex int64            `json:"task_index"`
	Steps     []*AgentEpicStep `json:"steps"`
	Done      int              `json:"done"`
	// the numbers of the steps an incomplete epic is missing
	Missing []int `json:"missing,omitempty"`
	// nil without a board, or when you can't see it
	Project *AgentEpicProject `json:"project"`
	// why the board isn't the owner's: repo (in the repository), none (projects off) or deleted
	ProjectNote string `json:"project_note,omitempty"`
	// the epic's checklist couldn't be written last time
	ChecklistStale bool               `json:"checklist_stale"`
	Autopilot      AgentEpicAutopilot `json:"autopilot"`
}

// AgentEpicAutopilot is an epic's auto pilot: whether it is on, as whom, and why it last stopped
type AgentEpicAutopilot struct {
	On bool `json:"on"`
	// the pilot's login while it is on
	Pilot string `json:"pilot,omitempty"`
	// swagger:strfmt date-time
	Since *time.Time `json:"since,omitempty"`
	// the task it follows, 0 when none or when you can't read the repository's tasks
	TaskIndex int64 `json:"task_index,omitempty"`
	// the last stop, null when it never stopped
	Stopped *AgentEpicPilotStop `json:"stopped"`
}

// AgentEpicPilotStop is why auto pilot last stopped
type AgentEpicPilotStop struct {
	// checks_failed, merge_blocked, step_failed, needs_you, plan_ready, question, access_lost, task_deleted, transferred, done or off
	Reason string `json:"reason"`
	// the step it stopped at, 0 when none was left
	Step int `json:"step"`
	// swagger:strfmt date-time
	At time.Time `json:"at"`
}

// AgentEpicAutopilotOption switches an epic's auto pilot
type AgentEpicAutopilotOption struct {
	On bool `json:"on"`
}

// AgentEpicStep is one step of an epic
type AgentEpicStep struct {
	Number  int    `json:"number"`
	Index   int64  `json:"index"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"` // todo, doing or done
}

// AgentEpicProject is an epic's project board
type AgentEpicProject struct {
	ID      int64  `json:"id"`
	Title   string `json:"title"`
	HTMLURL string `json:"html_url"`
}

// AgentSettingsOption sets what the task's next turns run as and who reviews them
type AgentSettingsOption struct {
	// the ID of one of your agents the next turns run as; left out with engine, the task keeps its agent
	Agent int64 `json:"agent,omitempty"`
	// instead of an agent, an engine to run as a one-off pick, with no instructions and the engine's default effort
	Engine string `json:"engine,omitempty"`
	// with engine: empty for the engine's default
	Model string `json:"model,omitempty"`
	// the IDs of the agents that review each build turn, at most 8, each yours or already the task's; left out, the
	// task keeps its own
	Reviewers []int64 `json:"reviewers,omitempty"`
	// whether they review each build turn; left out, the task keeps its setting
	Reviews *bool `json:"reviews,omitempty"`
	// the digest of the repo's MCP servers (its .mcp.json) as they stand, to allow them for the task, or empty to take
	// that back; left out, the task keeps its own
	MCPAllowed *string `json:"mcp_allowed,omitempty"`
}

// AgentTitleOption renames the task. Its branch and pull request keep their names.
type AgentTitleOption struct {
	// 1 to 80 characters on one line
	Title string `json:"title"`
}

// AgentMessageOption sends the driver's next instruction
type AgentMessageOption struct {
	Text string `json:"text"`
	// plan or build
	Mode     string `json:"mode"`
	AfterSeq int64  `json:"after_seq"`
	// Attachments are UUIDs of your uploads through the task page's attachments route, sent with the message
	Attachments []string `json:"attachments,omitempty"`
}

// AgentCommentOption adds a comment, which never reaches the engine
type AgentCommentOption struct {
	Text string `json:"text"`
}

// AgentPlanOption edits the plan; RevisionID is the revision it edits
type AgentPlanOption struct {
	RevisionID string `json:"revision_id"`
	Text       string `json:"text"`
	// the job's steps when it is to be an epic, 2 to 20; left out keeps the revision's, empty drops them
	Steps *[]AgentPlanStep `json:"steps,omitempty"`
}

// AgentPlanStep is one step of a plan that is to be an epic: its issue's title and what it does
type AgentPlanStep struct {
	Title string `json:"title"`
	Text  string `json:"text,omitempty"`
}

// AgentApprovePlanOption approves the latest plan revision
type AgentApprovePlanOption struct {
	RevisionID string `json:"revision_id"`
}

// AgentAnswerOption answers a pending tool approval
type AgentAnswerOption struct {
	// allow_once, allow_task, allow_all or deny
	Decision string `json:"decision"`
}

// AgentResumeOption resumes a stopped or failed task
type AgentResumeOption struct {
	AfterSeq int64 `json:"after_seq"`
}

// AgentTakeoverOption takes over a waiting task from its driver
type AgentTakeoverOption struct {
	DriverID int64 `json:"driver_id"`
}

// AgentOpenPROption records the pull request opened from the task branch
type AgentOpenPROption struct {
	// PRIndex records a pull request opened elsewhere from the task branch to its base; without it the server opens one
	PRIndex int64 `json:"pr_index"`
}

// AgentError is a refused agent task operation. Message never repeats request content.
type AgentError struct {
	// a code from docs/anorak/agents.md, such as stale, invalid_transition or too_large
	Error   string `json:"error"`
	Message string `json:"message"`
	// on a stale refusal, the current value of the expected field the request named
	Current map[string]any `json:"current,omitempty"`
	// on not_connected, the page where the person connects the engine
	ConnectURL string `json:"connect_url,omitempty"`
}

// AgentRunner is an agent host. Level is instance, org or repo, or person for a person's own host on the server.
type AgentRunner struct {
	ID          int64                `json:"id"`
	Name        string               `json:"name"`
	Level       string               `json:"level"`
	Version     string               `json:"version"`
	Protocol    int                  `json:"protocol"`
	Sandbox     string               `json:"sandbox"`
	MaxParallel int                  `json:"max_parallel"`
	Engines     []*AgentRunnerEngine `json:"engines"`
	LastOnline  time.Time            `json:"last_online_at"`
	// BlockedWorkspaces counts the workspaces the host can't safely recover, which its admin needs to check
	BlockedWorkspaces int       `json:"blocked_workspaces"`
	Created           time.Time `json:"created_at"`
	// State is active, or retiring once it is removed: it takes no new work and goes once what it holds is saved or removed
	// enum: active,retiring
	State      string                 `json:"state"`
	Retirement *AgentRunnerRetirement `json:"retirement,omitempty"`
}

// AgentRunnerRetirement is where a retiring agent host stands
type AgentRunnerRetirement struct {
	ID    string    `json:"id"`
	Since time.Time `json:"since"`
	// Complete is whether the host registered everything it holds
	Complete bool `json:"complete"`
	// Records counts what it registered, and Resolved what of it is saved or removed
	Records  int `json:"records"`
	Resolved int `json:"resolved"`
	// PendingSaves counts the saves of its work not uploaded yet
	PendingSaves int64 `json:"pending_saves"`
	// Turns counts the turns it ran that aren't stopped yet
	Turns int64 `json:"turns"`
	// WaitingFor is what it still waits for: upgrade (its version can't account for what it holds), inventory, records,
	// saves, turns
	WaitingFor []string `json:"waiting_for"`
}

// AgentRunnerRetirementRecord is something a retiring agent host holds or held that isn't saved or removed yet
type AgentRunnerRetirementRecord struct {
	PersonID   int64  `json:"person_id"`
	OSUser     string `json:"os_user"`
	RepoID     int64  `json:"repo_id"`
	Kind       string `json:"kind"`
	Task       int64  `json:"task,omitempty"`
	Gen        int64  `json:"gen"`
	Quarantine string `json:"quarantine,omitempty"`
	State      string `json:"state,omitempty"`
	// Blocker is why its admin needs to act before it can be saved or removed
	Blocker *AgentBlocker `json:"blocker,omitempty"`
	// ObservedAt is when the host last reported it, if it has since registering it
	ObservedAt *time.Time `json:"observed_at,omitempty"`
	// Save is the state of the save of its work, if there is one
	// enum: pending,complete,empty,cancelled
	Save string `json:"save,omitempty"`
}

// ForgetAgentRunnerOption names the retirement a retiring agent host is forgotten under
type ForgetAgentRunnerOption struct {
	// RetirementID is the retirement the host showed, so a confirmation never forgets it under a later one
	// required: true
	RetirementID string `json:"retirement_id"`
}

// AgentBlocker is why an agent host's admin needs to act on a workspace
type AgentBlocker struct {
	Code   string    `json:"code"`
	Detail string    `json:"detail,omitempty"`
	Since  time.Time `json:"since"`
}

// AgentRunnerEngine is an engine a runner reports
type AgentRunnerEngine struct {
	Name    string   `json:"name"`
	Version string   `json:"version"`
	Logins  []string `json:"logins"`
}

// AgentRunnerRegistrationToken registers one agent runner, once, before it expires
type AgentRunnerRegistrationToken struct {
	ID int64 `json:"id"`
	// only returned when the token is created
	Token   string    `json:"token,omitempty"`
	Created time.Time `json:"created_at"`
	Expires time.Time `json:"expires_at"`
}

// AgentRepoHost is the agent host a repository's agents run on, and the hosts it may pick from
type AgentRepoHost struct {
	// null when the repository has none, can no longer use the one it picked, or runs its agents in each person's own
	// container
	Host *AgentRunner `json:"host"`
	// personal when each person's tasks run in their own agent host on the server, which only a multi-user install has
	RunsIn AgentRunsIn    `json:"runs_in"`
	Usable []*AgentRunner `json:"usable"`
}

// SetAgentRepoHostOption picks a repository's agent host, or has its agents run in each person's own container
type SetAgentRepoHostOption struct {
	// one of the hosts the repository may use, or 0 for none; ignored when runs_in is personal
	HostID int64 `json:"host_id"`
	// personal runs the repository's agents in each person's own container, on a multi-user install only; host, or
	// leaving it out, picks host_id
	RunsIn AgentRunsIn `json:"runs_in"`
}

// AgentRunsIn is where a repository's agents run.
//   - "host": on the repository's agent host
//   - "personal": each person's tasks in their own agent host on the server
//
// swagger:enum AgentRunsIn
type AgentRunsIn string

const (
	AgentRunsInHost     AgentRunsIn = "host"
	AgentRunsInPersonal AgentRunsIn = "personal"
)

// AgentSavedWork is agent work saved on the server, read-only, when its person lost access to a host or the host
// retired
type AgentSavedWork struct {
	ID int64 `json:"id"`
	// PersonID is whose work it is, 0 for a copy its host couldn't tell whose, which only admins see
	PersonID int64  `json:"person_id"`
	Kind     string `json:"kind"`
	// Reason is why it was saved
	// enum: removed,moved,transferred,remapped,retired,cleared
	Reason   string    `json:"reason"`
	Tasks    []int64   `json:"tasks"`
	Branch   string    `json:"branch,omitempty"`
	Head     string    `json:"head,omitempty"`
	Size     int64     `json:"size"`
	Checksum string    `json:"checksum"`
	Saved    time.Time `json:"saved_at"`
	// Refs are the bundle's refs under their original names, shown for one save
	Refs        []*AgentSavedRef `json:"refs,omitempty"`
	DownloadURL string           `json:"download_url"`
}

// AgentSavedRef is a ref saved in a bundle
type AgentSavedRef struct {
	Name string `json:"name"`
	SHA  string `json:"sha"`
}

// AgentTaskPin is whether you pinned a task
type AgentTaskPin struct {
	Pinned bool `json:"pinned"`
}

// AgentAttachment is a file you uploaded for your next message, or for a task's first instruction
type AgentAttachment struct {
	UUID string `json:"uuid"`
}

// AgentSendUpstreamOption sends a task's work upstream
type AgentSendUpstreamOption struct {
	// HeadSHA is the head the preview showed: a branch that moved since answers 409 stale
	HeadSHA string `json:"head_sha"`
}

// AgentUpstreamCommit is one of the task's commits not upstream yet
type AgentUpstreamCommit struct {
	SHA     string `json:"sha"`
	Summary string `json:"summary"`
	Author  string `json:"author"`
}

// AgentUpstreamPreview is what sending a task upstream would do, or why it can't
type AgentUpstreamPreview struct {
	Upstream   string                `json:"upstream"`    // owner/name, where the pull request opens
	Target     string                `json:"target"`      // owner/name pushed to: the upstream or a fork
	BaseBranch string                `json:"base_branch"` // the pull request's base on the upstream
	HeadBranch string                `json:"head_branch"`
	HeadSHA    string                `json:"head_sha,omitempty"`
	Commits    []AgentUpstreamCommit `json:"commits"`
	More       bool                  `json:"more,omitempty"` // there are more than the commits listed
	PRNumber   int64                 `json:"pr_number,omitempty"`
	PRURL      string                `json:"pr_url,omitempty"`
	PRState    string                `json:"pr_state,omitempty"`  // open, closed or merged, as GitHub last told it
	PRChecks   string                `json:"pr_checks,omitempty"` // success, pending or failure; empty without checks
	PRApproved int                   `json:"pr_approvals,omitempty"`
	PRChanges  int                   `json:"pr_changes_requested,omitempty"`
	// Blocker is why nothing can be sent: closed, no_sign_in, no_branch, no_upstream_base or nothing_to_send
	Blocker string `json:"blocker,omitempty"`
	MaySend bool   `json:"may_send"` // the doer may send it: the task's driver or a repository admin
}

// AgentRepoPicker is what the repo picker of a composer or a task's Repos card lists
type AgentRepoPicker struct {
	// Blocked is set when the task can't take other repositories at all: not_available, pipeline_task or project_mode
	Blocked string `json:"blocked,omitempty"`
	// NameDefault is the generic name a more open repository's branch and pull request take, from the task's title
	NameDefault string `json:"name_default"`
	// NameIssue is the issue number a more open repository's name starts with; absent, it starts with the task's number
	NameIssue int64 `json:"name_issue,omitempty"`
	// Found are the search's repositories, those that can be added first; Picked the picks asked about, in order
	Found  []*AgentRepoPick `json:"found"`
	Picked []*AgentRepoPick `json:"picked"`
}

// AgentRepoPick is one repository the picker lists
type AgentRepoPick struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
	Owner    string `json:"owner"`
	Name     string `json:"name"`
	// Visibility is public, internal or private
	Visibility string `json:"visibility"`
	// WhyNot is why it can't be added, empty when it can: no_push, no_agents, private_home_open, archived, mirror,
	// hidden, fleet, pipelines, in_task, too_many, no_base or collision
	WhyNot string `json:"why_not,omitempty"`
	// MorePrivate is set when some reader of the task's repository may be unable to read this one
	MorePrivate bool `json:"more_private,omitempty"`
	// MoreOpen is set when some reader of this one may be unable to read the task's repository, so its branch and
	// pull request take a generic name, PublicName (such as 17-add-refunds; the branch is task/<PublicName>)
	MoreOpen   bool   `json:"more_open,omitempty"`
	PublicName string `json:"public_name,omitempty"`
}
