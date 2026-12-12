// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// FleetDraft is a draft of the instance runner fleet: yours, or an agent task's
type FleetDraft struct {
	// the fleet repository, "" before the fleet's first save
	Repository string `json:"repository"`
	// the draft's branch in it
	Branch string `json:"branch"`
	// the draft's head, "" while there is none
	Head string `json:"head"`
	// production's head: the fleet repository's default branch
	Production string `json:"production"`
	// where the draft left production
	Base string `json:"base"`
	// production took changes since the draft left it: update the draft before promoting it
	ProductionMoved bool       `json:"production_moved"`
	SavedAt         *time.Time `json:"saved_at,omitempty"`
	// the files in runners/ the draft changes
	Changes []*FleetDraftChange `json:"changes"`
	// the Fleet page's files at the draft's head, or production's without a draft, with the blob each save starts from
	Files []*FleetDraftFile `json:"files"`
	// why runners/ can't be read there, "" when it can
	Problems string `json:"problems,omitempty"`
	// the agent task whose draft this is
	Task *FleetTaskDraft `json:"task,omitempty"`
	// the draft's open pull request into production, waiting for approvals
	Pull *FleetDraftPull `json:"pull,omitempty"`
	// the agent tasks' drafts in the fleet repository
	TaskDrafts []*FleetTaskDraft `json:"task_drafts"`
}

// FleetDraftChange is one file a draft changes
type FleetDraftChange struct {
	Path string `json:"path"`
	// a rename's old path
	From string `json:"from,omitempty"`
	// create, update, delete or rename
	Op string `json:"op"`
}

// FleetDraftFile is one of the Fleet page's files
type FleetDraftFile struct {
	Path    string `json:"path"`
	Blob    string `json:"blob"`
	Content string `json:"content"`
}

// FleetTaskDraft is an agent task's draft of the fleet
type FleetTaskDraft struct {
	Branch string `json:"branch"`
	TaskID int64  `json:"task_id"`
	Title  string `json:"title"`
	Agent  string `json:"agent"`
	Driver *User  `json:"driver"`
}

// FleetDraftPull is a draft's or Restore's open pull request into production
type FleetDraftPull struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
	// waiting, changes, blocked or approved
	State string `json:"state,omitempty"`
	// it merges by itself once production's rules let it
	Auto bool `json:"auto,omitempty"`
}

// FleetDraftFileOption is one file of a save
type FleetDraftFileOption struct {
	// runners/fleet.yaml or runners/templates/<name>.yaml
	// required: true
	Path string `json:"path" binding:"Required"`
	// create, update or delete
	// required: true
	Op      string `json:"op" binding:"Required"`
	Content string `json:"content"`
	// the blob the file started from, as GET /admin/actions/fleet/draft answers it; "" for create
	Blob string `json:"blob"`
}

// SaveFleetDraftOption saves changes into a draft of the fleet
type SaveFleetDraftOption struct {
	// the draft: yours when empty, else an agent task's you drive
	Branch string `json:"branch"`
	// the draft's head the files were read at; empty for files read from production, which start your draft
	Head string `json:"head"`
	// required: true
	Files []*FleetDraftFileOption `json:"files" binding:"Required"`
}

// FleetDraftHead is a draft's new head
type FleetDraftHead struct {
	Head string `json:"head"`
}

// UpdateFleetDraftOption brings production's changes into a draft of the fleet
type UpdateFleetDraftOption struct {
	// the draft: yours when empty, else an agent task's you drive
	Branch string `json:"branch"`
	// the draft's head you read
	// required: true
	Head string `json:"head" binding:"Required"`
	// for each file both changed in ways that don't combine, the version to keep: mine or production
	Choices map[string]string `json:"choices"`
}

// PromoteFleetOption makes a draft of the fleet production and applies it
type PromoteFleetOption struct {
	// the draft: yours when empty, else an agent task's
	Branch string `json:"branch"`
	// the draft's head GET /admin/actions/fleet/promote answered
	// required: true
	Head string `json:"head" binding:"Required"`
	// production's head it answered; a moved production is refused
	// required: true
	Base string `json:"base" binding:"Required"`
	// the version's note; the suggested one when empty
	Note string `json:"note"`
	// the machine doesn't enforce runner limits, and that's fine
	ConfirmLimits bool `json:"confirm_limits"`
	// the fleet's peak is more than the machine has, and that's fine
	ConfirmCapacity bool `json:"confirm_capacity"`
	// people to ask, when production asks for approvals first
	Reviewers []int64 `json:"reviewers"`
	// teams to ask, when production asks for approvals first
	Teams []int64 `json:"teams"`
}

// RestoreFleetOption puts runners/ back as it was in one of the fleet's versions, as a promote
type RestoreFleetOption struct {
	// the version's commit
	// required: true
	Commit string `json:"commit" binding:"Required"`
	// production's head GET /admin/actions/fleet/restore answered; a moved production is refused
	// required: true
	Base            string  `json:"base" binding:"Required"`
	Note            string  `json:"note"`
	ConfirmLimits   bool    `json:"confirm_limits"`
	ConfirmCapacity bool    `json:"confirm_capacity"`
	Reviewers       []int64 `json:"reviewers"`
	Teams           []int64 `json:"teams"`
}

