// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	anorak_model "gitea.dev/models/anorak"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	unit_model "gitea.dev/models/unit"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
)

// The memory of docs/anorak/agents.md ("Memory"): each person's notes, in a hidden store of theirs, which their agents
// read at turn start and change through the server, and which they see and edit on their Memory pages.

var (
	errMemoryOff    = agentErr(http.StatusForbidden, "forbidden", "this person has no agent memory on this instance")
	errMemorySecret = agentErr(http.StatusUnprocessableEntity, "refused", "the entry holds what looks like a secret")
)

// HasMemory reports whether the person has memory: a person the instance's policy lets use agents. Not whether agents
// are on, so the notes stay theirs to read while agents are off.
func HasMemory(ctx context.Context, u *user_model.User) (bool, error) {
	if u == nil || !u.IsIndividual() || !u.IsActive || u.ProhibitLogin {
		return false, nil
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return instance.Allows(u.ID), nil
}

// instanceOwner reports whether the person owns the instance, whose memory alone journals held before it was kept out
// of them.
func instanceOwner(ctx context.Context, u *user_model.User) (bool, error) {
	if u == nil {
		return false, nil
	}
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil {
		return false, err
	}
	return instance.OwnerUserID != 0 && instance.OwnerUserID == u.ID, nil
}

// MemorySave is a change to one of the owner's notes.
type MemorySave struct {
	Note    memory.Note
	RepoID  int64 // the repo of a NoteRepo
	Action  memory.Action
	Content string // the entry to add, or to put in place of the match
	Match   string // a piece of the one entry to replace or remove
	Key     string // the idempotency key: a save already applied under it answers as it did
	Base    string // the head an owner's edit was made on; empty for an agent's save, applied on the latest
	Actor   string // who saves, for the history
}

// MemoryResult is a save's answer: the note after it, with its usage.
type MemoryResult struct {
	Head    string   `json:"head"`
	Changed bool     `json:"changed"`
	Entries []string `json:"entries"`
	Gauge   string   `json:"gauge"`
}

// MemoryNote is a note as a turn's snapshot or a Memory page shows it.
type MemoryNote struct {
	Note    memory.Note `json:"note"`
	RepoID  int64       `json:"repo_id,omitzero"`
	Entries []string    `json:"entries"`
	Gauge   string      `json:"gauge"`
}

func memoryGaugeName(n memory.Note) string {
	switch n {
	case memory.NoteUser:
		return "USER"
	case memory.NoteMemory:
		return "MEMORY"
	}
	return "REPO MEMORY"
}

// SaveMemory applies a save under the owner's memory lock once its entry passed the scans. An owner's edit names the
// head it was made on, and is refused when its note changed since.
func SaveMemory(ctx context.Context, owner *user_model.User, s MemorySave) (*MemoryResult, error) {
	if ok, err := HasMemory(ctx, owner); err != nil {
		return nil, err
	} else if !ok {
		return nil, errMemoryOff
	}
	if !s.Note.Valid() || s.Note == memory.NoteRepo && s.RepoID <= 0 || s.Note != memory.NoteRepo && s.RepoID != 0 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "unknown note")
	}
	if len(s.Key) > 128 {
		return nil, agentErr(http.StatusUnprocessableEntity, "invalid", "the idempotency key is over 128 characters")
	}
	s.Content = strings.ReplaceAll(s.Content, "\r\n", "\n")
	if s.Action != memory.ActionRemove {
		if err := scanMemoryEntry(s.Content); err != nil {
			return nil, err
		}
	}
	release, err := globallock.Lock(ctx, memory.LockKey(owner.ID))
	if err != nil {
		return nil, err
	}
	defer release()

	request := serverDigest(string(s.Note), strconv.FormatInt(s.RepoID, 10), string(s.Action), s.Content, s.Match, s.Base)
	if s.Key != "" {
		if op, has, err := anorak_model.GetMemoryOp(ctx, owner.ID, s.Key); err != nil {
			return nil, err
		} else if has && op.Request != request {
			return nil, agentErr(http.StatusConflict, "idempotency_key_reused", "the idempotency key was used for another save")
		} else if has {
			var result MemoryResult
			return &result, json.Unmarshal([]byte(op.Result), &result)
		}
	}
	if s.Note == memory.NoteRepo {
		if err := checkMemoryRepo(ctx, owner, s.RepoID); err != nil {
			return nil, err
		}
	}
	store := memory.StoreOf(owner.ID)
	if err := memory.CreateStore(ctx, store, owner.ID); err != nil {
		return nil, err
	}
	head, err := memory.Head(ctx, store)
	if err != nil {
		return nil, err
	}
	file := memory.File(s.Note, s.RepoID)
	files, err := memory.Read(ctx, store, head, file)
	if err != nil {
		return nil, err
	}
	if s.Base != "" && s.Base != head {
		if then, err := memory.Read(ctx, store, s.Base, file); err != nil || then[file] != files[file] {
			e := agentErr(http.StatusConflict, "stale", "the note changed since it was loaded")
			e.Current = map[string]any{"head": head}
			return nil, e
		}
	}
	before := memory.Entries(files[file])
	after, err := memory.Apply(s.Note, before, s.Action, s.Content, s.Match)
	if err != nil {
		e := agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
		if errors.Is(err, memory.ErrFull) {
			e.Msg += " (" + memory.Gauge(memoryGaugeName(s.Note), s.Note, before) + ")"
		}
		return nil, e
	}
	result := &MemoryResult{Head: head, Entries: after, Gauge: memory.Gauge(memoryGaugeName(s.Note), s.Note, after)}
	if memory.Join(after) != memory.Join(before) {
		message := fmt.Sprintf("%s by %s\n", s.Action, s.Actor)
		if result.Head, err = memory.Write(ctx, store, head, map[string]memory.Change{file: {Content: memory.Join(after)}}, message, agentSig()); err != nil {
			return nil, err
		}
		result.Changed = true
	}
	if s.Key != "" {
		b, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		// a crash before this row still applies the save once: a retried add finds its entry, a replace or remove its text gone
		if err := anorak_model.InsertMemoryOp(ctx, &anorak_model.MemoryOp{OwnerID: owner.ID, Key: s.Key, Request: request, Commit: result.Head, Result: string(b)}); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// checkMemoryRepo refuses a repo note for a repo that is gone or whose code the owner can't read, so no note
// outlives its repo or names one the owner can't see.
func checkMemoryRepo(ctx context.Context, owner *user_model.User, repoID int64) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "no such repo")
	} else if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, owner)
	if err != nil {
		return err
	}
	if !perm.CanRead(unit_model.TypeCode) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "no such repo")
	}
	return nil
}

