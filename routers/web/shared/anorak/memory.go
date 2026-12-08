// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"

	"gitea.dev/modules/anorak/memory"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The Memory pages of docs/anorak/agents.md ("Memory"): the instance owner's, and nobody else's, to see, edit, undo
// and restore changes of their notes: USER.md and MEMORY.md on Settings → Memory, a repo's under its AI tab.

func memoryOwner(ctx *context.Context) bool {
	ok, err := anorak_service.MemoryOwner(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("MemoryOwner", err)
		return false
	}
	if !ok {
		ctx.NotFound(nil)
	}
	return ok
}

// MemoryPage puts a Memory page's notes in ctx.Data, or answers 404 to anyone but the instance owner.
func MemoryPage(ctx *context.Context, repoID int64, notes ...memory.Note) bool {
	return memoryPage(ctx, repoID, notes...) != nil
}

func memoryPage(ctx *context.Context, repoID int64, notes ...memory.Note) []anorak_service.MemoryNoteView {
	if !memoryOwner(ctx) {
		return nil
	}
	head, views, err := anorak_service.ReadMemoryNotes(ctx, ctx.Doer, repoID, memory.Note(ctx.FormString("older")), ctx.FormString("change"), notes...)
	if err != nil {
		ctx.ServerError("ReadMemoryNotes", err)
		return nil
	}
	ctx.Data["MemoryHead"] = head
	ctx.Data["MemoryNotes"] = views
	return views
}

// MemoryPost saves one of the page's notes from its text, undoes its latest change or restores it as a change left it. It answers whether the page
// renders again, as for a refused save, which keeps the owner's text in the box, beside the note as it is now when
// the note changed since the page was loaded; otherwise the caller goes back to the page, unless ctx was answered.
func MemoryPost(ctx *context.Context, repoID int64, notes ...memory.Note) bool {
	if !memoryOwner(ctx) {
		return false
	}
	n := memory.Note(ctx.FormString("note"))
	if !n.Valid() || (n == memory.NoteRepo) != (repoID > 0) {
		ctx.NotFound(nil)
		return false
	}
	if commit := ctx.FormString("restore"); commit != "" {
		err := anorak_service.RestoreMemoryChange(ctx, ctx.Doer, n, repoID, commit, ctx.FormString("base"))
		switch ae, refused := errors.AsType[*anorak_service.AgentError](err); {
		case refused && ae.Code == "stale":
			ctx.Flash.Error(ctx.Tr("agents.memory.restore_stale"))
		case refused:
			ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg))
		case err != nil:
			ctx.ServerError("RestoreMemoryChange", err)
		default:
			ctx.Flash.Success(ctx.Tr("agents.memory.restored"))
		}
		return false
	}
	if commit := ctx.FormString("undo"); commit != "" {
		err := anorak_service.UndoMemoryChange(ctx, ctx.Doer, n, repoID, commit)
		switch ae, refused := errors.AsType[*anorak_service.AgentError](err); {
		case refused && ae.Code == "undo_stale":
			ctx.Flash.Error(ctx.Tr("agents.memory.undo_stale"))
		case refused:
			ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg))
		case err != nil:
			ctx.ServerError("UndoMemoryChange", err)
		default:
			ctx.Flash.Success(ctx.Tr("agents.memory.undone"))
		}
		return false
	}
	text := ctx.FormString("text")
	err := anorak_service.SetMemoryNote(ctx, ctx.Doer, n, repoID, text, ctx.FormString("base"))
	ae, refused := errors.AsType[*anorak_service.AgentError](err)
	switch {
	case err == nil:
		ctx.Flash.Success(ctx.Tr("agents.memory.saved"))
		return false
	case !refused:
		ctx.ServerError("SetMemoryNote", err)
		return false
	case ae.Code == "stale":
		ctx.Flash.Error(ctx.Tr("agents.memory.stale"), true)
	default:
		ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg), true)
	}
	views := memoryPage(ctx, repoID, notes...)
	for i := range views { // the page's own, so the text box shows the owner's text
		if views[i].Note == n {
			if ae.Code == "stale" {
				views[i].Saved = views[i].Text
			}
			views[i].Text = text
		}
	}
	return views != nil
}
