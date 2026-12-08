// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package structs

import "time"

// TeamInvite is a team's invite sent by email, waiting for its link to be opened
type TeamInvite struct {
	ID      int64  `json:"id"`
	Email   string `json:"email"`
	Inviter string `json:"inviter"`
	// swagger:strfmt date-time
	Created time.Time `json:"created_at"`
}

// CreateTeamInviteOption emails an invite to join a team
type CreateTeamInviteOption struct {
	// required: true
	Email string `json:"email" binding:"Required"`
}
