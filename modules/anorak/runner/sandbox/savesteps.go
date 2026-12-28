// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

var _ runner.SaveSandbox = (*UnixUser)(nil)

func entryKey(e runner.InventoryEntry) Key {
	return Key{Person: e.Person, OSUser: e.OSUser, UID: e.OSUID, Repo: e.Repo, Kind: e.Kind, Task: e.Task}
}

// Saves are the bound saves of workspaces, mirrors and quarantined folders being cleared. The save a quarantined folder
// carried from the workspace it was waits for the host's admin, so it isn't one.
func (u *UnixUser) Saves() ([]runner.BoundSave, error) {
	if u.records == nil {
		return nil, nil
	}
	recs, err := u.records.list()
	if err != nil {
		return nil, err
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return nil, err
	}
	var saves []runner.BoundSave
	add := func(e runner.InventoryEntry, s *SaveBinding, removing bool) {
		saves = append(saves, runner.BoundSave{InventoryEntry: e, Reason: s.Reason, Tasks: slices.Clone(s.Tasks), TasksFrozen: s.TasksFrozen, TasksSent: s.TasksSent, Removing: removing})
	}
	for _, r := range recs {
		if r.Save != nil {
			add(stepEntry(r), r.Save, r.Removal != nil)
		}
	}
	for _, m := range mirrors {
		if m.Save != nil {
			e := mirrorEntry(m)
			if m.Person == UnattributedPerson && m.Save.Reason == agent.SaveCleared {
				e.Blocker = m.Blocker // why it has no person isn't its save's blocker: the clear saves it as no one's
				if e.Blocker != nil && e.Blocker.Code == agent.BlockerUnattributed {
					e.Blocker = nil
				}
			}
			add(e, m.Save, m.Removal != nil)
		}
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return nil, err
	}
	for _, d := range damaged {
		if s := d.ownSave(); s != nil {
			add(damagedEntry(d), s, d.Removal != nil)
		}
	}
	return saves, nil
}

// stepEntry is a record's entry for its save's and removal's steps: a folder left for the admin holds them back,
// unless the admin's clear saves it as it stands and removes it, or removes it unsaved for its deleted repository.
func stepEntry(r *Record) runner.InventoryEntry {
	e := recordEntry(r)
	if r.State == StateRecoveryRequired && clearing(r.Clear) {
		e.Blocked, e.Blocker = false, r.Blocker
	}
	return e
}

// draining reports whether a record's save is the entry's, still draining, and no removal is under way.
func draining(save *SaveBinding, removal *Removal, gen int64, e runner.InventoryEntry) bool {
	return gen == e.Gen && save != nil && removal == nil && save.Operation == e.Operation && save.Phase == SavePhaseDraining
}

// DrainSave checks once, under the scope's lock, whether a draining save can freeze its tasks: a workspace whose
// executions are confirmed gone, or a mirror none of whose scope's workspaces or quarantined folders are left, either
// still the account its record names. A workspace change a crash cut short is settled first. It never waits: a step
// that can't go on now is tried again later.
func (u *UnixUser) DrainSave(ctx context.Context, e runner.InventoryEntry) (bool, error) {
	key := entryKey(e)
	defer u.lockScope(key)()
	if e.Quarantine != "" {
		return u.drainDamaged(ctx, key, e)
	}
	if e.Kind == agent.WorkspaceMirror {
		return u.drainMirror(ctx, key, e)
	}
	rec, has, err := u.records.load(key)
	if err != nil || !has || !draining(rec.Save, rec.Removal, rec.Gen, e) {
		return false, cmp.Or(err, errSaveNotReady)
	}
	if rec.Save.TasksFrozen {
		return true, nil
	}
	cleared := rec.State == StateRecoveryRequired && clearing(rec.Clear) // the admin's clear saves it as it stands
	// under the scope's lock a folder still being made or changed is one a crash left: no prepare runs on it
	if rec.State != StateReady && rec.State != StateCreating && rec.State != StateChanging && !cleared {
		return false, nil
	}
	ok, changed := accountReady(rec.OSUser, rec.UID, &rec.Blocker)
	if !ok {
		if changed {
			return false, u.saveLive(ctx, rec)
		}
		return false, nil
	}
	if clearing(rec.Clear) {
		if _, busy, err := u.quietLocked(ctx, rec); err != nil || busy != "" {
			return false, cmp.Or(err, writeIf(changed, func() error { return u.saveLive(ctx, rec) }))
		}
		return u.drained(ctx, rec)
	}
	// nothing may run in it, a terminal's shell neither, before a change a crash cut short is settled
	running, killed, err := u.idle(ctx, rec)
	switch {
	case err != nil:
		return false, err
	case killed:
		rec.State = StateRecoveryRequired
		return false, u.saveLive(ctx, rec)
	case running:
		if changed {
			return false, u.saveLive(ctx, rec)
		}
		return false, nil
	}
	return u.drained(ctx, rec)
}