// ReadMemory is the owner's notes at their store's head: USER.md, MEMORY.md and each repo's, a missing one empty.
func ReadMemory(ctx context.Context, owner *user_model.User, repoIDs ...int64) (string, []MemoryNote, error) {
	if ok, err := HasMemory(ctx, owner); err != nil {
		return "", nil, err
	} else if !ok {
		return "", nil, errMemoryOff
	}
	store := memory.StoreOf(owner.ID)
	head := ""
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); err == nil {
		if head, err = memory.Head(ctx, store); err != nil {
			return "", nil, err
		}
	}
	notes := []MemoryNote{{Note: memory.NoteUser}, {Note: memory.NoteMemory}}
	for _, id := range repoIDs {
		notes = append(notes, MemoryNote{Note: memory.NoteRepo, RepoID: id})
	}
	paths := make([]string, 0, len(notes))
	for _, n := range notes {
		paths = append(paths, memory.File(n.Note, n.RepoID))
	}
	files, err := memory.Read(ctx, store, head, paths...)
	if err != nil {
		return "", nil, err
	}
	for i := range notes {
		notes[i].Entries = memory.Entries(files[paths[i]])
		notes[i].Gauge = memory.Gauge(memoryGaugeName(notes[i].Note), notes[i].Note, notes[i].Entries)
	}
	return head, notes, nil
}

// How many changes a Memory page lists per note, and after Show older.
const (
	memoryHistory      = 20
	memoryHistoryOlder = 100
)

// MemoryNoteView is a note as its Memory page shows it: its text, usage and latest changes.
type MemoryNoteView struct {
	Note    memory.Note
	RepoID  int64
	Text    string // in the text box: the note, or the owner's text a save refused
	Saved   string // the note as it is now, shown beside the owner's text a stale save refused
	Gauge   string
	Changes []MemoryChangeView
	Older   bool // the list was cut short: Show older lists more
}

// MemoryChangeView is one change of a note as its Memory page lists it.
type MemoryChangeView struct {
	Commit  string
	When    time.Time
	Author  memory.Author
	Message string // shown as it is when Author has no action
	Task    string // "#12" on its repo's own page, "owner/repo#12" elsewhere
	TaskURL string // only while its repo goes by that name and the owner can read its code
	Added   []string
	Removed []string
	Latest  bool
	Open    bool // the change a link opens
}

