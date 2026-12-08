// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// TeamInvite
// swagger:response TeamInvite
type swaggerResponseTeamInvite struct {
	// in:body
	Body api.TeamInvite `json:"body"`
}

// TeamInviteList
// swagger:response TeamInviteList
type swaggerResponseTeamInviteList struct {
	// in:body
	Body []api.TeamInvite `json:"body"`
}
