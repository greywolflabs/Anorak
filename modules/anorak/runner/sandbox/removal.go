// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// beforeFinishRemoval lets the saved-work end-to-end test hold a removal; only its build sets it.
var beforeFinishRemoval func(runner.InventoryEntry)

// errOtherRemoval is the server's word for another removal than the one a record keeps.
var errOtherRemoval = errors.New("the record keeps the server's word for another removal")

// AuthorizeRemoval keeps the server's word to remove what an instruction names on its record, at its generation,
// before anything is removed. A save's is checked against the receipt it names: the record's own, or, for one the
// host lost, the published bundle's checksum or an empty save; a receipt that matches neither blocks the save
// upload_failed. A quarantined folder goes for its deleted repo, whose word replaces a save's, or on the receipt of a
// save of itself, which only its clear makes: never on one for the workspace it was.
func (u *UnixUser) AuthorizeRemoval(ctx context.Context, inst runner.RemovalInstruction) error {
	if u.records == nil {
		return errors.New("the sandbox keeps no workspace records")
	}
	e := inst.Subject
	removal := &Removal{Reason: inst.Reason, Operation: inst.Operation, Disposition: inst.Disposition}
	switch d := inst.Disposition; inst.Reason {
	case agent.RemovalSaved:
		bundle := d != nil && !d.Empty && d.SavedID > 0 && d.Checksum != ""
		empty := d != nil && d.Empty && d.SavedID == 0 && d.Checksum == ""
		if !agent.ValidOperation(inst.Operation) || !bundle && !empty || d.Operation != inst.Operation {
			return fmt.Errorf("an invalid removal of a saved %+v", e.WorkspaceReport)
		}
	case agent.RemovalRepoDeleted:
		if inst.Operation != "" || d != nil {
			return fmt.Errorf("an invalid removal for the deleted repo of %+v", e.WorkspaceReport)
		}
	default:
		return fmt.Errorf("no removal for %q", inst.Reason)
	}
	key := entryKey(e)
	defer u.lockScope(key)()
	var mismatch bool
	keep := func(save *SaveBinding, kept **Removal, blocker **agent.Blocker) (bool, error) {
		write, err := authorize(removal, save, kept, blocker)
		mismatch = errors.Is(err, runner.ErrUnexpectedAnswer)
		if err != nil && !mismatch {
			return false, err
		}
		if write {
			if err := ctx.Err(); err != nil {
				return false, err // the gate closed while the record waited for its lock
			}
		}
		return write, nil
	}
	var write func() error
	var changed bool
	var err error
	switch {
	case e.Quarantine != "":
		_, d, lerr := u.records.loadDamaged(e.Quarantine)
		if lerr != nil || d.Key != key || d.Gen != e.Gen {
			return cmp.Or(lerr, errSaveNotReady)
		}
		changed, err = keep(d.ownSave(), &d.Removal, &d.Blocker)
		write = func() error { return u.records.saveDamaged(d) }
	case e.Kind == agent.WorkspaceMirror:
		m, has, lerr := u.records.loadMirror(key.Mirror())
		if lerr != nil || !has || m.Gen != e.Gen {
			return cmp.Or(lerr, errSaveNotReady)
		}
		changed, err = keep(m.Save, &m.Removal, &m.Blocker)
		write = func() error { return u.records.saveMirror(m) }
	default:
		rec, has, lerr := u.records.load(key)
		if lerr != nil || !has || rec.Gen != e.Gen {
			return cmp.Or(lerr, errSaveNotReady)
		}
		changed, err = keep(rec.Save, &rec.Removal, &rec.Blocker)
		write = func() error { return u.records.save(rec) }
	}
	if err != nil {
		return err
	}
	if changed {
		if err := write(); err != nil {
			return err
		}
	}
	if mismatch {
		return fmt.Errorf("%w: the server's receipt for the save isn't what was sent", runner.ErrUnexpectedAnswer)
	}
	return nil
}