// drained freezes the tasks of a save whose folder nothing runs in, once a change a crash cut short is settled.
func (u *UnixUser) drained(ctx context.Context, rec *Record) (bool, error) {
	if rec.State == StateChanging {
		return false, u.settle(ctx, rec) // finished, or left for the admin, before anything is saved
	}
	rec.Execs = nil
	frozen := freeze(rec.Save, rec.Tasks, &rec.Blocker)
	return frozen, u.saveLive(ctx, rec)
}

// afterMirrorDrain lets the saved-work end-to-end test see each drain of a mirror; only its build sets it.
var afterMirrorDrain func(frozen bool)

// drainMirror is DrainSave for a mirror, which shows quarantined while a quarantined folder of its scope is left.
func (u *UnixUser) drainMirror(ctx context.Context, key Key, e runner.InventoryEntry) (frozen bool, err error) {
	if afterMirrorDrain != nil {
		defer func() { afterMirrorDrain(frozen) }()
	}
	m, has, err := u.records.loadMirror(key.Mirror())
	if err != nil || !has || !draining(m.Save, m.Removal, m.Gen, e) {
		return false, cmp.Or(err, errSaveNotReady)
	}
	if m.Save.TasksFrozen {
		return true, nil
	}
	if m.State != StateReady {
		return false, nil
	}
	live, quarantine, err := u.scopeInUse(key)
	if err != nil {
		return false, err
	}
	var changed bool
	switch {
	case quarantine != "":
		changed = setBlocker(&m.Blocker, agent.BlockerQuarantined, "waits for the host's admin to remove "+quarantine)
	case m.Blocker != nil && m.Blocker.Code == agent.BlockerQuarantined:
		m.Blocker, changed = nil, true
	}
	ok := !live && quarantine == ""
	if ok {
		var c bool
		ok, c = accountReady(m.OSUser, actingUID(m.OSUser, m.UID), &m.Blocker)
		changed = changed || c
	}
	if ok && clearing(m.Clear) {
		found, _, err := u.mirrorQuiet(ctx, m)
		if err != nil {
			return false, err
		}
		ok = len(found) == 0
	}
	if !ok && !changed {
		return false, nil
	}
	frozen = ok && freeze(m.Save, m.Tasks, &m.Blocker)
	return frozen, u.saveMirrorLive(ctx, m)
}

