// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/memory"
	"gitea.dev/modules/git/gitrepo"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/services/cron"

	"xorm.io/builder"
)

// Agents keep a repo's shared note (docs/anorak/agents.md, "Memory") on a host that knows it: each change is a commit
// of the repo's store naming its person, task, attempt and call, and an x.memory.shared line in the task's chat, which
// a sweep writes again from the commit when the first try didn't land.

// saveSharedMemory applies an agent's save to its repo's shared note under the note's lock, as the turn's credential
// owner, who must still have Code write there with the Agents unit on, checked again on every call. Its key is kept
// apart from the owner's own saves'. The change's chat line follows once the lock is let go.
func saveSharedMemory(ctx context.Context, l *leaseMemory, s MemorySave, attemptID, call string) (*MemoryResult, error) {
	result, err := commitSharedSave(ctx, l, s, attemptID, call)
	if err != nil || !result.Changed {
		return result, err
	}
	if err := journalSharedCommit(ctx, l.repo, result.Head); err != nil {
		logAgentError("note a change of the shared memory of", l.repo, l.index, err) // the sweep writes it later
	}
	return result, nil
}

func commitSharedSave(ctx context.Context, l *leaseMemory, s MemorySave, attemptID, call string) (*MemoryResult, error) {
	s.Content = strings.ReplaceAll(s.Content, "\r\n", "\n")
	if s.Action != memory.ActionRemove {
		if err := scanMemoryEntry(s.Content); err != nil {
			return nil, err
		}
	}
	release, err := globallock.Lock(ctx, memory.RepoLockKey(s.RepoID))
	if err != nil {
		return nil, err
	}
	defer release()

	if err := checkSharedMemory(ctx, l.owner, s.RepoID, true); err != nil { // also before a retry's answer
		return nil, err
	}
	request := serverDigest(string(memory.NoteRepo), strconv.FormatInt(s.RepoID, 10), string(s.Action), s.Content, s.Match)
	key := ""
	if s.Key != "" {
		key = serverDigest("shared", strconv.FormatInt(s.RepoID, 10), s.Key)
		if op, has, err := anorak_model.GetMemoryOp(ctx, l.owner.ID, key); err != nil {
			return nil, err
		} else if has && op.Request != request {
			return nil, agentErr(http.StatusConflict, "idempotency_key_reused", "the idempotency key was used for another save")
		} else if has {
			var result MemoryResult
			return &result, json.Unmarshal([]byte(op.Result), &result)
		}
	}
	store := memory.RepoStoreOf(s.RepoID)
	if err := memory.CreateRepoStore(ctx, store, s.RepoID); err != nil {
		return nil, err
	}
	head, err := memory.Head(ctx, store)
	if err != nil {
		return nil, err
	}
	file := memory.File(memory.NoteRepo, s.RepoID)
	files, err := memory.Read(ctx, store, head, file)
	if err != nil {
		return nil, err
	}
	before := memory.Entries(files[file])
	after, err := memory.Apply(memory.NoteRepo.Limit(), before, s.Action, s.Content, s.Match)
	if err != nil {
		return nil, memoryApplyErr(err, noteGauge(memory.NoteRepo, false, before))
	}
	result := &MemoryResult{Head: head, Entries: after, Gauge: noteGauge(memory.NoteRepo, false, after)}
	if memory.Join(after) != memory.Join(before) {
		message := memory.Trailers{By: l.owner.ID, RepoID: l.repo.ID, Index: l.index, Attempt: attemptID, Call: call}.Message(fmt.Sprintf("%s by %s", s.Action, s.Actor))
		if result.Head, err = memory.Write(ctx, store, head, map[string]memory.Change{file: {Content: memory.Join(after)}}, message, agentSig()); err != nil {
			return nil, err
		}
		result.Changed = true
	}
	if key != "" {
		b, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if err := anorak_model.InsertMemoryOp(ctx, &anorak_model.MemoryOp{OwnerID: l.owner.ID, Key: key, Request: request, Commit: result.Head, Result: string(b)}); err != nil {
			return nil, err
		}
	}
	return result, nil
}

// journalSharedCommit writes the chat line of one commit of the repo's shared note.
func journalSharedCommit(ctx context.Context, repo *repo_model.Repository, commit string) error {
	store := memory.RepoStoreOf(repo.ID)
	file := memory.File(memory.NoteRepo, repo.ID)
	changes, err := memory.Log(ctx, store, commit, file, 1)
	if err != nil || len(changes) == 0 || changes[0].Commit != commit {
		return err
	}
	after, before, err := memory.Versions(ctx, store, file, changes)
	if err != nil {
		return err
	}
	return journalSharedChange(ctx, repo, changes[0], before[commit], after[commit])
}

