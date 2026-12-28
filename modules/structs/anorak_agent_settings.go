// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// AgentRepoWorkspace is where a repository's new tasks write code
type AgentRepoWorkspace struct {
	// WorkspaceMode is worktree (each task its own copy) or project (the repository's one folder)
	WorkspaceMode string `json:"workspace_mode"`
}

// AgentRepoUpstream is a repository's upstream on GitHub and how Anorak signs in to it
type AgentRepoUpstream struct {
	Upstream string `json:"upstream"` // owner/name on github.com
	// Kind is fine_grained, classic or app; empty without a sign-in
	Kind       string     `json:"kind"`
	TokenHint  string     `json:"token_hint,omitempty"`  // a token's last four characters
	TokenLogin string     `json:"token_login,omitempty"` // a token's login, or the app's slug
	AppID      int64      `json:"app_id,omitempty"`
	Fork       string     `json:"fork,omitempty"` // owner/name, when work goes to that fork
	CheckedAt  *time.Time `json:"checked_at,omitempty"`
	FetchedAt  *time.Time `json:"fetched_at,omitempty"`
	FetchError string     `json:"fetch_error,omitempty"`
}

// AgentRepoUpstreamOption is how Anorak signs in to a repository's upstream: a token, or a GitHub App's ID and key
type AgentRepoUpstreamOption struct {
	// Token is a fine-grained or classic personal access token
	Token  string `json:"token,omitempty"`
	AppID  int64  `json:"app_id,omitempty"`
	AppKey string `json:"app_key,omitempty"` // the app's PEM private key
	// Fork is owner/name of a fork to push to instead of the upstream
	Fork string `json:"fork,omitempty"`
}

// AgentMemory is your memory notes, at the store's head
type AgentMemory struct {
	// Head is the store's head, which an edit or restore sends back as base
	Head  string             `json:"head"`
	Notes []*AgentMemoryNote `json:"notes"`
}

// AgentMemoryNote is one note with its latest changes
type AgentMemoryNote struct {
	Note    string               `json:"note"`  // user (USER.md), memory (MEMORY.md) or repo (your own note of a repository at /agents/memory, its shared note at /agents/memories)
	Text    string               `json:"text"`  // its entries, each after a line of §
	Gauge   string               `json:"gauge"` // how full it is
	Changes []*AgentMemoryChange `json:"changes"`
	More    bool                 `json:"more"` // older changes exist: ?older=<note> lists more
}

// AgentMemoryChange is one change of a note
type AgentMemoryChange struct {
	Commit string    `json:"commit"`
	When   time.Time `json:"when"`
	// Action is add, replace, remove, edit, undo, restore, copy (into a shared note) or move (out of a person's own note); By is task, review or owner
	Action  string   `json:"action,omitempty"`
	By      string   `json:"by,omitempty"`
	Message string   `json:"message"`
	Task    string   `json:"task,omitempty"`     // the task that made it, owner/repo#12
	TaskURL string   `json:"task_url,omitempty"` // while you can read its code
	Person  string   `json:"person,omitempty"`   // who made a shared note's change: a user's name, or Ghost
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Latest  bool     `json:"latest"`
}

// AgentMemoryNoteOption replaces a whole note
type AgentMemoryNoteOption struct {
	Text string `json:"text"`
	// Base is the head the text was read at: a note changed since answers 409 stale
	Base string `json:"base"`
}

// AgentMemoryChangeOption undoes a change, or restores a note as a change left it
type AgentMemoryChangeOption struct {
	Commit string `json:"commit"`
	// Base is the head the note was read at, for a restore
	Base string `json:"base,omitempty"`
}

// AgentMemoryReviewModel is the model a background memory review runs on, for one engine
type AgentMemoryReviewModel struct {
	Model  string `json:"model"`
	Effort string `json:"effort,omitempty"`
}

// AgentMemoryReview is whether your turns get a background memory review, and on which model per engine
type AgentMemoryReview struct {
	On     bool                               `json:"on"`
	Models map[string]*AgentMemoryReviewModel `json:"models"` // by engine: claude, codex
}