// ReadMemoryNotes is the owner's notes as their Memory pages show them, at the store's head; older is the note whose
// list goes further back, and change the commit a link opens, also when it is past its note's list.
func ReadMemoryNotes(ctx context.Context, owner *user_model.User, repoID int64, older memory.Note, change string, notes ...memory.Note) (string, []MemoryNoteView, error) {
	var repoIDs []int64
	if repoID > 0 {
		repoIDs = append(repoIDs, repoID)
	}
	head, read, err := ReadMemory(ctx, owner, repoIDs...)
	if err != nil {
		return "", nil, err
	}
	store := memory.StoreOf(owner.ID)
	tasks := memoryTasks{owner: owner, pageRepoID: repoID, repos: map[string]*repo_model.Repository{}}
	views := make([]MemoryNoteView, 0, len(notes))
	for _, n := range notes {
		id := int64(0)
		if n == memory.NoteRepo {
			id = repoID
		}
		limit := memoryHistory
		if n == older {
			limit = memoryHistoryOlder
		}
		file := memory.File(n, id)
		log, err := memory.Log(ctx, store, head, file, limit+1) // one more tells whether there are older ones
		if err != nil {
			return "", nil, err
		}
		cut := len(log) > limit
		log = log[:min(len(log), limit)]
		if change != "" && !slices.ContainsFunc(log, func(c memory.FileChange) bool { return c.Commit == change }) {
			if log, err = withMemoryChange(ctx, store, head, change, file, log); err != nil {
				return "", nil, err
			}
		}
		after, before, err := memory.Versions(ctx, store, file, log)
		if err != nil {
			return "", nil, err
		}
		changes := make([]MemoryChangeView, 0, len(log))
		for i, c := range log {
			v := MemoryChangeView{Commit: c.Commit, When: c.When, Author: memory.ParseMessage(c.Message), Message: c.Message, Latest: i == 0, Open: c.Commit == change}
			v.Added, v.Removed = memory.DiffEntries(memory.Entries(before[c.Commit]), memory.Entries(after[c.Commit]))
			if v.Task, v.TaskURL, err = tasks.link(ctx, v.Author); err != nil {
				return "", nil, err
			}
			changes = append(changes, v)
		}
		note := noteOf(read, n)
		views = append(views, MemoryNoteView{Note: n, RepoID: id, Text: memory.Join(note.Entries), Gauge: note.Gauge, Changes: changes, Older: cut && n != older})
	}
	return head, views, nil
}

// withMemoryChange is a note's list with the change a link opens after it, when that change is past the list and one
// of this note's: a link never opens another note's change.
func withMemoryChange(ctx context.Context, store git.RepositoryFacade, head, change, file string, log []memory.FileChange) ([]memory.FileChange, error) {
	if changed, err := memory.Changed(ctx, store, head, change, file); err != nil || !changed {
		return log, err
	}
	own, err := memory.Log(ctx, store, change, file, 1)
	if err != nil || len(own) == 0 || own[0].Commit != change {
		return log, err
	}
	return append(log, own[0]), nil
}

// memoryTasks links the tasks that changed a page's notes, looking each repo up once.
type memoryTasks struct {
	owner      *user_model.User
	pageRepoID int64
	repos      map[string]*repo_model.Repository // by full name; nil for one that is gone or hidden from the owner
}

func (t *memoryTasks) link(ctx context.Context, a memory.Author) (string, string, error) {
	if a.Repo == "" {
		return "", "", nil
	}
	repo, seen := t.repos[a.Repo]
	if !seen {
		ownerName, name, _ := strings.Cut(a.Repo, "/")
		found, err := repo_model.GetRepositoryByOwnerAndName(ctx, ownerName, name)
		if err != nil && !repo_model.IsErrRepoNotExist(err) {
			return "", "", err
		}
		if found != nil {
			perm, err := access_model.GetDoerRepoPermission(ctx, found, t.owner)
			if err != nil {
				return "", "", err
			}
			if perm.CanRead(unit_model.TypeCode) {
				repo = found
			}
		}
		t.repos[a.Repo] = repo
	}
	index := strconv.FormatInt(a.Index, 10)
	if repo == nil {
		return a.Repo + "#" + index, "", nil
	}
	task := repo.FullName() + "#" + index
	if repo.ID == t.pageRepoID {
		task = "#" + index
	}
	return task, repo.Link() + "/agents/" + index, nil
}