// journalSharedChange writes x.memory.shared for an agent's change of the repo's shared note to the task its commit
// names, once: nothing for a change no task made, or whose task is gone.
func journalSharedChange(ctx context.Context, repo *repo_model.Repository, c memory.FileChange, before, after string) error {
	author, trailers := memory.ParseMessage(c.Message), memory.ParseTrailers(c.Message)
	if author.By != "task" && author.By != "review" || trailers.RepoID != repo.ID || trailers.Index == 0 {
		return nil
	}
	added, removed := memory.DiffEntries(memory.Entries(before), memory.Entries(after))
	data, err := json.Marshal(agent.MemoryShared{
		Action: author.Action, Added: cutEntries(added), Removed: cutEntries(removed), Commit: c.Commit,
		By: trailers.By, Review: author.By == "review", Call: trailers.Call,
	})
	if err != nil {
		return err
	}
	id := digestID("memory.shared", strconv.FormatInt(repo.ID, 10), c.Commit)
	_, err = appendAgentTask(ctx, repo, trailers.Index, func(task *anorak_model.AgentTask) (*writePlan, error) {
		if task == nil {
			return &writePlan{done: true}, nil
		}
		if _, has, err := anorak_model.GetAgentEventByKey(ctx, task.ID, id); err != nil || has {
			return &writePlan{done: true}, err
		}
		return &writePlan{events: []agent.Envelope{{ID: id, Kind: agent.KindMemoryShared, Actor: agent.Actor{Type: agent.ActorSystem}, Data: data}}}, nil
	})
	return err
}

func cutEntries(entries []string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, cutUTF8(e, 500))
	}
	return out
}

var registerSweepSharedMemoryTask = func() error {
	return cron.RegisterTask("anorak_memory_shared_sweep", &cron.BaseConfig{Enabled: true, RunAtStart: true, Schedule: "@every 5m"},
		func(ctx context.Context, _ *user_model.User, _ *cron.BaseConfig) error {
			return SweepSharedMemory(ctx)
		})
}

// SweepSharedMemory writes every chat line of a change of a shared note still missing from its task's journal, and runs
// the upgrade's move of the instance owner's own notes of repos into their shared notes.
func SweepSharedMemory(ctx context.Context) error {
	if err := MoveOwnerRepoNotes(ctx); err != nil {
		log.Error("%s agents move the instance owner's notes of repos into their shared notes: %v", logPrefix, err)
	}
	ids, err := memory.RepoStores()
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := sweepSharedStore(ctx, id); err != nil {
			log.Error("%s agents note the changes of the shared memory of repo %d: %v", logPrefix, id, err)
		}
	}
	return nil
}

// sweepSharedStore walks the repo's store from its cursor, which moves only past the commits whose chat line is in.
func sweepSharedStore(ctx context.Context, repoID int64) error {
	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return nil // its deletion removes the store
	} else if err != nil {
		return err
	}
	store := memory.RepoStoreOf(repoID)
	head, err := memory.Head(ctx, store)
	if err != nil {
		return err
	}
	cursor, err := memory.Journaled(ctx, store)
	if err != nil {
		return err
	}
	changes, err := memory.Since(ctx, store, cursor, head)
	if err != nil || len(changes) == 0 {
		return err
	}
	file := memory.File(memory.NoteRepo, repoID)
	after, before, err := memory.Versions(ctx, store, file, changes)
	if err != nil {
		return err
	}
	done := cursor
	var held error
	for _, c := range changes {
		if held = journalSharedChange(ctx, repo, c, before[c.Commit], after[c.Commit]); held != nil {
			break // a damaged or unreachable journal holds the cursor, so this commit is tried again
		}
		done = c.Commit
	}
	if done != cursor {
		if err := memory.SetJournaled(ctx, store, done, cursor); err != nil {
			return errors.Join(held, err)
		}
	}
	return held
}

// ownerNotesCopied is whether this start ran the upgrade's copy: it copies once per start, so a repo it skipped is
// tried again at the next.
var ownerNotesCopied atomic.Bool

