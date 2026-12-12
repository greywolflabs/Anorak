// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package setting

import (
	"errors"
	"net/http"

	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/templates"
	shared_anorak "gitea.dev/routers/web/shared/anorak"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

const tplSettingsMemory templates.TplName = "user/settings/memory"

var globalNotes = []memory.Note{memory.NoteUser, memory.NoteMemory}

func renderMemory(ctx *context.Context) {
	review, err := anorak_service.GetMemoryReviewSettings(ctx, ctx.Doer.ID)
	if err != nil {
		ctx.ServerError("GetMemoryReviewSettings", err)
		return
	}
	ctx.Data["MemoryReview"] = review
	all, err := anorak_service.UserModelChoices(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("UserModelChoices", err)
		return
	}
	reviewEngines := anorak_service.MemoryReviewEngines()
	choices := make([]anorak_service.EngineChoices, 0, len(reviewEngines))
	for _, engine := range reviewEngines {
		choices = append(choices, anorak_service.WithReviewDefault(anorak_service.ChoicesFor(all, engine)))
	}
	shared_anorak.ModelPicker(ctx, choices)
	ctx.Data["MemoryReviewEngines"] = reviewEngines
	ctx.Data["Title"] = ctx.Tr("agents.memory.title")
	ctx.Data["PageIsSettingsMemory"] = true
	ctx.Data["MemoryAction"] = setting.AppSubURL + "/user/settings/memory"
	ctx.HTML(http.StatusOK, tplSettingsMemory)
}

// Memory is Settings → Memory: the doer's USER.md and MEMORY.md, which their agents keep.
func Memory(ctx *context.Context) {
	if shared_anorak.MemoryPage(ctx, 0, globalNotes...) {
		renderMemory(ctx)
	}
}

// MemoryReviewPost saves whether the owner's turns get a background memory review, and on which models.
func MemoryReviewPost(ctx *context.Context) {
	if ok, err := anorak_service.HasMemory(ctx, ctx.Doer); err != nil {
		ctx.ServerError("HasMemory", err)
		return
	} else if !ok {
		ctx.NotFound(nil)
		return
	}
	s := &anorak_service.MemoryReviewSettings{On: ctx.FormBool("on"), Models: map[string]anorak_service.MemoryReviewModel{}}
	for _, engine := range anorak_service.MemoryReviewEngines() {
		s.Models[engine] = anorak_service.MemoryReviewModel{Model: ctx.FormTrim(engine + "_model"), Effort: ctx.FormTrim(engine + "_effort")}
	}
	if err := anorak_service.SetMemoryReviewSettings(ctx, ctx.Doer.ID, s); err != nil {
		if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok {
			ctx.Flash.Error(ctx.Tr("agents.memory.review_not_saved", ae.Msg))
		} else {
			ctx.ServerError("SetMemoryReviewSettings", err)
			return
		}
	} else {
		ctx.Flash.Success(ctx.Tr("agents.memory.review_saved"))
	}
	ctx.Redirect(setting.AppSubURL + "/user/settings/memory")
}

// MemoryPost saves a global note, or undoes its latest change.
func MemoryPost(ctx *context.Context) {
	if shared_anorak.MemoryPost(ctx, 0, globalNotes...) && shared_anorak.MemoryPage(ctx, 0, globalNotes...) {
		renderMemory(ctx)
	} else if !ctx.Written() {
		ctx.Redirect(setting.AppSubURL + "/user/settings/memory")
	}
}
