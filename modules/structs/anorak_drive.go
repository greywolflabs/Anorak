// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// DriveFile is a file in a Drive, or an artifact of an agent task
type DriveFile struct {
	ID     int64  `json:"id"`
	Path   string `json:"path"`
	Folder string `json:"folder"`
	Name   string `json:"name"`
	// the artifact's task number, 0 for a Drive file
	Task int64 `json:"task,omitempty"`
	// the artifact's title, as its task named it
	Title     string `json:"title,omitempty"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	// the latest revision's number
	Revision   int   `json:"revision"`
	RevisionID int64 `json:"revision_id"`
	// swagger:strfmt date-time
	Updated time.Time `json:"updated"`
	// who wrote the latest revision
	Writer *User `json:"writer,omitempty"`
	// set when the write added nothing, as the content was the latest revision's already
	Unchanged bool `json:"unchanged,omitempty"`
	// the kept revisions, newest first, on a single file's read
	Revisions []*DriveRevision `json:"revisions,omitempty"`
}

// DriveRevision is one kept revision of a Drive file or an artifact
type DriveRevision struct {
	ID        int64  `json:"id"`
	Number    int    `json:"number"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
	SHA256    string `json:"sha256"`
	// swagger:strfmt date-time
	Created time.Time `json:"created"`
	// the person, or the driver whose agent task wrote it
	Doer *User `json:"doer,omitempty"`
	// the number of the agent task that wrote it, 0 for a person; set only for a task of the Drive's repository the caller may read
	Task int64 `json:"task,omitempty"`
}

// DriveFolderEntry is a folder inside a listed folder
type DriveFolderEntry struct {
	Path string `json:"path"`
	Name string `json:"name"`
	// how many files it holds, at any depth
	Files int `json:"files"`
}

// DriveFolder lists a Drive folder: its folders and the files right in it
type DriveFolder struct {
	Path    string              `json:"path"`
	Folders []*DriveFolderEntry `json:"folders"`
	Files   []*DriveFile        `json:"files"`
}

// DriveArtifactTask is an agent task with its artifacts, newest change first
type DriveArtifactTask struct {
	Task  int64  `json:"task"`
	Title string `json:"title"`
	// swagger:strfmt date-time
	Updated   time.Time    `json:"updated"`
	Artifacts []*DriveFile `json:"artifacts"`
}

// MoveDriveOption moves or renames a Drive file or folder
type MoveDriveOption struct {
	// the new path in the same Drive
	To string `json:"to" binding:"Required"`
}

// RestoreDriveOption writes a kept revision's content as a Drive file's new revision
type RestoreDriveOption struct {
	Revision int64 `json:"revision" binding:"Required"`
	// when set, refuse unless this is still the file's latest revision
	BaseRevision int64 `json:"base_revision,omitempty"`
}

// CopyDriveArtifactOption copies a revision of an artifact into the repository's Drive as a new file
type CopyDriveArtifactOption struct {
	// the new file's path in the Drive; a path that has a file is refused
	To string `json:"to" binding:"Required"`
	// the revision's ID, the latest when left out
	Revision int64 `json:"revision,omitempty"`
}

// DriveDeletedFile is a file in a Drive's Deleted files, restorable until it expires
type DriveDeletedFile struct {
	DriveFile
	// swagger:strfmt date-time
	Deleted time.Time `json:"deleted"`
	// the person, or the driver whose agent task deleted it
	Deleter *User `json:"deleter,omitempty"`
	// the number of the agent task that deleted it; set only for a task of the Drive's repository the caller may read
	DeleterTask int64 `json:"deleter_task,omitempty"`
	// shared by the files of one delete; restore with group set puts them all back
	Group int64 `json:"group"`
	// the folder deleted with it, empty for a file deleted alone
	DeletedFolder string `json:"deleted_folder,omitempty"`
	// when it is deleted for good
	// swagger:strfmt date-time
	Expires time.Time `json:"expires"`
}

// RestoreDriveDeletedOption puts a file in Deleted files back
type RestoreDriveDeletedOption struct {
	// where to: empty for where it was; with group, the new path of the folder deleted with it. A path a file has is refused
	To string `json:"to,omitempty"`
	// put back every file of the same delete still in Deleted files
	Group bool `json:"group,omitempty"`
}
