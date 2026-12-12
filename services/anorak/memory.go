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
// read at turn start and change through the server, and which they see and edit on their Memory pages; and each
// repo's shared note, in a store of the repo's, which the people with write access edit.

var (
	errMemoryOff    = agentErr(http.StatusForbidden, "forbidden", "this person has no agent memory on this instance")
	errMemorySecret = agentErr(http.StatusUnprocessableEntity, "refused", "the entry holds what looks like a secret")
	errMemoryRepo   = agentErr(http.StatusNotFound, "not_found", "no such repo")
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

// MemoryRepoIDs are the repos the person has a note of, none without memory.
func MemoryRepoIDs(ctx context.Context, u *user_model.User) ([]int64, error) {
	if ok, err := HasMemory(ctx, u); err != nil || !ok {
		return nil, err
	}
	return memory.RepoNotes(ctx, memory.StoreOf(u.ID))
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

// MemorySave is an agent's change to one of the owner's notes.
type MemorySave struct {
	Note    memory.Note
	RepoID  int64 // the repo of a NoteMine
	Action  memory.Action
	Content string // the entry to add, or to put in place of the match
	Match   string // a piece of the one entry to replace or remove
	Key     string // the idempotency key: a save already applied under it answers as it did
	Base    string // the head an owner's edit was made on; empty for an agent's save, applied on the latest
	Actor   string // who saves, for the history
	Legacy  bool   // an older agent host's save of the owner's own note of a repo, which keeps its 5,000 and REPO MEMORY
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

// memoryGaugeName is a note's name on its gauge; an older agent host's turns still call the owner's own note of their
// repo REPO MEMORY, as agents have always read it.
func memoryGaugeName(n memory.Note, legacy bool) string {
	switch {
	case n == memory.NoteUser:
		return "USER"
	case n == memory.NoteMemory:
		return "MEMORY"
	case n == memory.NoteRepo:
		return "REPO"
	case legacy:
		return "REPO MEMORY"
	}
	return "YOURS"
}

// memoryLimit is a note's size: an older agent host's turns keep the owner's own note of their repo at 5,000.
func memoryLimit(n memory.Note, legacy bool) int {
	if legacy && n == memory.NoteMine {
		return memory.LegacyLimit
	}
	return n.Limit()
}

// noteGauge is a note's usage as a page shows it, or with legacy as an older agent host's turn reads it.
func noteGauge(n memory.Note, legacy bool, entries []string) string {
	return memory.Gauge(memoryGaugeName(n, legacy), memoryLimit(n, legacy), entries)
}

// SaveMemory applies an agent's save to one of the owner's notes under their memory lock once its entry passed the
// scans. An edit that names the head it was made on is refused when its note changed since.
func SaveMemory(ctx context.Context, owner *user_model.User, s MemorySave) (*MemoryResult, error) {
	if ok, err := HasMemory(ctx, owner); err != nil {
		return nil, err
	} else if !ok {
		return nil, errMemoryOff
	}
	if !s.Note.Valid() || s.Note == memory.NoteRepo || s.Note.OfRepo() != (s.RepoID > 0) {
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

	digestNote := s.Note
	if digestNote == memory.NoteMine {
		digestNote = memory.NoteRepo // the name agents' saves of it were recorded under, so their retries still match
	}
	request := serverDigest(string(digestNote), strconv.FormatInt(s.RepoID, 10), string(s.Action), s.Content, s.Match, s.Base)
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
	if s.Note == memory.NoteMine {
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
	after, err := memory.Apply(memoryLimit(s.Note, s.Legacy), before, s.Action, s.Content, s.Match)
	if err != nil {
		return nil, memoryApplyErr(err, noteGauge(s.Note, s.Legacy, before))
	}
	result := &MemoryResult{Head: head, Entries: after, Gauge: noteGauge(s.Note, s.Legacy, after)}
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

// memoryApplyErr is a refused change, a full note's naming its usage.
func memoryApplyErr(err error, gauge string) error {
	e := agentErr(http.StatusUnprocessableEntity, "invalid", "%s", err.Error())
	if errors.Is(err, memory.ErrFull) {
		e.Msg += " (" + gauge + ")"
	}
	return e
}

// checkMemoryRepo refuses the owner's own note of a repo that is gone or whose code they can't read, so no note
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

// ReadMemory is the owner's notes at their store's head, as their turns read them: USER.md, MEMORY.md and their own
// note of each repo, a missing one empty.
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
		notes = append(notes, MemoryNote{Note: memory.NoteMine, RepoID: id})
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
		notes[i].Gauge = noteGauge(notes[i].Note, false, notes[i].Entries)
	}
	return head, notes, nil
}

// checkSharedMemory refuses with errMemoryRepo a doer who may not read a repo's shared note, which takes Code read, or
// change it, which takes Code write and the Agents unit on. A change checks under the note's lock, reading the repo
// again, so a repo deleted meanwhile is gone and never gets its store back.
func checkSharedMemory(ctx context.Context, doer *user_model.User, repoID int64, change bool) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return errMemoryRepo
	} else if err != nil {
		return err
	}
	perm, err := access_model.GetDoerRepoPermission(ctx, repo, doer)
	if err != nil {
		return err
	}
	if !perm.CanRead(unit_model.TypeCode) || change && (!perm.CanWrite(unit_model.TypeCode) || !repo.UnitEnabled(ctx, unit_model.TypeAgents)) {
		return errMemoryRepo
	}
	return nil
}

// CanChangeSharedMemory reports whether the doer may change the repo's shared note.
func CanChangeSharedMemory(ctx context.Context, doer *user_model.User, repoID int64) (bool, error) {
	err := checkSharedMemory(ctx, doer, repoID, true)
	if errors.Is(err, errMemoryRepo) {
		return false, nil
	}
	return err == nil, err
}

// readSharedMemory is the repo's shared note at its store's head, for a doer who reads the repo's code.
func readSharedMemory(ctx context.Context, doer *user_model.User, repoID int64) (string, []string, error) {
	if err := checkSharedMemory(ctx, doer, repoID, false); err != nil {
		return "", nil, err
	}
	store := memory.RepoStoreOf(repoID)
	if _, err := os.Lstat(gitrepo.RepoLocalPath(store)); errors.Is(err, os.ErrNotExist) {
		return "", nil, nil
	} else if err != nil {
		return "", nil, err
	}
	head, err := memory.Head(ctx, store)
	if err != nil {
		return "", nil, err
	}
	file := memory.File(memory.NoteRepo, repoID)
	files, err := memory.Read(ctx, store, head, file)
	return head, memory.Entries(files[file]), err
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
	Entries []string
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
	Message string           // shown as it is when Author has no action
	Task    string           // "#12" on its repo's own page, "owner/repo#12" elsewhere
	TaskURL string           // only while its repo goes by that name and the owner can read its code
	Person  *user_model.User // who made a shared note's change, Ghost when its trailer names nobody who still is
	Added   []string
	Removed []string
	Latest  bool
	Open    bool // the change a link opens
}

// ReadMemoryNotes is the doer's notes as their Memory pages show them, or the repo's shared note alone, at the
// store's head; older is the note whose list goes further back, and change the commit a link opens, also when it is
// past its note's list.
func ReadMemoryNotes(ctx context.Context, doer *user_model.User, repoID int64, older memory.Note, change string, notes ...memory.Note) (string, []MemoryNoteView, error) {
	var head string
	var store git.RepositoryFacade
	entries := map[memory.Note][]string{}
	if slices.Contains(notes, memory.NoteRepo) {
		if len(notes) != 1 {
			return "", nil, errors.New("the shared note is read alone")
		}
		var err error
		if head, entries[memory.NoteRepo], err = readSharedMemory(ctx, doer, repoID); err != nil {
			return "", nil, err
		}
		store = memory.RepoStoreOf(repoID)
	} else {
		var repoIDs []int64
		if repoID > 0 {
			repoIDs = append(repoIDs, repoID)
		}
		var read []MemoryNote
		var err error
		if head, read, err = ReadMemory(ctx, doer, repoIDs...); err != nil {
			return "", nil, err
		}
		for _, n := range notes {
			entries[n] = noteOf(read, n).Entries
		}
		store = memory.StoreOf(doer.ID)
	}
	tasks := memoryTasks{owner: doer, pageRepoID: repoID, repos: map[string]*repo_model.Repository{}}
	views := make([]MemoryNoteView, 0, len(notes))
	for _, n := range notes {
		id := int64(0)
		if n.OfRepo() {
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
			subject, _, _ := strings.Cut(c.Message, "\n")
			v := MemoryChangeView{Commit: c.Commit, When: c.When, Author: memory.ParseMessage(c.Message), Message: subject, Latest: i == 0, Open: c.Commit == change}
			v.Added, v.Removed = memory.DiffEntries(memory.Entries(before[c.Commit]), memory.Entries(after[c.Commit]))
			if v.Task, v.TaskURL, err = tasks.link(ctx, v.Author); err != nil {
				return "", nil, err
			}
			changes = append(changes, v)
		}
		if n == memory.NoteRepo {
			if err := memoryPeople(ctx, changes); err != nil {
				return "", nil, err
			}
		}
		views = append(views, MemoryNoteView{
			Note: n, RepoID: id, Entries: entries[n], Text: memory.Join(entries[n]), Gauge: noteGauge(n, false, entries[n]),
			Changes: changes, Older: cut && n != older,
		})
	}
	return head, views, nil
}

// memoryPeople names the person of each change of a shared note, Ghost for one whose trailer names nobody who is.
func memoryPeople(ctx context.Context, changes []MemoryChangeView) error {
	ids := make([]int64, 0, len(changes))
	for _, c := range changes {
		if c.Author.UserID > 0 {
			ids = append(ids, c.Author.UserID)
		}
	}
	people, err := user_model.GetUsersMapByIDs(ctx, ids)
	if err != nil {
		return err
	}
	for i := range changes {
		if changes[i].Person = people[changes[i].Author.UserID]; changes[i].Person == nil {
			changes[i].Person = user_model.NewGhostUser()
		}
	}
	return nil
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

// SetMemoryNote replaces a whole note with the doer's text, its entries split by lines of §, each scanned as a save's
// is, within the note's limit. base is the head the page was loaded at: a note changed since is refused as stale.
func SetMemoryNote(ctx context.Context, doer *user_model.User, n memory.Note, repoID int64, text, base string) error {
	if utf8.RuneCountInString(text) > 4*memory.LegacyLimit { // also a note from when it took 5,000, which may shrink
		return agentErr(http.StatusUnprocessableEntity, "invalid", "%s", memory.ErrFull.Error())
	}
	return editMemoryNote(ctx, doer, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
		if base != head {
			if then, err := memory.Read(ctx, store, base, memory.File(n, repoID)); err != nil || then[memory.File(n, repoID)] != current {
				return "", errMemoryStale(head)
			}
		}
		entries := memory.Entries(text)
		size := memory.Size(entries)
		if size > n.Limit() && size >= memory.Size(memory.Entries(current)) && memory.Join(entries) != memory.Join(memory.Entries(current)) { // as an agent's save: a note over its limit only shrinks
			return "", agentErr(http.StatusUnprocessableEntity, "invalid", "%s (%s)", memory.ErrFull.Error(), noteGauge(n, false, entries))
		}
		return memory.Join(entries), scanMemoryEntries(entries)
	}, memory.EditedByOwner)
}

// UndoMemoryChange puts a note back as it was before one of its changes, when it still holds what that change left:
// a later change is never undone with it.
func UndoMemoryChange(ctx context.Context, doer *user_model.User, n memory.Note, repoID int64, commit string) error {
	return editMemoryNote(ctx, doer, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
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
// note changed since is refused as stale, so the doer sees what the restore drops.
func RestoreMemoryChange(ctx context.Context, doer *user_model.User, n memory.Note, repoID int64, commit, base string) error {
	return editMemoryNote(ctx, doer, n, repoID, func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error) {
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

func scanMemoryEntries(entries []string) error {
	for _, e := range entries {
		if err := scanMemoryEntry(e); err != nil {
			return err
		}
	}
	return nil
}

// memoryPlace is where a note is kept: its store, the lock every change holds, and how a change's message names who
// made it.
type memoryPlace struct {
	store   git.RepositoryFacade
	lock    string
	create  func(context.Context, git.RepositoryFacade) error
	message func(subject string) string
}

func memoryPlaceOf(doer *user_model.User, n memory.Note, repoID int64) memoryPlace {
	if n == memory.NoteRepo {
		return memoryPlace{
			store: memory.RepoStoreOf(repoID),
			lock:  memory.RepoLockKey(repoID),
			create: func(ctx context.Context, store git.RepositoryFacade) error {
				return memory.CreateRepoStore(ctx, store, repoID)
			},
			message: func(subject string) string { return memory.WithBy(subject, doer.ID) },
		}
	}
	return memoryPlace{
		store: memory.StoreOf(doer.ID),
		lock:  memory.LockKey(doer.ID),
		create: func(ctx context.Context, store git.RepositoryFacade) error {
			return memory.CreateStore(ctx, store, doer.ID)
		},
		message: func(subject string) string { return subject + "\n" },
	}
}

// editMemoryNote writes what edit makes of a note, under its lock, as one commit by the doer: one of their own notes,
// or a repo's shared note, which they change with Code write while the repo's Agents unit is on. A shared note's
// every entry is scanned, also one an undo or restore brings back.
func editMemoryNote(ctx context.Context, doer *user_model.User, n memory.Note, repoID int64, edit func(ctx context.Context, store git.RepositoryFacade, head, current string) (string, error), subject string) error {
	if !n.Valid() || n.OfRepo() != (repoID > 0) {
		return agentErr(http.StatusUnprocessableEntity, "invalid", "unknown note")
	}
	if n != memory.NoteRepo {
		if ok, err := HasMemory(ctx, doer); err != nil {
			return err
		} else if !ok {
			return errMemoryOff
		}
	}
	place := memoryPlaceOf(doer, n, repoID)
	release, err := globallock.Lock(ctx, place.lock)
	if err != nil {
		return err
	}
	defer release()
	switch n {
	case memory.NoteRepo:
		if err := checkSharedMemory(ctx, doer, repoID, true); err != nil {
			return err
		}
	case memory.NoteMine:
		if err := checkMemoryRepo(ctx, doer, repoID); err != nil {
			return err
		}
	}
	if err := place.create(ctx, place.store); err != nil {
		return err
	}
	head, err := memory.Head(ctx, place.store)
	if err != nil {
		return err
	}
	file := memory.File(n, repoID)
	files, err := memory.Read(ctx, place.store, head, file)
	if err != nil {
		return err
	}
	text, err := edit(ctx, place.store, head, files[file])
	if err != nil || text == files[file] {
		return err
	}
	if n == memory.NoteRepo {
		if err := scanMemoryEntries(memory.Entries(text)); err != nil {
			return err
		}
	}
	_, err = memory.Write(ctx, place.store, head, map[string]memory.Change{file: {Content: text}}, place.message(subject), agentSig())
	return err
}
