// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package packages

import (
	user_model "gitea.dev/models/user"

	"xorm.io/builder"
)

// FleetImagePackage is the container package the runner fleet's built images are kept in. The name is the fleet's in
// every account, as an older fleet's images can stay in a former owner's: only Anorak writes it, only site admins see it.
const FleetImagePackage = "anorak-fleet"

func IsFleetImagePackage(p *Package) bool {
	return p.Type == TypeContainer && p.LowerName == FleetImagePackage
}

// CanSeeFleetImages is a signed-in site admin, not through a token limited to public resources
func CanSeeFleetImages(doer *user_model.User, publicOnly bool) bool {
	return doer != nil && doer.IsAdmin && !publicOnly
}

func NotFleetImagesCond() builder.Cond {
	return builder.Not{builder.Eq{"package.type": TypeContainer, "package.lower_name": FleetImagePackage}}
}