// authorize checks the server's word against the save a record keeps and keeps it, with the receipt it stands in for
// when the host lost its own. A receipt that doesn't match blocks the save, wrapping ErrUnexpectedAnswer.
func authorize(removal *Removal, save *SaveBinding, kept **Removal, blocker **agent.Blocker) (bool, error) {
	switch {
	case *kept != nil && (*kept).equal(removal):
		return false, nil
	case *kept != nil && (*kept).Reason == agent.RemovalRepoDeleted:
		return false, nil // the deleted repo's word already holds
	case removal.Reason == agent.RemovalRepoDeleted:
		*kept = removal
		return true, nil
	case *kept != nil:
		return false, errOtherRemoval
	case save == nil || save.Operation != removal.Operation:
		return false, errSaveNotReady
	}
	d := *removal.Disposition
	switch {
	case save.Receipt != nil && *save.Receipt == d:
	case save.Receipt != nil:
	case save.Phase == SavePhaseArtifactReady && save.Artifact != nil && !d.Empty && d.Checksum == save.Artifact.Checksum:
		save.Phase, save.Receipt = SavePhaseReceiptDurable, &d // the receipt the host lost
	case save.Phase == SavePhaseEmptyPending && d.Empty:
		save.Phase, save.Receipt = SavePhaseEmptyDurable, &d
	case save.Phase == SavePhaseDraining:
		return false, errSaveNotReady // nothing was sent yet
	}
	if save.Receipt == nil || *save.Receipt != d {
		changed := blocker != nil && setBlocker(blocker, agent.BlockerUploadFailed, "the server's receipt for the save isn't what was sent")
		return changed, runner.ErrUnexpectedAnswer
	}
	*kept = removal
	return true, nil
}

// Removals are the entries whose records keep the server's word to remove them.
func (u *UnixUser) Removals() ([]runner.InventoryEntry, error) {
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
	damaged, err := u.records.listDamaged()
	if err != nil {
		return nil, err
	}
	var entries []runner.InventoryEntry
	for _, r := range recs {
		if r.Removal != nil {
			entries = append(entries, stepEntry(r))
		}
	}
	for _, m := range mirrors {
		if m.Removal != nil {
			entries = append(entries, mirrorEntry(m))
		}
	}
	for _, d := range damaged {
		if d.Removal != nil {
			entries = append(entries, damagedEntry(d))
		}
	}
	return entries, nil
}

// FinishRemoval removes what an entry's kept word names, under the scope's lock: once the record's OS user is still
// that account, a workspace's executions are confirmed gone, and no workspace or quarantined folder of a mirror's scope
// is left. The folder goes first, synced, then its record, then its save's bundle; the word stays until the folder is
// gone, so a failure or a restart tries again.
func (u *UnixUser) FinishRemoval(ctx context.Context, e runner.InventoryEntry) error {
	if u.records == nil {
		return nil
	}
	if beforeFinishRemoval != nil {
		beforeFinishRemoval(e) // before any lock, so what waits on the removal waits for it and not for a lock
	}
	key := entryKey(e)
	unlock, _, err := u.lockUnit(key)
	if err != nil {
		return err
	}
	defer unlock()
	var save *SaveBinding
	switch {
	case e.Quarantine != "":
		_, d, err := u.records.loadDamaged(e.Quarantine)
		if err != nil || d.Key != key || d.Gen != e.Gen || d.Removal == nil {
			return cmp.Or(err, errSaveNotReady)
		}
		if ok, _ := accountReady(d.OSUser, d.UID, new(*agent.Blocker)); !ok {
			return errSaveNotReady
		}
		if clearing(d.Clear) && d.Removal.Reason == agent.RemovalSaved {
			if found, _, err := u.damagedQuiet(ctx, d); err != nil || len(found) > 0 {
				return cmp.Or(err, u.restartRemoval(&d.Clear, &d.Save, &d.Removal, &d.Blocker, func() error { return u.records.saveDamaged(d) }))
			}
		}
		save = d.Save
	case e.Kind == agent.WorkspaceMirror:
		m, has, err := u.records.loadMirror(key.Mirror())
		if err != nil || !has || m.Gen != e.Gen || m.Removal == nil {
			return cmp.Or(err, errSaveNotReady)
		}
		if ok, changed := accountReady(m.OSUser, actingUID(m.OSUser, m.UID), &m.Blocker); !ok {
			return cmp.Or(writeIf(changed, func() error { return u.records.saveMirror(m) }), errSaveNotReady)
		}
		if live, quarantine, err := u.scopeInUse(key); err != nil || live || quarantine != "" {
			return cmp.Or(err, errSaveNotReady)
		}
		if clearing(m.Clear) && m.Removal.Reason == agent.RemovalSaved {
			if found, _, err := u.mirrorQuiet(ctx, m); err != nil || len(found) > 0 {
				return cmp.Or(err, u.restartRemoval(&m.Clear, &m.Save, &m.Removal, &m.Blocker, func() error { return u.records.saveMirror(m) }))
			}
		}
		save = m.Save
	default:
		rec, has, err := u.records.load(key)
		if err != nil || !has || rec.Gen != e.Gen || rec.Removal == nil {
			return cmp.Or(err, errSaveNotReady)
		}
		if ok, changed := accountReady(rec.OSUser, rec.UID, &rec.Blocker); !ok {
			return cmp.Or(writeIf(changed, func() error { return u.records.save(rec) }), errSaveNotReady)
		}
		saved := rec.Removal.Reason == agent.RemovalSaved
		if clearing(rec.Clear) && (saved || rec.State == StateRecoveryRequired) {
			// a clear's folder is checked a last time: what holds it open now may have written after the export
			_, busy, err := u.quietLocked(ctx, rec)
			switch {
			case err != nil:
				return err
			case busy != "" && saved: // a program, execution or terminal now may have written after the export
				return u.restartRemoval(&rec.Clear, &rec.Save, &rec.Removal, &rec.Blocker, func() error { return u.records.save(rec) })
			case busy != "":
				return errSaveNotReady
			}
			rec.Execs = nil
		} else {
			running, killed, err := u.idle(ctx, rec)
			switch {
			case err != nil:
				return err
			case killed:
				rec.State = StateRecoveryRequired // the word stays, for the admin's recovery
				return cmp.Or(u.records.save(rec), runner.ErrSaveBlocked)
			case running:
				return errSaveNotReady
			}
		}
		save = rec.Save
	}
	if err := u.removeLocked(ctx, e, key); err != nil {
		return err
	}
	return u.dropSave(save)
}

