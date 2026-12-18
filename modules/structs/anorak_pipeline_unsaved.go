// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// PipelineUnsavedFile is one file of your unsaved changes, with the blob it starts from at the changes' base
type PipelineUnsavedFile struct {
	// required: true
	Path string `json:"path"`
	// create, update, rename or delete
	// required: true
	Op string `json:"op"`
	// a renamed file's path at the base
	From string `json:"from,omitempty"`
	// the file's text; left out in a list
	Content string `json:"content"`
	// the file's blob at the base; empty for a new file
	Blob string `json:"blob,omitempty"`
}

// PipelineUnsaved is your unsaved changes to one pipeline, node or MCP server file of a pipeline repository, which
// only you see
type PipelineUnsaved struct {
	// the page's file the changes belong to
	Path string `json:"path"`
	// goes up by one on every write; a write or discard names the version it read
	Version int64 `json:"version"`
	// the commit the files' blobs are from
	Base  string                 `json:"base"`
	Files []*PipelineUnsavedFile `json:"files"`
	// the files' text in bytes
	Size    int64     `json:"size"`
	Updated time.Time `json:"updated"`
	// when they're deleted unless written again
	KeptUntil time.Time `json:"kept_until"`
	// taken in from your draft branch from before
	FromOldDraft bool `json:"from_old_draft,omitempty"`
}

// PipelineDraftChange is one file a draft changes
type PipelineDraftChange struct {
	Path string `json:"path"`
	From string `json:"from,omitempty"`
	// create, update, delete or rename
	Op string `json:"op"`
}

// PipelineOldDraft is your draft branch from before Save went live, offered once as unsaved changes
type PipelineOldDraft struct {
	Branch  string                 `json:"branch"`
	Head    string                 `json:"head"`
	Base    string                 `json:"base"`
	Changes []*PipelineDraftChange `json:"changes"`
	// why it can't be taken in, such as a file unsaved changes can't hold
	Problem string `json:"problem,omitempty"`
	// a taken-back Save and ask's closed pull request
	Pull int64 `json:"pull,omitempty"`
}

// PipelineUnsavedList is everything you have unsaved in a pipeline repository, without the files' text
type PipelineUnsavedList struct {
	Unsaved  []*PipelineUnsaved `json:"unsaved"`
	OldDraft *PipelineOldDraft  `json:"old_draft,omitempty"`
	// your Save and ask branches whose pull request was closed, to take in again, newest first
	TakenBack []*PipelineOldDraft `json:"taken_back,omitempty"`
}

// PutPipelineUnsavedOption writes your unsaved changes to one page's file
type PutPipelineUnsavedOption struct {
	// the version you read, 0 when you had none; another answers 409 with the stored changes
	Version int64 `json:"version"`
	// the commit the files' blobs are from
	// required: true
	Base string `json:"base"`
	// at most 200 files and 5 MiB, each within 1 MiB
	// required: true
	Files []*PipelineUnsavedFile `json:"files"`
}

// ImportPipelineOldDraftOption takes your draft branch from before, or a taken-back Save and ask, in as unsaved changes
type ImportPipelineOldDraftOption struct {
	// the offer's branch; empty for your draft from before
	Branch string `json:"branch,omitempty"`
	// the branch's head you read
	// required: true
	Head string `json:"head"`
}

// TakeBackPipelineAskOption closes your Save and ask pull request and takes its changes in as unsaved changes again
type TakeBackPipelineAskOption struct {
	// the pull request's number
	// required: true
	Pull int64 `json:"pull"`
	// its branch's head you read
	// required: true
	Head string `json:"head"`
}

// PipelineTakeBack is a taken-back Save and ask: its changes as unsaved changes again, or why they couldn't come in (the
// branch is then offered in taken_back)
type PipelineTakeBack struct {
	Unsaved []*PipelineUnsaved `json:"unsaved"`
	Problem string             `json:"problem,omitempty"`
}

// PipelineUnsavedPick names one of your unsaved changes, at the version you read
type PipelineUnsavedPick struct {
	// the page's file the changes are kept under
	// required: true
	Path string `json:"path"`
	// required: true
	Version int64 `json:"version"`
}

// SavePipelineUnsavedOption picks your unsaved changes to check, save, or save and ask about, together as one version
type SavePipelineUnsavedOption struct {
	// required: true
	Rows []*PipelineUnsavedPick `json:"rows"`
	// the version's note; the suggested one when empty
	Note string `json:"note"`
	// for Save and ask: the people and teams to ask, from the check's candidates
	Reviewers []int64 `json:"reviewers"`
	Teams     []int64 `json:"teams"`
	// production's head the check read: when given, a production that moved since refuses
	Head string `json:"head"`
}

