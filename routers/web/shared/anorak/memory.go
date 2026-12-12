// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"errors"
	"net/http"
	"slices"

	"gitea.dev/modules/anorak/memory"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The Memory pages of docs/anorak/agents.md ("Memory"): each person's own, to see, edit, undo and restore changes of
// their notes: USER.md and MEMORY.md on Settings → Memory, their own note of a repo at {repo}/agents/memory; and the
// repo's shared note, which that page shows and {repo}/settings/agents/memories changes.

func memoryOwner(ctx *context.Context) bool {
	ok, err := anorak_service.HasMemory(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("HasMemory", err)
		return false
	}
	if !ok {
		ctx.NotFound(nil)
	}
	return ok
}

// MemoryPage puts a Memory page's notes in ctx.Data, or answers 404 to anyone without memory.
func MemoryPage(ctx *context.Context, repoID int64, notes ...memory.Note) bool {
	return memoryOwner(ctx) && memoryNotes(ctx, repoID, notes...)
}

// SharedMemoryPage puts the repo's shared note in ctx.Data, to change, for a doer the routes let change it.
func SharedMemoryPage(ctx *context.Context, repoID int64) bool {
	return memoryNotes(ctx, repoID, memory.NoteRepo)
}

// RepoMemoryPage puts the repo's shared note in ctx.Data to read, its Changes included, with whether the doer may
// change it, and the doer's own note of the repo when they have memory. A ?change= link opens its change in whichever
// of the two notes made it.
func RepoMemoryPage(ctx *context.Context, repoID int64) bool {
	_, shared, err := anorak_service.ReadMemoryNotes(ctx, ctx.Doer, repoID, memory.Note(ctx.FormString("older")), ctx.FormString("change"), memory.NoteRepo)
	if err != nil {
		memoryError(ctx, "ReadMemoryNotes", err)
		return false
	}
	ctx.Data["SharedMemory"] = shared[0]
	can, err := anorak_service.CanChangeSharedMemory(ctx, ctx.Doer, repoID)
	if err != nil {
		ctx.ServerError("CanChangeSharedMemory", err)
		return false
	}
	ctx.Data["CanChangeSharedMemory"] = can
	has, err := anorak_service.HasMemory(ctx, ctx.Doer)
	if err != nil {
		ctx.ServerError("HasMemory", err)
		return false
	}
	return !has || memoryNotes(ctx, repoID, memory.NoteMine)
}

// memoryRefused is a text save the page shows again: the doer's text stays in the box, beside the note as it is now
// when it changed since the page was loaded.
type memoryRefused struct {
	note  memory.Note
	text  string
	stale bool
}

func memoryNotes(ctx *context.Context, repoID int64, notes ...memory.Note) bool {
	head, views, err := anorak_service.ReadMemoryNotes(ctx, ctx.Doer, repoID, memory.Note(ctx.FormString("older")), ctx.FormString("change"), notes...)
	if err != nil {
		memoryError(ctx, "ReadMemoryNotes", err)
		return false
	}
	if refused, ok := ctx.Data["memoryRefused"].(*memoryRefused); ok {
		for i := range views {
			if views[i].Note == refused.note {
				if refused.stale {
					views[i].Saved = views[i].Text
				}
				views[i].Text = refused.text
			}
		}
	}
	ctx.Data["MemoryHead"] = head
	ctx.Data["MemoryNotes"] = views
	return true
}

// memoryError answers a refusal that hides the repo with the 404 page, as its routes do.
func memoryError(ctx *context.Context, name string, err error) {
	if ae, ok := errors.AsType[*anorak_service.AgentError](err); ok && ae.Status == http.StatusNotFound {
		ctx.NotFound(nil)
		return
	}
	ctx.ServerError(name, err)
}

// MemoryPost saves one of the page's notes from its text, undoes its latest change or restores it as a change left
// it. It answers whether the page renders again, as for a refused save, whose text the caller's page load keeps in
// the box; otherwise the caller goes back to the page, unless ctx was answered.
func MemoryPost(ctx *context.Context, repoID int64, notes ...memory.Note) bool {
	n := memory.Note(ctx.FormString("note"))
	if !slices.Contains(notes, n) {
		ctx.NotFound(nil)
		return false
	}
	if n != memory.NoteRepo && !memoryOwner(ctx) {
		return false
	}
	if commit := ctx.FormString("restore"); commit != "" {
		err := anorak_service.RestoreMemoryChange(ctx, ctx.Doer, n, repoID, commit, ctx.FormString("base"))
		switch ae, refused := errors.AsType[*anorak_service.AgentError](err); {
		case refused && ae.Code == "stale":
			ctx.Flash.Error(ctx.Tr("agents.memory.restore_stale"))
		case refused && ae.Status != http.StatusNotFound:
			ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg))
		case err != nil:
			memoryError(ctx, "RestoreMemoryChange", err)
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
		case refused && ae.Status != http.StatusNotFound:
			ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg))
		case err != nil:
			memoryError(ctx, "UndoMemoryChange", err)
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
	case !refused || ae.Status == http.StatusNotFound:
		memoryError(ctx, "SetMemoryNote", err)
		return false
	case ae.Code == "stale":
		ctx.Flash.Error(ctx.Tr("agents.memory.stale"), true)
	default:
		ctx.Flash.Error(ctx.Tr("agents.memory.not_saved", ae.Msg), true)
	}
	ctx.Data["memoryRefused"] = &memoryRefused{note: n, text: text, stale: ae.Code == "stale"}
	return true
}
