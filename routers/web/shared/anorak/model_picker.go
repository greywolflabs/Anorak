// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// ModelPicker gives a page's model pickers (templates/shared/anorak/model_picker.tmpl) the choices they offer and their
// texts.
func ModelPicker(ctx *context.Context, choices []anorak_service.EngineChoices) {
	if choices == nil {
		choices = []anorak_service.EngineChoices{}
	}
	ctx.Data["AgentModelChoices"] = choices
	ctx.Data["AgentModelTexts"] = map[string]string{
		"default":       ctx.Locale.TrString("agents.models.pick_default"),
		"default_named": ctx.Locale.TrString("agents.models.pick_default_named"),
		"unlisted":      ctx.Locale.TrString("agents.models.pick_unlisted"),
	}
}
