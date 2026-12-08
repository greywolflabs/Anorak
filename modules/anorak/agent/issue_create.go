// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// The create_issue runner tool (docs/anorak/agents.md, "The create_issue tool").

// Limits of create_issue.
const (
	MaxToolIssues     = 20 // issues a task creates with the tool
	MaxNewIssueTitle  = 255
	MaxNewIssueBody   = 64 * 1024
	MaxIssueLabels    = 10
	MaxIssueCallIDLen = 128
)

// IssueCreate is a create_issue call, POST /leases/<attempt>/issues's body. Repo is "" or the task's repo, or a pipeline
// repo the task's repo links, by full name. Closes nil is on. CallID is the engine's call, so a retry answers the issue
// already made.
type IssueCreate struct {
	Title  string   `json:"title"`
	Body   string   `json:"body,omitzero"`
	Labels []string `json:"labels,omitempty"`
	Repo   string   `json:"repo,omitzero"`
	Closes *bool    `json:"closes,omitzero"`
	CallID string   `json:"call_id"`
}

// IssueCreatedAnswer is what create_issue answers: the issue, whether the task is linked to it, and the labels left out
// because the driver can't set labels there.
type IssueCreatedAnswer struct {
	Number        int64    `json:"number"`
	Repo          string   `json:"repo"`
	URL           string   `json:"url"`
	Linked        bool     `json:"linked"`
	LabelsLeftOut []string `json:"labels_left_out,omitempty"`
}
