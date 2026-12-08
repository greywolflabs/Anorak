// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// RepoPublicAccess
// swagger:response RepoPublicAccess
type swaggerResponseRepoPublicAccess struct {
	// in:body
	Body api.RepoPublicAccess `json:"body"`
}

// ActionsTokenPermissions
// swagger:response ActionsTokenPermissions
type swaggerResponseActionsTokenPermissions struct {
	// in:body
	Body api.ActionsTokenPermissions `json:"body"`
}

// LFSObjectList
// swagger:response LFSObjectList
type swaggerResponseLFSObjectList struct {
	// in:body
	Body []api.LFSObject `json:"body"`
}
