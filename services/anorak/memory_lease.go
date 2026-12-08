// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
)

// The memory calls an attempt makes through its lease (docs/anorak/agents.md, "Memory"), on the notes of the turn's
// credential owner: a turn of someone without memory gets errMemoryOff, and so no snapshot and no tool.

// leaseMemory is an attempt's repo, task and owner, once the lease is live and the turn runs as the owner (its
// credential owner), and whether the owner can read the repo's code, which its note needs.
type leaseMemory struct {
	repo     *repo_model.Repository
	index    int64
	owner    *user_model.User
	readable bool
}

func leaseMemoryOwner(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*leaseMemory, error) {
	repo, owner, perm, err := leaseSaveViewer(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	if ok, err := HasMemory(ctx, owner); err != nil {
		return nil, err
	} else if !ok {
		return nil, errMemoryOff
	}
	_, _, index, err := leaseTask(ctx, runner, attemptID)
	return &leaseMemory{repo: repo, index: index, owner: owner, readable: perm.CanRead(unit_model.TypeCode)}, err
}

func noteOf(notes []MemoryNote, n memory.Note) MemoryNote {
	if i := slices.IndexFunc(notes, func(m MemoryNote) bool { return m.Note == n }); i >= 0 {
		return notes[i]
	}
	return MemoryNote{Note: n}
}

func entriesOrEmpty(entries []string) []string {
	if entries == nil {
		return []string{}
	}
	return entries
}

func toAgentMemoryNote(n MemoryNote, repo *repo_model.Repository) agent.MemoryNote {
	out := agent.MemoryNote{Note: string(n.Note), Entries: entriesOrEmpty(n.Entries), Gauge: n.Gauge}
	if n.Note == memory.NoteRepo {
		out.Repo = repo.FullName()
	}
	return out
}

// AgentLeaseMemory is the owner's notes as the attempt's turn starts: USER.md, MEMORY.md and its repo's, when the owner
// can read the repo's code.
func AgentLeaseMemory(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, gen int64) (*agent.MemorySnapshot, error) {
	l, err := leaseMemoryOwner(ctx, runner, attemptID, gen)
	if err != nil {
		return nil, err
	}
	return memorySnapshotOf(ctx, l)
}

func memorySnapshotOf(ctx context.Context, l *leaseMemory) (*agent.MemorySnapshot, error) {
	var repoIDs []int64
	if l.readable {
		repoIDs = append(repoIDs, l.repo.ID)
	}
	head, notes, err := ReadMemory(ctx, l.owner, repoIDs...)
	if err != nil {
		return nil, err
	}
	snapshot := &agent.MemorySnapshot{Head: head, Notes: make([]agent.MemoryNote, 0, len(notes))}
	for _, n := range notes {
		snapshot.Notes = append(snapshot.Notes, toAgentMemoryNote(n, l.repo))
	}
	return snapshot, nil
}

// AgentLeaseMemoryCall answers the memory tool: a read of a note, also another repo's whose code the owner can read,
// or a change to one of the owner's notes, the repo note being the turn's repo's. Keys are the attempt's, so two
// attempts never share one.
func AgentLeaseMemoryCall(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
	l, err := leaseMemoryOwner(ctx, runner, attemptID, req.Gen)
	if err != nil {
		return nil, err
	}
	return memoryCallOf(ctx, l, attemptID, "memory", req, fmt.Sprintf("task %s#%d", l.repo.FullName(), l.index))
}

// memoryCallOf answers a memory call for an attempt's turn, or for its review: purpose keeps their keys apart.
func memoryCallOf(ctx context.Context, l *leaseMemory, attemptID, purpose string, req *agent.MemoryRequest, actor string) (*agent.MemoryAnswer, error) {
	note := memory.Note(req.Note)
	switch {
	case !note.Valid():
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "note must be user, memory or repo")
	case !slices.Contains([]string{"add", "replace", "remove", "read"}, req.Action):
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "action must be add, replace, remove or read")
	case len(req.Key) > 128:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the key is over 128 characters")
	case req.Repo != "" && note != memory.NoteRepo:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "repo names a repo note only")
	case req.Repo != "" && req.Action != "read":
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "another repo's note can only be read; changes go to this repo's")
	case note == memory.NoteRepo && req.Repo == "" && !l.readable:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "no such repo")
	}
	if req.Action == "read" {
		target := l.repo
		if req.Repo != "" {
			var err error
			if target, err = memoryReadableRepo(ctx, l.owner, req.Repo); err != nil {
				return nil, err
			}
		}
		_, notes, err := ReadMemory(ctx, l.owner, target.ID)
		if err != nil {
			return nil, err
		}
		out := toAgentMemoryNote(noteOf(notes, note), target)
		return &agent.MemoryAnswer{Entries: out.Entries, Gauge: out.Gauge}, nil
	}
	s := MemorySave{Note: note, Action: memory.Action(req.Action), Content: req.Content, Match: req.OldText, Actor: actor}
	if note == memory.NoteRepo {
		s.RepoID = l.repo.ID
	}
	if req.Key != "" {
		s.Key = serverDigest(purpose, attemptID, req.Key) // the attempt's, and as long whatever the key
	}
	result, err := SaveMemory(ctx, l.owner, s)
	if err != nil {
		return nil, err
	}
	answer := &agent.MemoryAnswer{Changed: result.Changed, Entries: entriesOrEmpty(result.Entries), Gauge: result.Gauge}
	if result.Changed {
		answer.Commit = result.Head
	}
	return answer, nil
}

// memoryReadableRepo is the repo named owner/name when the owner can read its code.
func memoryReadableRepo(ctx context.Context, owner *user_model.User, fullName string) (*repo_model.Repository, error) {
	notFound := agentErr(http.StatusUnprocessableEntity, "invalid", "no such repo")
	ownerName, name, ok := strings.Cut(fullName, "/")
	if !ok {
		return nil, notFound
	}
	repo, err := repo_model.GetRepositoryByOwnerAndName(ctx, ownerName, name)
	if repo_model.IsErrRepoNotExist(err) {
		return nil, notFound
	} else if err != nil {
		return nil, err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, owner)
	if err != nil {
		return nil, err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return nil, notFound
	}
	return repo, nil
}
