// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// ActionApproval is the approval of an Actions job that runs a pipeline's approval node
type ActionApproval struct {
	ID    int64 `json:"id"`
	RunID int64 `json:"run_id"`
	JobID int64 `json:"job_id"`
	// the node's job id in its file
	Node string `json:"node"`
	// waiting, approved, rejected, timed_out, cancelled or unapprovable
	Status  string `json:"status"`
	Message string `json:"message"`
	// who could approve when it started
	Approvers []string  `json:"approvers"`
	Deadline  time.Time `json:"deadline"`
	// whether the caller may decide it now
	CanDecide bool `json:"can_decide"`
	// why the caller can't decide it, when it waits and they can't
	Why       string     `json:"why,omitempty"`
	DecidedBy string     `json:"decided_by,omitempty"`
	DecidedAt *time.Time `json:"decided_at,omitempty"`
	Comment   string     `json:"comment,omitempty"`
	// why no one could approve it, for unapprovable
	Reason string `json:"reason,omitempty"`
}

// DecideActionApprovalOption approves or rejects a waiting approval
type DecideActionApprovalOption struct {
	// approve or reject
	// required: true
	Decision string `json:"decision"`
	// at most 1000 characters, kept with the decision and passed to later jobs
	Comment string `json:"comment"`
	// the approval a read gave: another one waiting on the job answers 409
	ApprovalID int64 `json:"approval_id"`
}
