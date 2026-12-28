// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"time"

	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// mayReadUsage answers 404 to whom may not sign in to engines, as the REST endpoints do
func mayReadUsage(ctx *context.Context) bool {
	ok, err := anorak_service.CanConnectAgents(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("CanConnectAgents", err)
		return false
	}
	if !ok {
		ctx.NotFound(nil)
	}
	return ok
}

// AgentsUsageLimits answers what GET /api/v1/user/agents/usage/limits does, for the page's usage button.
func AgentsUsageLimits(ctx *context.Context) {
	if !mayReadUsage(ctx) {
		return
	}
	limits, err := anorak_service.UsageLimits(ctx, ctx.Doer, time.Now())
	if err != nil {
		ctx.ServerError("UsageLimits", err)
		return
	}
	ctx.JSON(http.StatusOK, limits)
}

// AgentsUsageTokens answers what GET /api/v1/user/agents/usage/tokens does, for the page's usage popup.
func AgentsUsageTokens(ctx *context.Context) {
	if !mayReadUsage(ctx) {
		return
	}
	rng, loc, bad := anorak_service.UsageTokensQuery(ctx.FormString("range"), ctx.FormString("tz"))
	if bad != "" {
		ctx.JSON(http.StatusUnprocessableEntity, api.APIError{Message: bad})
		return
	}
	tokens, err := anorak_service.UsageTokens(ctx, ctx.Doer, false, rng, loc, time.Now())
	if err != nil {
		ctx.ServerError("UsageTokens", err)
		return
	}
	ctx.JSON(http.StatusOK, tokens)
}