// TryPipelineUnsavedOption runs a pipeline once as production with some of your unsaved changes on it, as Try draft does
type TryPipelineUnsavedOption struct {
	// required: true
	Rows []*PipelineUnsavedPick `json:"rows"`
	// the pipeline file to run, as the changes leave it
	// required: true
	File string `json:"file"`
	// the code repository it runs in; may be left out when there's only one
	RepoID int64 `json:"repo_id"`
	// the code ref it runs on (refs/heads/x, refs/tags/x or refs/pull/N/head); the repository's default branch when empty
	Ref string `json:"ref"`
	// the pipeline's inputs
	Params map[string]any `json:"params"`
}

// UndoPipelineSaveOption puts production back to the version before a save
type UndoPipelineSaveOption struct {
	// the commit the save made, which must still be production's head
	// required: true
	Commit    string  `json:"commit"`
	Note      string  `json:"note"`
	Reviewers []int64 `json:"reviewers"`
	Teams     []int64 `json:"teams"`
}

// PipelineReviewCandidate is a person or team who can be asked to review
type PipelineReviewCandidate struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Team bool   `json:"team,omitempty"`
}

// PipelineUnsavedCheck is what saving the picked unsaved changes would do
type PipelineUnsavedCheck struct {
	// production's head the check read, which Save checks again
	Head string `json:"head"`
	// the suggested note
	Title   string                      `json:"title"`
	Files   []*PipelineUnsavedCheckFile `json:"files"`
	CanSave bool                        `json:"can_save"`
	// why Save can't put them live now
	Why    string `json:"why,omitempty"`
	CanAsk bool   `json:"can_ask"`
	// approvals production asks for before changes go live
	Approvals  int64                      `json:"approvals"`
	Candidates []*PipelineReviewCandidate `json:"candidates"`
}

// PipelineSaved is the version a save made
type PipelineSaved struct {
	Commit string `json:"commit"`
	// the commit before it, which an undo puts back
	Previous string `json:"previous"`
	Version  int    `json:"version,omitempty"`
	// by saved pipeline file, the pipeline repository's own default branch, when its next push runs it
	NextPush map[string]string `json:"next_push,omitempty"`
	// by saved pipeline file, the linking code repositories you can read whose next push to their default branch runs it
	NextPushIn map[string][]*PipelineNextPush `json:"next_push_in,omitempty"`
}

// PipelineNextPush is a code repository whose next push to its default branch runs a saved pipeline
type PipelineNextPush struct {
	// the code repository's full name
	Repo string `json:"repo"`
	// its default branch
	Branch string `json:"branch"`
}

// PipelinePromotion is the pull request that takes changes into production
type PipelinePromotion struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
	// it merges later: once approved, or once production's rules let it
	Waiting bool `json:"waiting"`
	// what it waits for, besides a review
	Why string `json:"why,omitempty"`
}

// PipelineFileCaller is a node of a pipeline file that uses a node or MCP server file
type PipelineFileCaller struct {
	File string `json:"file"`
	Node string `json:"node"`
}

// PipelineStartsOnChange is what a save changes in what starts a repository's own pipeline
type PipelineStartsOnChange struct {
	// the events it starts on that are new, gone or changed
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	// the page's one line for what starts it after the save
	Summary string `json:"summary,omitempty"`
	// the code repository's default branch, when its next push runs it
	NextPush string `json:"next_push,omitempty"`
	// in a shared pipeline repository: on or off, when the save turns runs here so
	RunsHere string `json:"runs_here,omitempty"`
}

// PipelineStartsInChange is what a save changes in what starts a pipeline in the code repositories linking its
// pipeline repository that you can read; those you can't read aren't checked
type PipelineStartsInChange struct {
	// where it starts after the save, or with stops, where it starts now
	Repos []*PipelineStartsInRepo `json:"repos"`
	// the events it starts on that are new, gone or changed, the same in each repository
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
	Changed []string `json:"changed"`
	// deleted or moved away: it stops starting in repos
	Stops bool `json:"stops,omitempty"`
}

// PipelineStartsInRepo is a code repository a pipeline starts in
type PipelineStartsInRepo struct {
	// the code repository's full name
	Repo string `json:"repo"`
	// its start rule there is on, which that repository's admins switch
	On bool `json:"on"`
	// the repository's default branch, when its next push runs it
	NextPush string `json:"next_push,omitempty"`
}

// PipelineUnsavedCheckFile is one file a save changes and what that changes
type PipelineUnsavedCheckFile struct {
	Path string `json:"path"`
	From string `json:"from,omitempty"`
	Op   string `json:"op"`
	// the nodes it changes
	Changed []string `json:"changed"`
	// a node or MCP server file's users after the save
	UsedBy   []*PipelineFileCaller   `json:"used_by,omitempty"`
	StartsOn *PipelineStartsOnChange `json:"starts_on,omitempty"`
	StartsIn *PipelineStartsInChange `json:"starts_in,omitempty"`
}
