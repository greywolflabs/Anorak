// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"
	"time"

	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// GetAgentUsageLimits gets your plan limits as the engines said them on your agent hosts
func GetAgentUsageLimits(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/usage/limits user userGetAgentUsageLimits
	// ---
	// summary: Get your plan limits, as each engine last said them on the agent hosts you're signed in on
	// description: Only engines that report limits (Claude and Codex signed in on a plan) have cards. Hosts whose
	//   windows all match share a card. A window whose reset time passed since its check has no percentages until
	//   the next check.
	// produces:
	// - application/json
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentUsageLimits"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	limits, err := anorak_service.UsageLimits(ctx, ctx.Doer, time.Now())
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, limits)
}

// GetAgentUsageTokens gets the tokens the turns run on your sign-ins used
func GetAgentUsageTokens(ctx *context.APIContext) {
	// swagger:operation GET /user/agents/usage/tokens user userGetAgentUsageTokens
	// ---
	// summary: Get the tokens the turns run on your sign-ins used, by day, engine, model and task
	// description: Counted per finished turn as the engine reports it, for the person whose sign-in ran it. A turn
	//   whose engine reported nothing counts as zero. Codex sub-agents count apart from their turns, as Codex does;
	//   Claude's are in their turns' counts.
	// produces:
	// - application/json
	// parameters:
	// - name: range
	//   in: query
	//   description: today, 7d (today and the 6 days before) or 30d; 7d when left out
	//   type: string
	//   enum: [today, 7d, 30d]
	// - name: tz
	//   in: query
	//   description: the IANA time zone to count days in, such as Europe/Berlin; UTC when left out
	//   type: string
	// responses:
	//   "200":
	//     "$ref": "#/responses/AgentUsageTokens"
	//   "403":
	//     "$ref": "#/responses/AgentError"
	//   "422":
	//     "$ref": "#/responses/validationError"
	rng, loc, bad := anorak_service.UsageTokensQuery(ctx.FormString("range"), ctx.FormString("tz"))
	if bad != "" {
		ctx.APIError(http.StatusUnprocessableEntity, bad)
		return
	}
	tokens, err := anorak_service.UsageTokens(ctx, ctx.Doer, ctx.PublicOnly, rng, loc, time.Now())
	if err != nil {
		ctx.APIErrorInternal(err)
		return
	}
	ctx.JSON(http.StatusOK, tokens)
}
