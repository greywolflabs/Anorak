// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// ReleaseNotes
// swagger:response ReleaseNotes
type swaggerResponseReleaseNotes struct {
	// in:body
	Body api.ReleaseNotes `json:"body"`
}

// DeletedBranchList
// swagger:response DeletedBranchList
type swaggerResponseDeletedBranchList struct {
	// in:body
	Body []api.DeletedBranch `json:"body"`
}

// RepoWatchOptions
// swagger:response RepoWatchOptions
type swaggerResponseRepoWatchOptions struct {
	// in:body
	Body api.RepoWatchOptions `json:"body"`
}
