// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"net/http"
	"slices"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/memory"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The memory routes of the API (docs/anorak/agents.md, "Memory"): the doer's own notes and a repo's shared note, as
// their pages show and change them.

// AgentMemoryHolder answers 404 unless the doer has memory; the caller answers an error.
func AgentMemoryHolder(ctx *context.Base, doer *user_model.User) (bool, error) {
	ok, err := anorak_service.HasMemory(ctx, doer)
	if err == nil && !ok {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "you have no agent memory on this instance"})
	}
	return ok, err
}

// WriteAgentMemory answers the notes as the Memory page shows them: ?older=<note> lists more of that note's changes,
// ?change=<commit> lists that change of its note too. A refusal is answered here, any other error is the caller's.
func WriteAgentMemory(ctx *context.Base, doer *user_model.User, repoID int64, notes ...memory.Note) error {
	older := memory.Note(ctx.FormString("older"))
	ownRepoNote := slices.Equal(notes, []memory.Note{memory.NoteMine}) // /repos/{o}/{r}/agents/memory keeps calling it repo for its clients
	if ownRepoNote && older == memory.NoteRepo {
		older = memory.NoteMine
	}
	head, views, err := anorak_service.ReadMemoryNotes(ctx, doer, repoID, older, ctx.FormString("change"), notes...)
	if err != nil {
		if AgentRefusal(ctx, err) {
			return nil
		}
		return err
	}
	out := &api.AgentMemory{Head: head, Notes: make([]*api.AgentMemoryNote, 0, len(views))}
	for _, v := range views {
		name := string(v.Note)
		if ownRepoNote {
			name = string(memory.NoteRepo)
		}
		n := &api.AgentMemoryNote{Note: name, Text: v.Text, Gauge: v.Gauge, More: v.Older, Changes: make([]*api.AgentMemoryChange, 0, len(v.Changes))}
		for _, c := range v.Changes {
			change := &api.AgentMemoryChange{
				Commit: c.Commit, When: c.When, Action: c.Author.Action, By: c.Author.By, Message: c.Message, Task: c.Task, TaskURL: c.TaskURL,
				Added: nonNil(c.Added), Removed: nonNil(c.Removed), Latest: c.Latest,
			}
			if c.Person != nil {
				change.Person = c.Person.Name
			}
			n.Changes = append(n.Changes, change)
		}
		out.Notes = append(out.Notes, n)
	}
	ctx.Resp.Header().Set("Cache-Control", "no-store")
	ctx.JSON(http.StatusOK, out)
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ChangeAgentMemory makes one of the API's changes to note n: "" saves the body's text, "undo" undoes a change and
// "restore" puts the note back as a change left it; then it answers notes as WriteAgentMemory does. A refusal is
// answered here, any other error is the caller's.
func ChangeAgentMemory(ctx *context.Base, doer *user_model.User, n memory.Note, repoID int64, op string, notes ...memory.Note) error {
	var err error
	switch op {
	case "":
		opt, ok := DecodeAgentBody[api.AgentMemoryNoteOption](ctx)
		if !ok {
			return nil
		}
		err = anorak_service.SetMemoryNote(ctx, doer, n, repoID, opt.Text, opt.Base)
	default:
		opt, ok := DecodeAgentBody[api.AgentMemoryChangeOption](ctx)
		if !ok {
			return nil
		}
		if op == "undo" {
			err = anorak_service.UndoMemoryChange(ctx, doer, n, repoID, opt.Commit)
		} else {
			err = anorak_service.RestoreMemoryChange(ctx, doer, n, repoID, opt.Commit, opt.Base)
		}
	}
	if err != nil {
		if AgentRefusal(ctx, err) {
			return nil
		}
		return err
	}
	return WriteAgentMemory(ctx, doer, repoID, notes...)
}