// AgentRepoDefault is your coding agent and reviewers for one repository
type AgentRepoDefault struct {
	RepoID      int64  `json:"repo_id"`
	Repository  string `json:"repository"` // owner/name
	Project     bool   `json:"project"`    // whether the repository is a project
	ProjectName string `json:"project_name,omitempty"`
	CodingAgent int64  `json:"coding_agent"` // 0 for your default
	// Reviewers are the repository's own, null for your Reviewers
	Reviewers []int64 `json:"reviewers"`
	// CodingGone and ReviewersGone name what was deleted from the row, until it's set again
	CodingGone    string `json:"coding_gone,omitempty"`
	ReviewersGone string `json:"reviewers_gone,omitempty"`
}

// CreateAgentProjectOption makes a project
type CreateAgentProjectOption struct {
	// Name is one line of 1 to 100 characters
	// required: true
	Name string `json:"name"`
	// Color and Icon are how it shows in your task list, as for a repository; left out, none is picked
	Color string `json:"color,omitempty"`
	Icon  string `json:"icon,omitempty"`
}

// AgentRepoDefaultOption changes your defaults for one repository; what it leaves out stays
type AgentRepoDefaultOption struct {
	CodingAgent *int64 `json:"coding_agent"` // 0 for your default
	// ReviewersMode is yours (your Reviewers) or only (the reviewers given)
	ReviewersMode string  `json:"reviewers_mode"`
	Reviewers     []int64 `json:"reviewers"`
}

// AgentRepoPullReviews is how a repository reviews its pull requests
type AgentRepoPullReviews struct {
	Enabled bool `json:"enabled"`
	// RunAs is the person whose AI login the reviews use and whose name they post under, null while nobody was picked
	RunAs     *User                `json:"run_as"`
	Reviewers []*AgentPullReviewer `json:"reviewers"`
	// CountApproval counts a review's Looks good as the run_as person's approval
	CountApproval    bool `json:"count_approval"`
	SkipDrafts       bool `json:"skip_drafts"`
	ReviewNewCommits bool `json:"review_new_commits"`
}

// AgentPullReviewAskOption asks for a fresh review of a pull request (review) or says yes to one from a fork (yes),
// for the head the page showed
type AgentPullReviewAskOption struct {
	// Action is review or yes
	// required: true
	Action string `json:"action"`
	// Head is the full commit ID of the head you looked at
	// required: true
	Head string `json:"head"`
}

// AgentPullReviewAnswer is the pull request's review state after a request
type AgentPullReviewAnswer struct {
	// State is the pull request's review state, as the anorak-review check and the page show it
	State string `json:"state"`
	// Queued is whether a request waits on the pull request
	Queued bool `json:"queued"`
	// AlreadyQueued is whether this request changed nothing in the one already queued
	AlreadyQueued bool `json:"already_queued"`
}

// AgentSuggestionApplied is the commit that applied a review's suggested change
type AgentSuggestionApplied struct {
	// SHA is the commit on the pull request's head branch
	SHA string `json:"sha"`
	// By is the login of the person who applied it
	By string `json:"by"`
	// swagger:strfmt date-time
	AppliedAt time.Time `json:"applied_at"`
}

// AgentFixStarted is the task Fix with an agent made for a review's suggested change
type AgentFixStarted struct {
	// Task is the task's number in the repository
	Task int64 `json:"task"`
}

// AgentPullReviewer is one of the run_as person's agents that reviews pull requests
type AgentPullReviewer struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Engine string `json:"engine"`
	Model  string `json:"model"`
}

// AgentRepoPullReviewsOption changes a repository's pull request reviews; fields left out stay as they are
type AgentRepoPullReviewsOption struct {
	Enabled *bool `json:"enabled"`
	// RunAs is a user name, and only ever your own
	RunAs *string `json:"run_as"`
	// Reviewers are IDs of your agents in your Reviewers list, at most 8; only the run_as person sets them
	Reviewers *[]int64 `json:"reviewers"`
	// CountApproval is only the run_as person's to set
	CountApproval    *bool `json:"count_approval"`
	SkipDrafts       *bool `json:"skip_drafts"`
	ReviewNewCommits *bool `json:"review_new_commits"`
}
