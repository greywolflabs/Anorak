// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

// Drive writes by a build turn's tools: docs_write, docs_move,
// docs_delete, docs_restore, artifact_copy and artifact_delete, each as the turn's driver may on the Drive tab. A card
// reads the target first (GET /leases/<attempt>/docs/state) and the call writes at what it read, so nothing that
// changed since is overwritten, moved or deleted.

// DriveWritesMax is how many Drive changes an attempt makes; the host counts them.
const DriveWritesMax = 50

// Drive change ops, POST /leases/<attempt>/docs/change.
const (
	DriveOpMove           = "move"            // a file or folder to To
	DriveOpDelete         = "delete"          // a file or folder to Deleted files
	DriveOpRestore        = "restore"         // a kept revision of a file as its new one
	DriveOpRestoreDeleted = "restore_deleted" // a file in Deleted files, or with Group its whole delete, back
	DriveOpArtifactCopy   = "artifact_copy"   // a revision of a task's artifact into the Drive as a new file
	DriveOpArtifactDelete = "artifact_delete" // a task's artifact, for good
)

// DriveState is what a path holds as a card reads it: a file (Kind "file", with its latest revision), a folder (Kind
// "folder", Files at any depth and Print, a fingerprint of them all), a file in Deleted files (Kind "deleted"), or
// nothing (Kind "missing").
type DriveState struct {
	Kind       string `json:"kind"`
	Path       string `json:"path,omitzero"`
	Revision   int    `json:"revision,omitzero"`
	RevisionID int64  `json:"revision_id,omitzero"`
	Size       int64  `json:"size,omitzero"`
	MediaType  string `json:"media_type,omitzero"`
	Writer     string `json:"writer,omitzero"`
	Files      int    `json:"files,omitzero"`
	Print      string `json:"print,omitzero"`
	Group      int    `json:"group,omitzero"`   // a deleted file's: how many files its delete still has in Deleted files
	Expires    string `json:"expires,omitzero"` // a deleted file's, RFC 3339
	// a file on a Drive on a share: Outside is added or changed when its latest version came from another computer and
	// nobody opened it since, ShareVersion a short form of the version the share had last
	OnShare      bool   `json:"on_share,omitzero"`
	Outside      string `json:"outside,omitzero"`
	ShareVersion string `json:"share_version,omitzero"`
	// a file's kept revisions, newest first, which docs_restore names by number
	Kept []DriveKeptRevision `json:"kept,omitzero"`
}

// DriveKeptRevision is one of a file's kept revisions.
type DriveKeptRevision struct {
	Number int   `json:"number"`
	ID     int64 `json:"id"`
}

// Drive state kinds.
const (
	DriveStateFile    = "file"
	DriveStateFolder  = "folder"
	DriveStateDeleted = "deleted"
	DriveStateMissing = "missing"
)

// DriveChange is one change. Path is the file or folder it acts on (for artifact ops, the artifact's path among Task's,
// a task number), To where it goes. ExpectRevision or ExpectFolder pin it to what the card read: the server refuses
// with 409 conflict when the target changed since.
type DriveChange struct {
	Op             string `json:"op"`
	Scope          string `json:"scope,omitzero"`
	Path           string `json:"path,omitzero"`
	To             string `json:"to,omitzero"`
	Task           int64  `json:"task,omitzero"`
	Revision       int64  `json:"revision,omitzero"` // a revision's ID: restore's and artifact_copy's
	Deleted        int64  `json:"deleted,omitzero"`  // restore_deleted's file in Deleted files
	Group          bool   `json:"group,omitzero"`
	ExpectRevision int64  `json:"expect_revision,omitzero"`
	ExpectFolder   string `json:"expect_folder,omitzero"`
}

// DriveChangeAnswer is what a change or a write answers: the paths it now holds, Revision the file's latest revision
// number after a write, restore or copy, Unchanged when a write added nothing.
type DriveChangeAnswer struct {
	Paths     []string `json:"paths"`
	Revision  int      `json:"revision,omitzero"`
	Unchanged bool     `json:"unchanged,omitzero"`
	BinDays   int      `json:"bin_days,omitzero"` // how long what went to Deleted files stays restorable
}

// DriveDeletedFile is a file in a Drive's Deleted files, as GET /leases/<attempt>/docs/deleted lists them.
type DriveDeletedFile struct {
	ID            int64  `json:"id"`
	Path          string `json:"path"`
	Size          int64  `json:"size"`
	Deleted       string `json:"deleted"` // RFC 3339
	Expires       string `json:"expires"` // RFC 3339
	Group         int64  `json:"group"`
	DeletedFolder string `json:"deleted_folder,omitzero"`
}
