// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package common

import (
	"net/http"

	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/memory"
	api "gitea.dev/modules/structs"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/context"
)

// The memory routes of the API (docs/anorak/agents.md, "Memory"): the instance owner's notes, as their Memory pages
// show and change them, for the owner alone.

// AgentMemoryOwner answers 404 unless the doer is the instance owner, whose memory it is; the caller answers an error.
func AgentMemoryOwner(ctx *context.Base, doer *user_model.User) (bool, error) {
	ok, err := anorak_service.MemoryOwner(ctx, doer)
	if err == nil && !ok {
		ctx.JSON(http.StatusNotFound, api.AgentError{Error: "not_found", Message: "memory is the instance owner's"})
	}
	return ok, err
}

// WriteAgentMemory answers the notes as the Memory page shows them: ?older=<note> lists more of that note's changes,
// ?change=<commit> lists that change of its note too. The caller answers an error.
func WriteAgentMemory(ctx *context.Base, doer *user_model.User, repoID int64, notes ...memory.Note) error {
	head, views, err := anorak_service.ReadMemoryNotes(ctx, doer, repoID, memory.Note(ctx.FormString("older")), ctx.FormString("change"), notes...)
	if err != nil {
		return err
	}
	out := &api.AgentMemory{Head: head, Notes: make([]*api.AgentMemoryNote, 0, len(views))}
	for _, v := range views {
		n := &api.AgentMemoryNote{Note: string(v.Note), Text: v.Text, Gauge: v.Gauge, More: v.Older, Changes: make([]*api.AgentMemoryChange, 0, len(v.Changes))}
		for _, c := range v.Changes {
			n.Changes = append(n.Changes, &api.AgentMemoryChange{
				Commit: c.Commit, When: c.When, Action: c.Author.Action, By: c.Author.By, Message: c.Message, Task: c.Task, TaskURL: c.TaskURL,
				Added: nonNil(c.Added), Removed: nonNil(c.Removed), Latest: c.Latest,
			})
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
