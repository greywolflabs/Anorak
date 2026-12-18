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
// credential owner), whether the owner can read the repo's code, which its notes need, and whether the attempt's host
// knows the repo's shared note (agent.ExtensionSharedMemory): an older host's turns keep the owner's own note as their
// repo note.
type leaseMemory struct {
	repo     *repo_model.Repository
	index    int64
	owner    *user_model.User
	readable bool
	shared   bool
	added    []int64 // the attempt's added repos, whose shared notes it reads only
}

func hostKnowsSharedMemory(runner *anorak_model.AgentRunner) bool {
	return slices.Contains(runner.Capabilities.Extensions, agent.ExtensionSharedMemory)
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
	_, attempt, index, err := leaseTask(ctx, runner, attemptID)
	if err != nil {
		return nil, err
	}
	l := &leaseMemory{repo: repo, index: index, owner: owner, readable: perm.CanRead(unit_model.TypeCode), shared: hostKnowsSharedMemory(runner)}
	for _, r := range attempt.Repos {
		l.added = append(l.added, r.RepoID)
	}
	return l, nil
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

// agentNote is the note a turn names. A host that knows the repo's shared note names it repo and the owner's own note
// of the repo mine; an older host's repo note is the owner's own, as agents have always kept it.
func agentNote(name string, shared bool) (memory.Note, bool) {
	switch n := memory.Note(name); n {
	case memory.NoteUser, memory.NoteMemory:
		return n, true
	case memory.NoteRepo:
		if shared {
			return n, true
		}
		return memory.NoteMine, true
	case memory.NoteMine:
		return n, shared
	}
	return "", false
}

func toAgentMemoryNote(n MemoryNote, repo *repo_model.Repository, shared bool) agent.MemoryNote {
	out := agent.MemoryNote{Note: string(n.Note), Entries: entriesOrEmpty(n.Entries), Gauge: noteGauge(n.Note, !shared, n.Entries)}
	if n.Note.OfRepo() {
		out.Repo = repo.FullName()
	}
	if !shared && n.Note == memory.NoteMine {
		out.Note = string(memory.NoteRepo)
	}
	return out
}

// AgentLeaseMemory is the owner's notes as the attempt's turn starts: USER.md, MEMORY.md, and when the owner can read
// the repo's code its shared note and their own note of it, or for an older host their own note alone.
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
	if l.shared && l.readable {
		_, entries, err := readSharedMemory(ctx, l.owner, l.repo.ID)
		if err != nil {
			return nil, err
		}
		notes = slices.Insert(notes, 2, MemoryNote{Note: memory.NoteRepo, RepoID: l.repo.ID, Entries: entries}) // user, memory, repo, mine
	}
	snapshot := &agent.MemorySnapshot{Head: head, Notes: make([]agent.MemoryNote, 0, len(notes)), Shared: l.shared}
	for _, n := range notes {
		snapshot.Notes = append(snapshot.Notes, toAgentMemoryNote(n, l.repo, l.shared))
	}
	if l.shared {
		if snapshot.Added, err = addedRepoNotes(ctx, l); err != nil {
			return nil, err
		}
	}
	return snapshot, nil
}

// addedRepoNotes are the shared notes of the attempt's added repos whose code the owner can read, given to read only:
// memory writes go to home alone (docs/anorak/agents.md, "Memory").
func addedRepoNotes(ctx context.Context, l *leaseMemory) ([]agent.MemoryNote, error) {
	var out []agent.MemoryNote
	for _, id := range l.added {
		added, err := repo_model.GetRepositoryByID(ctx, id)
		if repo_model.IsErrRepoNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}
		perm, err := access_model.GetIndividualUserRepoPermission(ctx, added, l.owner)
		if err != nil {
			return nil, err
		}
		if !perm.CanRead(unit_model.TypeCode) {
			continue
		}
		_, entries, err := readSharedMemory(ctx, l.owner, id)
		if err != nil {
			return nil, err
		}
		if len(entries) > 0 {
			out = append(out, toAgentMemoryNote(MemoryNote{Note: memory.NoteRepo, RepoID: id, Entries: entries}, added, true))
		}
	}
	return out, nil
}

