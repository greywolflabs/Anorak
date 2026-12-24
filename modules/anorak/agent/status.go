// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package agent holds the Anorak agents contract shared by the server and the agent runner: event envelopes and
// kinds, the task lifecycle, turn identity and the runner protocol. docs/anorak/agents.md is the specification.
// It imports no gitea.dev package except modules/json, see TestImports.
package agent

import (
	"fmt"
	"slices"
)

type Phase string

const (
	PhasePlan  Phase = "plan"
	PhaseBuild Phase = "build"
)

// WorkspaceMode is where a repo's agents write code: a worktree per task, or one project folder per person. A chat in
// a project can also work on the project's same files, in a folder of its own with no branch, saved when a turn ends.
type WorkspaceMode string

const (
	WorkspaceWorktree  WorkspaceMode = "worktree"
	WorkspaceProject   WorkspaceMode = "project"
	WorkspaceSameFiles WorkspaceMode = "same_files" // a task's only, never a repo's setting
)

// OrDefault is the mode, or the worktree mode for a task or setting from before modes existed. A host from before
// same files reads that mode as a worktree too, which is why it is never handed such a turn.
func (m WorkspaceMode) OrDefault() WorkspaceMode {
	if m == WorkspaceProject || m == WorkspaceSameFiles {
		return m
	}
	return WorkspaceWorktree
}

// Valid reports whether a repo's setting may be the mode.
func (m WorkspaceMode) Valid() bool { return m == WorkspaceWorktree || m == WorkspaceProject }

// WorkspaceKind is which of a person's folders a turn uses: a task's own build folder, a task's planning copy, or the
// person's project folder for the repo.
type WorkspaceKind string

const (
	WorkspaceBuild         WorkspaceKind = "build"
	WorkspacePlan          WorkspaceKind = "plan"
	WorkspaceProjectFolder WorkspaceKind = "project"
	// WorkspaceMirror is a person's mirror of the repo on the host, which the folders are made from.
	WorkspaceMirror WorkspaceKind = "mirror"
)

// WorkspaceKindOf is the folder a turn of the mode uses: planning always reads the code in a copy of its own.
func WorkspaceKindOf(workspace WorkspaceMode, mode Phase) WorkspaceKind {
	switch {
	case mode != PhaseBuild:
		return WorkspacePlan
	case workspace.OrDefault() == WorkspaceProject:
		return WorkspaceProjectFolder
	}
	return WorkspaceBuild
}

type Status string

const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusNeedsYou  Status = "needs_you"
	StatusPlanReady Status = "plan_ready"
	StatusIdle      Status = "idle"
	StatusStopped   Status = "stopped"
	StatusFailed    Status = "failed"
	StatusDone      Status = "done"
)

var AllStatuses = []Status{
	StatusQueued, StatusRunning, StatusNeedsYou, StatusPlanReady,
	StatusIdle, StatusStopped, StatusFailed, StatusDone,
}

func (s Status) Valid() bool {
	return slices.Contains(AllStatuses, s)
}

// IsActive reports whether a turn is queued or running, which is when an attempt may hold a lease.
func (s Status) IsActive() bool {
	return s == StatusQueued || s == StatusRunning || s == StatusNeedsYou
}

// WaitsOnDriver reports whether the task is in the dashboard's "waiting on you" list.
func (s Status) WaitsOnDriver() bool {
	return s == StatusNeedsYou || s == StatusPlanReady || s == StatusIdle || s == StatusFailed
}

// Trigger is the status change a durable event asks for. TriggerOf derives it from an event.
type Trigger string

const (
	TriggerCreated           Trigger = "created"
	TriggerAttemptStarted    Trigger = "attempt_started"
	TriggerApprovalRequested Trigger = "approval_requested"
	TriggerApprovalAnswered  Trigger = "approval_answered"
	TriggerApprovalWithdrawn Trigger = "approval_withdrawn"
	TriggerTurnPlanReady     Trigger = "turn_plan_ready"
	TriggerTurnIdle          Trigger = "turn_idle"
	TriggerTurnFailed        Trigger = "turn_failed"
	TriggerLeaseLost         Trigger = "lease_lost"
	TriggerLeaseLostFinal    Trigger = "lease_lost_final"
	TriggerMessage           Trigger = "message"
	TriggerPlanApproved      Trigger = "plan_approved"
	TriggerPlanEdited        Trigger = "plan_edited"
	TriggerResumed           Trigger = "resumed"
	TriggerStopped           Trigger = "stopped"
	TriggerTakeover          Trigger = "takeover"
	TriggerClosed            Trigger = "closed"
	TriggerArchived          Trigger = "archived"
	TriggerReopened          Trigger = "reopened"
	TriggerReviewRequested   Trigger = "review_requested"
	TriggerReviewFixes       Trigger = "review_fixes"

	// a pull request's reviews (docs/anorak/agents.md, "Pull request reviews"): its task starts idle, and its rounds and
	// replies queue it also after a stop or a failure
	TriggerCreatedIdle         Trigger = "created_idle"
	TriggerPullReviewRequested Trigger = "pull_review_requested"
	TriggerPullReplyRequested  Trigger = "pull_reply_requested"
)

// MaxLeaseLosses is the number of lost leases in one turn that fails it instead of queueing it again.
const MaxLeaseLosses = 3

