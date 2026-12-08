// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// TaskSnapshot is the repo's other tasks as a turn's engine gets them when the turn starts, as reference only, never as
// instructions.
type TaskSnapshot struct {
	Tasks []TaskSummary `json:"tasks"`
	// LeftOut counts the tasks the snapshot doesn't hold, which a lookup still reaches.
	LeftOut int `json:"left_out,omitzero"`
}

// TaskSummary is one task of a snapshot.
type TaskSummary struct {
	Index      int64        `json:"index"`
	Title      string       `json:"title"`
	Status     Status       `json:"status"`
	Archived   bool         `json:"archived,omitzero"` // done, but put away rather than completed
	Driver     string       `json:"driver,omitzero"`   // the name of who drives it
	Branch     string       `json:"branch,omitzero"`
	Plan       *SummaryPlan `json:"plan,omitzero"`       // its latest plan revision
	Checkpoint string       `json:"checkpoint,omitzero"` // its last checkpoint's commit
}

// TaskPage is a page of a lookup of the repo's other tasks, newest first; Next is the index to ask after, 0 at the end.
type TaskPage struct {
	Tasks []TaskSummary `json:"tasks"`
	Next  int64         `json:"next"`
}

// TaskConversationPage is a page of another task's conversation as of Head, the task's head when the first page was read.
type TaskConversationPage struct {
	Head   int64      `json:"head"`
	Events []Envelope `json:"events"`
	Next   int64      `json:"next"`
}

// SummaryPlan is a task's latest plan revision in a snapshot.
type SummaryPlan struct {
	Number   int    `json:"number"`
	Approved bool   `json:"approved"`
	Text     string `json:"text"`
}