// restartRemoval starts a clearing record's save over instead of removing it, keeping the record as written: the save
// the server holds stays as Saved work, and the folder goes only on a new one's receipt.
func (u *UnixUser) restartRemoval(c **ClearState, save **SaveBinding, removal **Removal, blocker **agent.Blocker, write func() error) error {
	dropped := restart(*c, save, removal, blocker)
	if err := write(); err != nil {
		return err
	}
	return cmp.Or(u.dropSave(dropped), errSaveNotReady)
}

// savesOfScope are the saves of a mirror and its quarantined folders, which a deleted repo's last workspace takes along.
func (u *UnixUser) savesOfScope(k MirrorKey) ([]*SaveBinding, error) {
	var saves []*SaveBinding
	if m, has, err := u.records.loadMirror(k); err != nil {
		return nil, err
	} else if has && m.Save != nil {
		saves = append(saves, m.Save)
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return nil, err
	}
	for _, d := range damaged {
		if d.Save != nil && d.Person == k.Person && d.OSUser == k.OSUser && d.UID == k.UID && d.Repo == k.Repo {
			saves = append(saves, d.Save)
		}
	}
	return saves, nil
}

func writeIf(changed bool, write func() error) error {
	if changed {
		return write()
	}
	return nil
}

// dropSave deletes a removed record's save from the spool, synced, and takes its bundle off the budget. One a crash
// leaves behind, which no record names anymore, goes at the next start.
func (u *UnixUser) dropSave(save *SaveBinding) error {
	if save == nil || u.saves == nil {
		return nil
	}
	if !agent.ValidOperation(save.Operation) {
		return fmt.Errorf("a save operation %q that names no directory of the spool", save.Operation)
	}
	if err := os.RemoveAll(filepath.Join(u.saves.dir, save.Operation)); err != nil {
		return err
	}
	if err := syncDir(u.saves.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if a := save.Artifact; a != nil && (save.Phase == SavePhaseArtifactReady || save.Phase == SavePhaseReceiptDurable) {
		u.saves.mu.Lock()
		u.saves.retained = max(0, u.saves.retained-a.Size)
		u.saves.mu.Unlock()
	}
	return nil
}