// drainDamaged is DrainSave for a quarantined folder being cleared: its own save freezes once nothing of the account's
// holds it open.
func (u *UnixUser) drainDamaged(ctx context.Context, key Key, e runner.InventoryEntry) (bool, error) {
	_, d, err := u.records.loadDamaged(e.Quarantine)
	if err != nil || d.Key != key || d.Gen != e.Gen {
		return false, cmp.Or(err, errSaveNotReady)
	}
	save := d.ownSave()
	if !draining(save, d.Removal, d.Gen, e) || !clearing(d.Clear) {
		return false, errSaveNotReady
	}
	if save.TasksFrozen {
		return true, nil
	}
	ok, changed := accountReady(d.OSUser, d.UID, &d.Blocker)
	if ok {
		found, _, err := u.damagedQuiet(ctx, d)
		if err != nil {
			return false, err
		}
		ok = len(found) == 0
	}
	if !ok && !changed {
		return false, nil
	}
	frozen := ok && freeze(save, d.Tasks, &d.Blocker)
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return frozen, u.records.saveDamaged(d)
}

// scopeInUse reports whether a workspace of the scope a mirror's key names is left, and the path of a quarantined
// folder of it, whoever's: they share the mirror's paths.
func (u *UnixUser) scopeInUse(key Key) (live bool, quarantine string, err error) {
	recs, err := u.records.list()
	if err != nil {
		return false, "", err
	}
	live = slices.ContainsFunc(recs, func(r *Record) bool { return r.OSUser == key.OSUser && r.Repo == key.Repo })
	if !live { // an added repo's folder is made from the mirror too
		if live, err = u.records.addedInScope(key.OSUser, key.Repo); err != nil {
			return false, "", err
		}
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return false, "", err
	}
	if i := slices.IndexFunc(damaged, func(d *Damaged) bool { return d.OSUser == key.OSUser && d.Repo == key.Repo }); i >= 0 {
		quarantine = damaged[i].Path
	}
	return live, quarantine, nil
}

// accountReady checks that the OS user a record names is still that account. One gone, or another's under its name,
// blocks the save with account_unavailable until it is back; it reports whether the blocker changed.
func accountReady(osUser string, uid int, blocker **agent.Blocker) (ok, changed bool) {
	if account, err := lookupUser(osUser); err == nil && account.Uid == strconv.Itoa(uid) {
		if *blocker != nil && (*blocker).Code == agent.BlockerAccountUnavailable {
			*blocker = nil
			return true, true
		}
		return true, false
	}
	return false, setBlocker(blocker, agent.BlockerAccountUnavailable, fmt.Sprintf("the OS user %s with uid %d is gone or another account's", osUser, uid))
}

// lookupUser finds an OS account by name; a test makes one gone, or gives the account mode's a home of the test's.
var lookupUser = user.Lookup

// freeze fixes a drained save's tasks, the record's, sorted without repeats; none is a frozen empty list. More than a
// save of its reason names leaves them unfrozen, blocked with too_many.
func freeze(save *SaveBinding, tasks []int64, blocker **agent.Blocker) bool {
	if b := overLimitFor(tasks, save.Reason); b != nil {
		setBlocker(blocker, b.Code, b.Detail)
		return false
	}
	save.Tasks, save.TasksFrozen = slices.Compact(slices.Sorted(slices.Values(tasks))), true
	return true
}

// SentTasks records that the server acknowledged a save's frozen tasks, which lets its export run, unless the step
// ended first.
func (u *UnixUser) SentTasks(ctx context.Context, e runner.InventoryEntry) error {
	return u.binding(e, func(save *SaveBinding, _ **agent.Blocker) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if save.Phase != SavePhaseDraining || !save.TasksFrozen {
			return false, errSaveNotReady
		}
		write := !save.TasksSent
		save.TasksSent = true
		return write, nil
	})
}

