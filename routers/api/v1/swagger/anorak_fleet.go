// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package swagger

import api "gitea.dev/modules/structs"

// FleetStatus
// swagger:response FleetStatus
type swaggerResponseFleetStatus struct {
	// in:body
	Body api.FleetStatus `json:"body"`
}

// FleetApplyResult
// swagger:response FleetApplyResult
type swaggerResponseFleetApplyResult struct {
	// in:body
	Body api.FleetApplyResult `json:"body"`
}

// FleetApplyError
// swagger:response FleetApplyError
type swaggerResponseFleetApplyError struct {
	// in:body
	Body api.FleetApplyError `json:"body"`
}

// FleetDeployResult
// swagger:response FleetDeployResult
type swaggerResponseFleetDeployResult struct {
	// in:body
	Body api.FleetDeployResult `json:"body"`
}

// FleetTrial
// swagger:response FleetTrial
type swaggerResponseFleetTrial struct {
	// in:body
	Body api.FleetTrial `json:"body"`
}

// FleetTrialList
// swagger:response FleetTrialList
type swaggerResponseFleetTrialList struct {
	// in:body
	Body []api.FleetTrial `json:"body"`
}

// FleetTrialJobs
// swagger:response FleetTrialJobs
type swaggerResponseFleetTrialJobs struct {
	// in:body
	Body api.FleetTrialJobs `json:"body"`
}

// FleetDraft
// swagger:response FleetDraft
type swaggerResponseFleetDraft struct {
	// in:body
	Body api.FleetDraft `json:"body"`
}

// FleetDraftHead
// swagger:response FleetDraftHead
type swaggerResponseFleetDraftHead struct {
	// in:body
	Body api.FleetDraftHead `json:"body"`
}

// FleetDraftError
// swagger:response FleetDraftError
type swaggerResponseFleetDraftError struct {
	// in:body
	Body api.FleetDraftError `json:"body"`
}

// FleetPromoteCheck
// swagger:response FleetPromoteCheck
type swaggerResponseFleetPromoteCheck struct {
	// in:body
	Body api.FleetPromoteCheck `json:"body"`
}

// FleetPromoteResult
// swagger:response FleetPromoteResult
type swaggerResponseFleetPromoteResult struct {
	// in:body
	Body api.FleetPromoteResult `json:"body"`
}

// FleetVersionList
// swagger:response FleetVersionList
type swaggerResponseFleetVersionList struct {
	// in:body
	Body api.FleetVersionList `json:"body"`
}