var waiting = []Status{StatusPlanReady, StatusIdle, StatusStopped, StatusFailed}

// transitions maps a trigger to the statuses it may leave and the status it gives. Created and takeover are in Next.
var transitions = map[Trigger]struct {
	from []Status
	to   *Status
}{
	TriggerAttemptStarted:    {[]Status{StatusQueued}, new(StatusRunning)},
	TriggerApprovalRequested: {[]Status{StatusRunning}, new(StatusNeedsYou)},
	TriggerApprovalAnswered:  {[]Status{StatusNeedsYou}, new(StatusRunning)},
	TriggerApprovalWithdrawn: {[]Status{StatusNeedsYou, StatusRunning}, new(StatusRunning)}, // running: the driver's answer came first
	TriggerTurnPlanReady:     {[]Status{StatusRunning}, new(StatusPlanReady)},
	TriggerTurnIdle:          {[]Status{StatusRunning}, new(StatusIdle)},
	TriggerTurnFailed:        {[]Status{StatusQueued, StatusRunning, StatusNeedsYou}, new(StatusFailed)}, // from queued when a turn cannot be dispatched
	TriggerLeaseLost:         {[]Status{StatusRunning, StatusNeedsYou}, new(StatusQueued)},
	TriggerLeaseLostFinal:    {[]Status{StatusRunning, StatusNeedsYou}, new(StatusFailed)},
	TriggerMessage:           {waiting, new(StatusQueued)},
	TriggerPlanApproved:      {waiting, new(StatusQueued)},
	TriggerPlanEdited:        {waiting, new(StatusPlanReady)},
	TriggerResumed:           {[]Status{StatusStopped, StatusFailed}, new(StatusQueued)},
	TriggerStopped:           {[]Status{StatusQueued, StatusRunning, StatusNeedsYou}, new(StatusStopped)},
	TriggerReviewRequested:   {[]Status{StatusIdle}, new(StatusQueued)}, // right after the build turn it reviews
	TriggerReviewFixes:       {[]Status{StatusIdle}, new(StatusQueued)}, // right after the review it answers
	TriggerClosed:            {[]Status{StatusQueued, StatusRunning, StatusNeedsYou, StatusPlanReady, StatusIdle, StatusStopped, StatusFailed}, new(StatusDone)},
	TriggerArchived:          {AllStatuses, new(StatusDone)},          // a completed task too
	TriggerReopened:          {[]Status{StatusDone}, new(StatusIdle)}, // whatever it was before it closed

	TriggerCreatedIdle:         {[]Status{""}, new(StatusIdle)},
	TriggerPullReviewRequested: {[]Status{StatusIdle, StatusStopped, StatusFailed}, new(StatusQueued)},
	TriggerPullReplyRequested:  {[]Status{StatusIdle, StatusStopped, StatusFailed}, new(StatusQueued)},
}

type TransitionError struct {
	From    Status
	Trigger Trigger
}

func (e *TransitionError) Error() string {
	return fmt.Sprintf("a task that is %s cannot take %s", e.From, e.Trigger)
}

// Next gives the status after trigger, or a *TransitionError when the lifecycle does not allow it. A new task has
// the empty status, which only TriggerCreated leaves.
func Next(from Status, trigger Trigger) (Status, error) {
	switch trigger {
	case TriggerCreated:
		if from == "" {
			return StatusQueued, nil
		}
	case TriggerTakeover:
		if from.IsActive() {
			return StatusQueued, nil
		}
		if from.Valid() && from != StatusDone {
			return from, nil
		}
	default:
		if t, ok := transitions[trigger]; ok && slices.Contains(t.from, from) {
			return *t.to, nil
		}
	}
	return from, &TransitionError{From: from, Trigger: trigger}
}

// StartsTurn reports whether the trigger, taken from status from, starts a new turn, whose turn.started is written
// in the same batch. A takeover of a waiting task only changes the driver.
func (t Trigger) StartsTurn(from Status) bool {
	switch t {
	case TriggerCreated, TriggerMessage, TriggerPlanApproved, TriggerResumed, TriggerReviewRequested, TriggerReviewFixes,
		TriggerPullReviewRequested, TriggerPullReplyRequested:
		return true
	case TriggerTakeover:
		return from.IsActive()
	}
	return false
}

// EndsLease reports whether the trigger ends the active lease in the same write, so its generation is stale from then on.
func (t Trigger) EndsLease() bool {
	switch t {
	case TriggerTurnPlanReady, TriggerTurnIdle, TriggerTurnFailed, TriggerLeaseLost, TriggerLeaseLostFinal,
		TriggerStopped, TriggerTakeover, TriggerClosed, TriggerArchived:
		return true
	}
	return false
}

// VoidsApproval reports whether the trigger voids a pending approval, with an approval.voided in the same batch.
func (t Trigger) VoidsApproval() bool {
	return t.EndsLease() && t != TriggerTurnPlanReady && t != TriggerTurnIdle
}

// ReadOnly reports whether a turn of the mode changes nothing: any but a build turn, also of a mode unknown here.
func (p Phase) ReadOnly() bool { return p != PhaseBuild }

// Valid says whether a turn may run in the mode: either, whatever the task's phase, since building needs no plan.
func (p Phase) Valid() bool {
	return p == PhasePlan || p == PhaseBuild
}
