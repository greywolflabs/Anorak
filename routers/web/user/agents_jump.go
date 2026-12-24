// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package user

import (
	"net/http"

	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	"gitea.dev/services/context"
)

const tplAgentsJump templates.TplName = "user/agents_jump"

// AgentsJump is the jump box's rows (templates/base/jump_box.tmpl): with nothing typed what waits for the doer and
// their latest tasks, less the one whose page it is opened on (task), else their tasks whose title holds q. Every opening
// asks again.
func AgentsJump(ctx *context.Context) {
	if !ShowsAgentsHome(ctx) {
		if !ctx.Written() {
			ctx.NotFound(nil)
		}
		return
	}
	jump, err := shared_anorak.LoadJump(ctx, ctx.FormTrim("q"), shared_anorak.ParseJumpOpen(ctx.FormString("task")))
	if err != nil {
		ctx.ServerError("LoadJump", err)
		return
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.Data["Jump"] = jump
	ctx.HTML(http.StatusOK, tplAgentsJump)
}
