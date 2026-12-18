// Copyright 2026 GreyWolf Labs. All rights reserved.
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
	// set when the Drive is on a share and this file's bytes are there
	OnShare bool `json:"on_share,omitempty"`
	// "added" or "changed" when that happened on the share since anyone opened the file; null otherwise
	Outside *string `json:"outside"`
	// where a file on a share lives: "smb" or "folder"
	Place string `json:"place,omitempty"`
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
	// set for the share's version of a file at the time, whose bytes Anorak didn't keep: it has no content to download
	OnShare bool `json:"on_share,omitempty"`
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
	// on a Drive on a share, the names right in this folder the Drive doesn't show, and why
	Skipped []*DriveSkipped `json:"skipped,omitempty"`
}

// DriveSkipped is a name on a Drive's share that the Drive doesn't show
type DriveSkipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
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

// DriveStorage is where a Drive's files live: this server, a Samba share, or a folder on the server
type DriveStorage struct {
	// "server", "smb" or "folder"
	Kind string `json:"kind"`
	// the share as smb://host[:port]/share, or the folder's absolute path; empty for this server
	Address string `json:"address,omitempty"`
	// the folder in the share the Drive uses, empty for the whole share
	SubFolder string `json:"sub_folder,omitempty"`
	// the login's user name, only for those who can change the storage
	UserName string `json:"user_name,omitempty"`
	// "ok", "unreachable", "login_refused", "copying_to", "copying_back" or "copy_stopped"; empty for this server
	State string `json:"state,omitempty"`
	// swagger:strfmt date-time
	LastOK *time.Time `json:"last_ok,omitempty"`
	// swagger:strfmt date-time
	LastCheck *time.Time `json:"last_check,omitempty"`
	// why the share can't be used: in detail for those who can change the storage, in plain words for everyone else
	Message string `json:"message,omitempty"`
	// whether you can connect, edit or switch back the Drive's storage
	CanManage bool `json:"can_manage"`
	// when the background check asks the share next
	// swagger:strfmt date-time
	NextCheck *time.Time `json:"next_check,omitempty"`
	// the names on the share the Drive doesn't show, and why
	Skipped []*DriveSkipped `json:"skipped,omitempty"`
	// set when the last check stopped at [anorak.docs] SHARE_MAX_FILES: only this many files are searched
	Capped int64 `json:"capped,omitempty"`
	// why changes on the share start no pipelines, only for those who can change the storage
	TriggerPaused string `json:"trigger_paused,omitempty"`
	// empty folders on the share, as the last whole check saw them: switching back leaves them out
	EmptyFolders int64 `json:"empty_folders,omitempty"`
	// a copy of the Drive's files onto the share or back, running or stopped: the Drive is read-only meanwhile
	Copy *DriveCopy `json:"copy,omitempty"`
	// the files kept on this server from before the Drive moved onto its share, only for those who can change the storage
	Backup *DriveBackup `json:"backup,omitempty"`
	// after a cancelled copy onto the share: the files already copied there, which are left there
	LeftOnShare int64 `json:"left_on_share,omitempty"`
}

// DriveCopy is a copy of a Drive's files onto its share ("to_share") or back to this server ("back")
type DriveCopy struct {
	// "to_share" or "back"
	Direction string `json:"direction"`
	// true when a file failed: the copy waits for retry or cancel
	Stopped bool `json:"stopped"`
	// files and Deleted files the copy takes, how many are done and how many failed
	Total  int64 `json:"total"`
	Done   int64 `json:"done"`
	Failed int64 `json:"failed"`
	// who started it, and when
	StartedBy string `json:"started_by"`
	// swagger:strfmt date-time
	StartedAt *time.Time `json:"started_at,omitempty"`
	// why the first file that failed did
	Reason string `json:"reason,omitempty"`
}

// DriveBackup is what a Drive keeps on this server of its files from before it moved onto its share
type DriveBackup struct {
	Files int64 `json:"files"`
	// bytes, with their earlier versions
	Size int64 `json:"size"`
}

// DriveStorageOption is a share to test or connect: a Samba share with its login, or a folder on the server
type DriveStorageOption struct {
	// "smb" or "folder"
	Kind string `json:"kind" binding:"Required"`
	// smb://host[:port]/share[/folder], \\host\share[\folder] or //host/share[/folder]; or the folder's absolute path
	Address string `json:"address" binding:"Required"`
	// a folder in the share, joined to the address's own
	SubFolder string `json:"sub_folder"`
	// the Samba login's user name, DOMAIN\user accepted; empty for a guest login
	UserName string `json:"user_name"`
	// the Samba login's password, never shown again; left empty when editing the login keeps the saved one
	Password string `json:"password"`
	// a Drive with files: keep the copies on this server as a backup once every file is on the share (the default),
	// or false to delete them, and their earlier versions, then
	KeepBackup *bool `json:"keep_backup,omitempty"`
}

// DriveStorageTest is what a connection test found
type DriveStorageTest struct {
	// whether Anorak reached and listed the share or folder
	Reached bool `json:"reached"`
	// files and folders at the top level
	Files   int `json:"files"`
	Folders int `json:"folders"`
	// free bytes, -1 when the share won't say
	Free int64 `json:"free"`
	// whether Anorak could make and remove a file there
	CanWrite bool `json:"can_write"`
	// what stopped the test: "unreachable", "login_refused", "not_found", "not_writable", "no_space" or "other"
	Error string `json:"error,omitempty"`
	// the reason, in words
	Message string `json:"message,omitempty"`
	// for a Drive with files, names the share has already: up to 5, Anorak's copy saved under "as"
	Clashes []*DriveClash `json:"clashes,omitempty"`
	// how many names the share has already, in all
	ClashCount int `json:"clash_count,omitempty"`
}

// DriveClash is a file whose name the share has already
type DriveClash struct {
	Name string `json:"name"`
	// the name Anorak's copy is saved under, such as "budget (from Anorak).xlsx"
	As string `json:"as"`
}