// MoveOwnerRepoNotes is the upgrade of issue 1111: once per start, each of
// the instance owner's own notes of a repo is copied into the repo's shared note, unless that note has a history
// already; and on every run, an own note whose copy is in is removed once every agent host that may run the owner's
// agents reads the shared note, if it still is as it was copied. A repo with an entry the scans refuse is skipped whole
// and named in one admin notice.
func MoveOwnerRepoNotes(ctx context.Context) error {
	instance, err := anorak_model.GetAgentInstance(ctx)
	if err != nil || instance.OwnerUserID == 0 {
		return err
	}
	copyNow := !ownerNotesCopied.Load()
	ids, err := memory.RepoNotes(ctx, memory.StoreOf(instance.OwnerUserID))
	if err != nil {
		return err
	}
	removable, err := hostsKnowSharedMemory(ctx, instance.OwnerUserID)
	if err != nil {
		return err
	}
	var refused []string
	for _, id := range ids {
		reason, err := moveOwnerRepoNote(ctx, instance.OwnerUserID, id, copyNow, removable)
		if err != nil {
			return err
		}
		if reason != "" {
			refused = append(refused, reason)
		}
	}
	if !copyNow {
		return nil
	}
	ownerNotesCopied.Store(true)
	if len(refused) == 0 {
		return nil
	}
	return system_model.CreateNotice(ctx, system_model.NoticeTask, "%s",
		"Anorak didn't copy the instance owner's own notes of these repositories into their shared repository memory, and tries again at the next start: "+strings.Join(refused, "; ")+".")
}

// hostsKnowSharedMemory reports whether every agent host that may run the owner's agents knows the repos' shared notes:
// every host but other people's own, retiring ones too, as they finish their turns.
func hostsKnowSharedMemory(ctx context.Context, ownerID int64) (bool, error) {
	var hosts []*anorak_model.AgentRunner
	err := db.GetEngine(ctx).Where(builder.Not{builder.And(builder.Eq{"level": anorak_model.HostLevelPerson}, builder.Neq{"owner_id": ownerID})}).Find(&hosts)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(hosts, func(h *anorak_model.AgentRunner) bool { return !hostKnowsSharedMemory(h) }), nil
}

// moveOwnerRepoNote copies the owner's own note of the repo into its shared note, and removes it once removable, under
// the owner's memory lock and then the repo's; the commit of the copy names the owner's store's commit it copied, which
// marks it done. It answers the repo and why it was skipped, when the scans refused an entry.
func moveOwnerRepoNote(ctx context.Context, ownerID, repoID int64, copyNow, removable bool) (string, error) {
	releaseOwner, err := globallock.Lock(ctx, memory.LockKey(ownerID))
	if err != nil {
		return "", err
	}
	defer releaseOwner()
	releaseRepo, err := globallock.Lock(ctx, memory.RepoLockKey(repoID))
	if err != nil {
		return "", err
	}
	defer releaseRepo()

	repo, err := repo_model.GetRepositoryByID(ctx, repoID)
	if repo_model.IsErrRepoNotExist(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	own := memory.StoreOf(ownerID)
	ownHead, err := memory.Head(ctx, own)
	if err != nil {
		return "", err
	}
	ownFile := memory.File(memory.NoteMine, repoID)
	files, err := memory.Read(ctx, own, ownHead, ownFile)
	if err != nil || files[ownFile] == "" {
		return "", err
	}
	shared := memory.RepoStoreOf(repoID)
	sharedHead := ""
	if _, err := os.Lstat(gitrepo.RepoLocalPath(shared)); err == nil {
		if sharedHead, err = memory.Head(ctx, shared); err != nil {
			return "", err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	root, has, err := memory.Root(ctx, shared, sharedHead)
	if err != nil {
		return "", err
	}
	var copiedAt string
	switch t := memory.ParseTrailers(root.Message); {
	case has && t.MovedFrom == ownerID:
		copiedAt = t.MovedAt
	case has: // someone started the shared note: the owner's stays theirs
		return "", nil
	case !copyNow:
		return "", nil
	default:
		entries := memory.Entries(files[ownFile])
		if err := scanMemoryEntries(entries); err != nil {
			refusal, ok := errors.AsType[*AgentError](err)
			if !ok {
				return "", err
			}
			return repo.FullName() + " (" + refusal.Msg + ")", nil
		}
		if err := memory.CreateRepoStore(ctx, shared, repoID); err != nil {
			return "", err
		}
		message := memory.Trailers{By: ownerID, MovedFrom: ownerID, MovedAt: ownHead}.Message(memory.CopiedFromOwner)
		if _, err := memory.Write(ctx, shared, "", map[string]memory.Change{memory.File(memory.NoteRepo, repoID): {Content: memory.Join(entries)}}, message, agentSig()); err != nil {
			return "", err
		}
		copiedAt = ownHead
	}
	if !removable {
		return "", nil
	}
	then, err := memory.Read(ctx, own, copiedAt, ownFile)
	if err != nil || then[ownFile] != files[ownFile] { // changed since the copy: theirs to keep
		return "", err
	}
	_, err = memory.Write(ctx, own, ownHead, map[string]memory.Change{ownFile: {Remove: true}}, memory.MovedToRepo+"\n", agentSig())
	return "", err
}
