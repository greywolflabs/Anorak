// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package private

import (
	"net/http"

	anorak_service "gitea.dev/services/anorak"
)

// preReceiveProjectOp is the fence of the server's own push to a project's main branch.
func preReceiveProjectOp(ctx *preReceiveContext) bool {
	refusal, err := anorak_service.LandProjectOp(ctx, ctx.Doer, ctx.Repo.Permission, ctx.Repo.Repository, ctx.opts.ProjectOp, ctx.opts.RefFullNames, ctx.opts.OldCommitIDs, ctx.opts.NewCommitIDs)
	if err != nil {
		ctx.PrivateInternalErrorf("LandProjectOp: %v", err)
		return false
	}
	if refusal != "" {
		ctx.PrivateUserErrorf(http.StatusForbidden, "%s", refusal)
		return false
	}
	return true
}