// SetMemoryNote replaces a whole note with the owner's text, its entries split by lines of §, each scanned as a save's
// is, within the note's limit. base is the head the page was loaded at: a note changed since is refused as stale.
func SetMemoryNote(ctx context.Context, owner *user_model.User, n memory.Note, repoID int64, text, base string) error {
	if utf8.RuneCountInString(text) > 4*n.Limit() {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", memory.ErrFull.Error())
	}
	return editMemoryNote(ctx, owner, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
		if base != head {
			if then, err := memory.Read(ctx, store, base, memory.File(n, repoID)); err != nil || then[memory.File(n, repoID)] != current {
				return "", errMemoryStale(head)
			}
		}
		entries := memory.Entries(text)
		size := memory.Size(entries)
		if size > n.Limit() && size > memory.Size(memory.Entries(current)) { // as an agent's save: a note over its limit may shrink
			return "", agentErr(http.StatusUnprocessableEntity, "invalid", "%s (%s)", memory.ErrFull.Error(), memory.Gauge(memoryGaugeName(n), n, entries))
		}
		for _, e := range entries {
			if err := scanMemoryEntry(e); err != nil {
				return "", err
			}
		}
		return memory.Join(entries), nil
	}, memory.EditedByOwner)
}

// UndoMemoryChange puts a note back as it was before one of its changes, when it still holds what that change left:
// a later change is never undone with it.
func UndoMemoryChange(ctx context.Context, owner *user_model.User, n memory.Note, repoID int64, commit string) error {
	return editMemoryNote(ctx, owner, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
		file := memory.File(n, repoID)
		changes, err := memory.Log(ctx, store, head, file, memoryHistory)
		if err != nil {
			return "", err
		}
		if !slices.ContainsFunc(changes, func(c memory.FileChange) bool { return c.Commit == commit }) {
			return "", agentErr(http.StatusUnprocessableEntity, "invalid", "no such change of this note")
		}
		if left, err := memory.Read(ctx, store, commit, file); err != nil || left[file] != current {
			return "", agentErr(http.StatusConflict, "undo_stale", "the note changed after that change")
		}
		return memory.Before(ctx, store, commit, file)
	}, memory.UndoneByOwner)
}

// RestoreMemoryChange puts a note back as one of its changes left it, base being the head the page was loaded at: a
// note changed since is refused as stale, so the owner sees what the restore drops.
func RestoreMemoryChange(ctx context.Context, owner *user_model.User, n memory.Note, repoID int64, commit, base string) error {
	return editMemoryNote(ctx, owner, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
		file := memory.File(n, repoID)
		if base != head {
			if then, err := memory.Read(ctx, store, base, file); err != nil || then[file] != current {
				return "", errMemoryStale(head)
			}
		}
		if changed, err := memory.Changed(ctx, store, head, commit, file); err != nil {
			return "", err
		} else if !changed {
			return "", agentErr(http.StatusUnprocessableEntity, "invalid", "no such change of this note")
		}
		files, err := memory.Read(ctx, store, commit, file)
		return files[file], err
	}, memory.RestoredByOwner)
}

func errMemoryStale(head string) *AgentError {
	e := agentErr(http.StatusConflict, "stale", "the note changed since it was loaded")
	e.Current = map[string]any{"head": head}
	return e
}

// scanMemoryEntry refuses an entry a later turn shouldn't read: hidden characters, instructions, or a secret.
func scanMemoryEntry(entry string) error {
	if err := memory.Scan(entry); err != nil {
		return agentErr(http.StatusUnprocessableEntity, "refused", "%s", err.Error())
	}
	sanitizer, err := NewAgentSanitizer()
	if err != nil {
		return err
	}
	if sanitizer.String(entry) != entry {
		return errMemorySecret
	}
	return nil
}

// editMemoryNote writes what edit makes of a note, under the owner's memory lock, as one commit by the owner.
func editMemoryNote(ctx context.Context, owner *user_model.User, n memory.Note, repoID int64, edit func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error), actor string) error {
	if ok, err := HasMemory(ctx, owner); err != nil {
		return err
	} else if !ok {
		return errMemoryOff
	}
	if !n.Valid() || n == memory.NoteRepo && repoID <= 0 || n != memory.NoteRepo && repoID != 0 {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "unknown note")
	}
	release, err := globallock.Lock(ctx, memory.LockKey(owner.ID))
	if err != nil {
		return err
	}
	defer release()
	if n == memory.NoteRepo {
		if err := checkMemoryRepo(ctx, owner, repoID); err != nil {
			return err
		}
	}
	store := memory.StoreOf(owner.ID)
	if err := memory.CreateStore(ctx, store, owner.ID); err != nil {
		return err
	}
	head, err := memory.Head(ctx, store)
	if err != nil {
		return err
	}
	file := memory.File(n, repoID)
	files, err := memory.Read(ctx, store, head, file)
	if err != nil {
		return err
	}
	text, err := edit(ctx, store, head, files[file])
	if err != nil || text == files[file] {
		return err
	}
	_, err = memory.Write(ctx, store, head, map[string]memory.Change{file: {Content: text}}, actor+"\n", agentSig())
	return err
}