// SaveReceived keeps the server's receipt for a save on its record, checked against what was sent: a bundle's for an
// artifact_ready save, its checksum the published one's, and an empty one for an empty_pending save. The same receipt
// again changes nothing; another is refused.
func (u *UnixUser) SaveReceived(ctx context.Context, e runner.InventoryEntry, receipt agent.SaveReceipt) error {
	return u.binding(e, func(save *SaveBinding, _ **agent.Blocker) (bool, error) {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		bundle := !receipt.Empty && receipt.SavedID > 0
		empty := receipt.Empty && receipt.SavedID == 0 && receipt.Checksum == ""
		switch {
		case receipt.Operation != save.Operation:
		case save.Receipt != nil:
			if *save.Receipt == receipt {
				return false, nil
			}
		case save.Phase == SavePhaseArtifactReady && save.Artifact != nil && bundle && receipt.Checksum == save.Artifact.Checksum:
			save.Phase, save.Receipt = SavePhaseReceiptDurable, &receipt
			return true, nil
		case save.Phase == SavePhaseEmptyPending && empty:
			save.Phase, save.Receipt = SavePhaseEmptyDurable, &receipt
			return true, nil
		case save.Phase != SavePhaseArtifactReady && save.Phase != SavePhaseEmptyPending:
			return false, errSaveNotReady
		}
		return false, fmt.Errorf("%w: a receipt that isn't the save's", runner.ErrUnexpectedAnswer)
	})
}

// BlockSave records why a save can't go on until the host's admin acts, such as an upload the server refused, unless
// the step ended first.
func (u *UnixUser) BlockSave(ctx context.Context, e runner.InventoryEntry, code agent.BlockerCode, detail string) error {
	return u.block(ctx, e, code, detail)
}

// OpenSave opens an artifact_ready save's bundle for its upload, checked again while it is read: a bundle gone,
// another size, or bytes that aren't the published ones block the save with artifact_missing, never exported again.
func (u *UnixUser) OpenSave(ctx context.Context, e runner.InventoryEntry) (*runner.SaveUpload, error) {
	if u.saves == nil {
		return nil, errors.New("the sandbox keeps no spool for saves")
	}
	if err := u.recheckClear(ctx, e); err != nil {
		return nil, err
	}
	var up *runner.SaveUpload
	if err := u.binding(e, func(save *SaveBinding, blocker **agent.Blocker) (bool, error) {
		a := save.Artifact
		if save.Phase != SavePhaseArtifactReady || a == nil || save.Reason == agent.SaveCleared && !save.Rechecked {
			return false, errSaveNotReady
		}
		missing := func(detail string) (bool, error) {
			if err := ctx.Err(); err != nil {
				return false, err // the gate closed while the bundle was looked at
			}
			return setBlocker(blocker, agent.BlockerArtifactMissing, detail), nil
		}
		f, err := openBundle(filepath.Join(u.saves.dir, a.File))
		if errors.Is(err, os.ErrNotExist) {
			return missing("the published bundle is gone")
		} else if err != nil {
			return false, err
		}
		if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() != a.Size {
			f.Close()
			if err != nil {
				return false, err
			}
			return missing("the published bundle isn't the size it was published at")
		}
		up = &runner.SaveUpload{
			Manifest: a.Manifest, Size: a.Size, Checksum: a.Checksum,
			Bundle: &checkedBundle{f: f, hash: sha256.New(), size: a.Size, checksum: a.Checksum},
		}
		return false, nil
	}); err != nil {
		return nil, err
	}
	if up == nil {
		return nil, runner.ErrSaveBlocked
	}
	return up, nil
}

// openBundle opens a published bundle; a test acts while it does.
var openBundle = os.Open

// checkedBundle reads a published bundle and fails at its end, instead of io.EOF, when its bytes aren't the ones
// published, so an upload never completes with them.
type checkedBundle struct {
	f        *os.File
	hash     hash.Hash
	n, size  int64
	checksum string
}

func (b *checkedBundle) Read(p []byte) (int, error) {
	k, err := b.f.Read(p)
	b.n += int64(k)
	_, _ = b.hash.Write(p[:k])
	if b.n > b.size || errors.Is(err, io.EOF) && (b.n != b.size || hex.EncodeToString(b.hash.Sum(nil)) != b.checksum) {
		return k, runner.ErrArtifactChanged
	}
	return k, err
}

func (b *checkedBundle) Close() error { return b.f.Close() }