// FleetPromoteCheck is what a promote or Restore would do, as its dialog shows it
type FleetPromoteCheck struct {
	// the draft's head, or the restored version's commit
	Head string `json:"head"`
	// production's head, which the promote must still find
	Base string `json:"base"`
	// the suggested note
	Note  string              `json:"note"`
	Files []*FleetPromoteFile `json:"files"`
	// what applying it on this machine needs confirmed
	Confirms []*FleetConfirm `json:"confirms"`
	Notes    []string        `json:"notes"`
	// the version production becomes
	Version int `json:"version"`
	// runner containers start on this machine
	RunsHere bool `json:"runs_here"`
	// why nothing starts on this machine: production still takes it
	NotHere string `json:"not_here,omitempty"`
	// production asks for approvals first: who can be asked
	Review *FleetPromoteReview `json:"review,omitempty"`
}

// FleetPromoteFile is one file a promote changes
type FleetPromoteFile struct {
	Path string `json:"path"`
	From string `json:"from,omitempty"`
	Op   string `json:"op"`
	Old  string `json:"old"`
	New  string `json:"new"`
	// not text or over 64 KiB, so old and new are left out
	Binary bool `json:"binary,omitempty"`
}

// FleetConfirm is a confirmation a promote needs
type FleetConfirm struct {
	// limits or capacity
	Need string `json:"need"`
	Text string `json:"text"`
}

// FleetPromoteReview is who a promote can ask when production asks for approvals first
type FleetPromoteReview struct {
	Approvals  int64                   `json:"approvals"`
	Candidates []*FleetReviewCandidate `json:"candidates"`
}

// FleetReviewCandidate is a person or team a promote can ask
type FleetReviewCandidate struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Team bool   `json:"team,omitempty"`
}

// FleetPromoteResult is a promote or Restore: merged with its apply, or its pull request waiting for approvals
type FleetPromoteResult struct {
	Number  int64  `json:"number"`
	URL     string `json:"url"`
	Waiting bool   `json:"waiting"`
	// what it waits for besides the approvals
	Why string `json:"why,omitempty"`
	// the new version's commit and number, once merged
	Commit  string `json:"commit,omitempty"`
	Version int    `json:"version,omitempty"`
	// how its apply stands, once merged
	Apply    *FleetPromoteApply `json:"apply,omitempty"`
	RunsHere bool               `json:"runs_here"`
	NotHere  string             `json:"not_here,omitempty"`
}

// FleetPromoteApply is how a promote's apply stands: applied, building, waiting (Apply on the Status tab), refused or
// skipped
type FleetPromoteApply struct {
	State   string   `json:"state"`
	Message string   `json:"message,omitempty"`
	Needs   []string `json:"needs,omitempty"`
}

// FleetVersion is one version of the fleet: a first-parent commit on the fleet repository's default branch
type FleetVersion struct {
	Number int       `json:"number"`
	Commit string    `json:"commit"`
	Note   string    `json:"note"`
	Files  []string  `json:"files"`
	When   time.Time `json:"when"`
	// who made it: the pull request's merger, or a pushed commit's author when someone here matches
	By     *User  `json:"by,omitempty"`
	ByName string `json:"by_name"`
	// the agent whose task's draft it came from
	Agent      string   `json:"agent,omitempty"`
	ReviewedBy []string `json:"reviewed_by"`
	// its pull request, 0 for a push
	Pull int64 `json:"pull,omitempty"`
}

// FleetVersionList is a page of the fleet's versions, newest first
type FleetVersionList struct {
	Total    int             `json:"total"`
	Versions []*FleetVersion `json:"versions"`
	// your Restore waiting for approvals
	WaitingRestore *FleetDraftPull `json:"waiting_restore,omitempty"`
}

// FleetDraftError is a draft, promote or Restore refused
type FleetDraftError struct {
	Message string `json:"message"`
	// the draft or its file changed since you read it
	Stale bool   `json:"stale,omitempty"`
	File  string `json:"file,omitempty"`
	// you have a draft already: save into it
	DraftExists bool `json:"draft_exists,omitempty"`
	// production changed: update the draft first
	Behind bool `json:"behind,omitempty"`
	// files both changed that need a choice
	Conflicts []string `json:"conflicts,omitempty"`
	// the confirmations it needs: limits, capacity
	Needs []string `json:"needs,omitempty"`
	// problems in the files
	Findings []*FleetFinding `json:"findings,omitempty"`
	// what Apply would refuse
	Problems []string `json:"problems,omitempty"`
	Field    string   `json:"field,omitempty"`
	// the pull request that waits or is blocked
	Pull *FleetDraftPull `json:"pull,omitempty"`
}

// FleetFinding is a problem in a fleet file
type FleetFinding struct {
	File     string `json:"file"`
	Line     int    `json:"line,omitempty"`
	Template string `json:"template,omitempty"`
	Field    string `json:"field,omitempty"`
	Message  string `json:"message"`
}