// AgentLeaseMemoryCall answers the memory tool: a read of a note, also another repo's whose code the owner can read,
// or a change to one of the owner's notes or the repo's shared note, a repo note being the turn's repo's. Keys are the
// attempt's, so two attempts never share one.
func AgentLeaseMemoryCall(ctx context.Context, runner *anorak_model.AgentRunner, attemptID string, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
	l, err := leaseMemoryOwner(ctx, runner, attemptID, req.Gen)
	if err != nil {
		return nil, err
	}
	return memoryCallOf(ctx, l, attemptID, "memory", req, fmt.Sprintf("task %s#%d", l.repo.FullName(), l.index))
}

// memoryCallOf answers a memory call for an attempt's turn, or for its review: purpose keeps their keys apart.
func memoryCallOf(ctx context.Context, l *leaseMemory, attemptID, purpose string, req *agent.MemoryRequest, actor string) (*agent.MemoryAnswer, error) {
	note, known := agentNote(req.Note, l.shared)
	switch {
	case !known && l.shared:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "note must be user, memory, repo or mine")
	case !known:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "note must be user, memory or repo")
	case !slices.Contains([]string{"add", "replace", "remove", "read"}, req.Action):
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "action must be add, replace, remove or read")
	case len(req.Key) > 128 || len(req.Call) > agent.MaxMemoryCallLen:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the key or the call is over 128 characters")
	case req.Repo != "" && !note.OfRepo():
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "repo names a repo note only")
	case req.Repo != "" && req.Action != "read":
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "another repo's note can only be read; changes go to this repo's")
	case note.OfRepo() && req.Repo == "" && !l.readable:
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "no such repo")
	}
	if req.Action == "read" {
		return readAgentMemory(ctx, l, note, req.Repo)
	}
	s := MemorySave{Note: note, Action: memory.Action(req.Action), Content: req.Content, Match: req.OldText, Actor: actor, Legacy: !l.shared}
	if note.OfRepo() {
		s.RepoID = l.repo.ID
	}
	if req.Key != "" {
		s.Key = serverDigest(purpose, attemptID, req.Key) // the attempt's, and as long whatever the key
	}
	var result *MemoryResult
	var err error
	if note == memory.NoteRepo {
		result, err = saveSharedMemory(ctx, l, s, attemptID, req.Call)
	} else {
		result, err = SaveMemory(ctx, l.owner, s)
	}
	if err != nil {
		return nil, err
	}
	answer := &agent.MemoryAnswer{Changed: result.Changed, Entries: entriesOrEmpty(result.Entries), Gauge: result.Gauge}
	if result.Changed {
		answer.Commit = result.Head
	}
	return answer, nil
}

// readAgentMemory answers a read of a note: the turn's repo's, or another's whose code the owner reads, a repo note
// being its shared note for a host that knows it.
func readAgentMemory(ctx context.Context, l *leaseMemory, note memory.Note, repoName string) (*agent.MemoryAnswer, error) {
	target := l.repo
	if repoName != "" {
		var err error
		if target, err = memoryReadableRepo(ctx, l.owner, repoName); err != nil {
			return nil, err
		}
	}
	var n MemoryNote
	if note == memory.NoteRepo && l.shared {
		_, entries, err := readSharedMemory(ctx, l.owner, target.ID)
		if err != nil {
			return nil, err
		}
		n = MemoryNote{Note: note, RepoID: target.ID, Entries: entries}
	} else {
		_, notes, err := ReadMemory(ctx, l.owner, target.ID)
		if err != nil {
			return nil, err
		}
		n = noteOf(notes, note)
	}
	out := toAgentMemoryNote(n, target, l.shared)
	return &agent.MemoryAnswer{Entries: out.Entries, Gauge: out.Gauge}, nil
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
