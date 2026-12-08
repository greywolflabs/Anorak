// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// GenerateReleaseNotesOption asks for release notes of the pull requests merged since the previous tag
type GenerateReleaseNotesOption struct {
	// the new release's tag
	// required: true
	TagName string `json:"tag_name" binding:"Required;GitRefName;MaxSize(255)"`
	// the branch or commit the tag is made at when it doesn't exist yet
	Target string `json:"target_commitish" binding:"MaxSize(255)"`
	// the tag to start from; needed once the repository has releases
	PreviousTag string `json:"previous_tag" binding:"MaxSize(255)"`
}

// ReleaseNotes are generated release notes, as Markdown
type ReleaseNotes struct {
	Content string `json:"content"`
}

// DeletedBranch is a deleted branch the repository can restore
type DeletedBranch struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	CommitSHA string `json:"commit_sha"`
	DeletedBy string `json:"deleted_by"`
	// swagger:strfmt date-time
	DeletedAt time.Time `json:"deleted_at"`
}

// EditTimeEstimateOption sets an issue's or pull request's time estimate
type EditTimeEstimateOption struct {
	// in seconds, as an issue's time_estimate; 0 removes it
	Seconds int64 `json:"seconds"`
}

// RepoWatchOptions is how you watch a repository
type RepoWatchOptions struct {
	// watch (every event), participate (only what you take part in or are mentioned in), ignore (nothing), or custom
	// (the events below)
	// required: true
	Mode         string `json:"mode"`
	Issues       bool   `json:"issues"`
	PullRequests bool   `json:"pull_requests"`
	Releases     bool   `json:"releases"`
}

// ApproveChecksOption approves every Actions run of a commit that waits for approval
type ApproveChecksOption struct {
	// required: true
	CommitSHA string `json:"commit_sha" binding:"Required"`
	// the waiting runs you saw; the request is refused with 409 when the runs waiting now differ
	RunIDs []int64 `json:"run_ids"`
}
