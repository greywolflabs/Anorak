// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import "time"

// ProjectOpEnv carries the anorak_project_op row a push of the server's own to a project's main branch is for, to the
// hooks. Only the server sets it.
const ProjectOpEnv = "ANORAK_PROJECT_OP"

// Extension kinds of a chat in a project (docs/anorak/agents.md, "The chat's record").
const (
	KindProjectAdding Kind = ExtensionPrefix + "project.adding"
	KindProjectAdded  Kind = ExtensionPrefix + "project.added"
	// KindProjectSaved is a same-files Work turn's save on the project's main branch, which the server writes from its
	// row; KindProjectUnsaved is the host's word that a completed turn's work wasn't saved, and why.
	KindProjectSaved   Kind = ExtensionPrefix + "project.saved"
	KindProjectUnsaved Kind = ExtensionPrefix + "project.unsaved"
)

// Why a completed same-files turn's work wasn't saved. Interrupted is the server's own, for a Work turn that ended
// without completing.
const (
	UnsavedClash       = "clash"
	UnsavedProtected   = "protected"
	UnsavedTooLarge    = "too_large"
	UnsavedBusy        = "busy"
	UnsavedOffHistory  = "off_history"
	UnsavedHeld        = "held"
	UnsavedInterrupted = "interrupted"
)

// MaxUnsavedPaths bounds the paths an x.project.unsaved names.
const MaxUnsavedPaths = 20

// ClashSide is whose lines an Add keeps where the chat and the project changed the same ones, empty to keep neither.
type ClashSide string

const (
	ClashChat    ClashSide = "chat"
	ClashProject ClashSide = "project"
)

// Valid reports whether an Add takes it.
func (s ClashSide) Valid() bool { return s == "" || s == ClashChat || s == ClashProject }

// ProjectFiles counts the files a commit on a project's main branch changed.
type ProjectFiles struct {
	Added   int `json:"added"`
	Changed int `json:"changed"`
	Deleted int `json:"deleted"`
}

// ProjectAdding says an Add to the project began; the row Op names says how it ended.
type ProjectAdding struct {
	Op      string    `json:"op"`
	Branch  string    `json:"branch"`
	Head    string    `json:"head"`
	OnClash ClashSide `json:"on_clash,omitzero"`
}

// ProjectAdded says the task branch's Head is in the project, by the merge commit Commit on Parent.
type ProjectAdded struct {
	Branch  string       `json:"branch"`
	Head    string       `json:"head"`
	Commit  string       `json:"commit"`
	Parent  string       `json:"parent"`
	Files   ProjectFiles `json:"files"`
	OnClash ClashSide    `json:"on_clash,omitzero"`
}

// TaskAdded is a task's latest Add to its project.
type TaskAdded struct {
	Head    string       `json:"head"`
	Commit  string       `json:"commit"`
	Files   ProjectFiles `json:"files"`
	OnClash ClashSide    `json:"on_clash,omitzero"`
	Time    time.Time    `json:"time"`
}

// ProjectSaved says a same-files Work turn's one commit is on the project's main branch, on Parent.
type ProjectSaved struct {
	Turn    string       `json:"turn"`
	Attempt string       `json:"attempt"`
	Commit  string       `json:"commit"`
	Parent  string       `json:"parent"`
	Files   ProjectFiles `json:"files"`
	Skipped int          `json:"skipped,omitzero"` // folders in the chat's folder that are git repositories of their own
}

// ProjectUnsaved says a completed same-files turn's work stayed in the chat's folder, and why.
type ProjectUnsaved struct {
	Reason  string   `json:"reason"`
	Paths   []string `json:"paths,omitzero"`   // the files that clashed
	Message string   `json:"message,omitzero"` // the main branch's protection's words
}

// Valid reports whether a host may send it.
func (u ProjectUnsaved) Valid() bool {
	switch u.Reason {
	case UnsavedClash, UnsavedProtected, UnsavedTooLarge, UnsavedBusy, UnsavedOffHistory, UnsavedHeld:
		return len(u.Paths) <= MaxUnsavedPaths && (u.Reason == UnsavedClash || len(u.Paths) == 0)
	}
	return false
}

// TaskSaved is a same-files chat's latest save.
type TaskSaved struct {
	Turn    string       `json:"turn"`
	Commit  string       `json:"commit"`
	Parent  string       `json:"parent"`
	Files   ProjectFiles `json:"files"`
	Skipped int          `json:"skipped,omitzero"`
	Time    time.Time    `json:"time"`
}

// TaskUnsaved is why a same-files chat's folder may hold work its last save doesn't.
type TaskUnsaved struct {
	Turn    string    `json:"turn"`
	Reason  string    `json:"reason"`
	Paths   []string  `json:"paths,omitzero"`
	Message string    `json:"message,omitzero"` // the main branch's protection's words
	Time    time.Time `json:"time"`
}

// A host sends a same-files Work turn's save to RunnerAPIPrefix + "/leases/{attempt}" + LeaseSavePath + "?gen=" with its
// credentials, the bundle's SHA-256 and size in SaveChecksumHeader and SaveSizeHeader, and a multipart/form-data body:
// TurnSaveMetadata in part SavePartMetadata, the turn's turn.completed as a RunnerEvent in part SavePartCompleted, then
// the bundle in part SavePartBundle (docs/anorak/agents.md, "Same files: the save").
const (
	LeaseSavePath         = "/save"
	SavePartCompleted     = "completed"
	MaxTurnSaveMetaBytes  = 64 * 1024
	MaxTurnSavePushTries  = 3
	TurnSaveCommitTrailer = "Anorak-Turn"
	TaskCommitTrailer     = "Anorak-Task"
)

// TurnSaveMetadata is what a save says of its one commit: the files are the host's count, which the server counts again.
type TurnSaveMetadata struct {
	Commit  string       `json:"commit"`
	Parent  string       `json:"parent"`
	Files   ProjectFiles `json:"files"`
	Skipped int          `json:"skipped"`
}

// TurnSaveResult is a save the server took: the commit now on the main branch.
type TurnSaveResult struct {
	Commit string        `json:"commit"`
	Review *MemoryReview `json:"review,omitzero"` // as the ack of a turn.completed has it
}

// SaveTitleBytes bounds a save commit's subject, the chat's title.
const SaveTitleBytes = 72
