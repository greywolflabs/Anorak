// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package sandbox

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
	"gitea.dev/modules/json"
)

// journal keeps a retiring host's tombstones, one file each, and every OS account whose sandbox it used, so the last
// survey still looks where a record that went once pointed.
type journal struct {
	dir string
	mu  sync.Mutex
}

func (j *journal) goneDir() string      { return filepath.Join(j.dir, "gone") }
func (j *journal) accountsPath() string { return filepath.Join(j.dir, "accounts.json") }

func tombstoneName(id agent.InventoryIdentity) string { return id.Key() + ".json" }

// keep writes a tombstone, synced, before its record goes; it remembers the record's OS account too.
func (j *journal) keep(t runner.Tombstone) error {
	if err := j.remember(t.Entry.OSUser); err != nil {
		return err
	}
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return writeSynced(j.goneDir(), tombstoneName(t.Entry.Identity()), b)
}

func (j *journal) accounts() ([]string, error) {
	b, err := os.ReadFile(j.accountsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var accounts []string
	return accounts, json.Unmarshal(b, &accounts)
}

func (j *journal) remember(osUsers ...string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	accounts, err := j.accounts()
	if err != nil {
		return err
	}
	all := slices.Compact(slices.Sorted(slices.Values(append(accounts, osUsers...))))
	if slices.Equal(all, accounts) {
		return nil
	}
	b, err := json.Marshal(all)
	if err != nil {
		return err
	}
	return writeSynced(j.dir, filepath.Base(j.accountsPath()), b)
}

// writeSynced writes name in dir through a temporary file, synced with dir, making dir and its parents private, and
// synced, when they are new.
func writeSynced(dir, name string, b []byte) error {
	if err := runner.MkdirAllSynced(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

// JournalRetirement keeps, from now on, a tombstone in dir of every record that goes, and the OS accounts of every
// record there is, so a retiring host can account for all it held. Attach it before anything can forget a record, at a
// start before Reconcile.
func (u *UnixUser) JournalRetirement(dir string) error {
	if u.records == nil {
		return errors.New("the sandbox keeps no workspace records")
	}
	j := &journal{dir: dir}
	u.records.drop.Lock()
	defer u.records.drop.Unlock()
	var osUsers []string
	recs, err := u.records.list()
	if err != nil {
		return err
	}
	for _, r := range recs {
		osUsers = append(osUsers, r.OSUser)
	}
	mirrors, err := u.records.listMirrors()
	if err != nil {
		return err
	}
	for _, m := range mirrors {
		osUsers = append(osUsers, m.OSUser)
	}
	damaged, err := u.records.listDamaged()
	if err != nil {
		return err
	}
	for _, d := range damaged {
		osUsers = append(osUsers, d.OSUser)
	}
	if err := j.remember(osUsers...); err != nil {
		return err
	}
	// made and linked durably before any drop can write a tombstone into it, so no two race to make it, also when an
	// interrupted attach made it; dir itself is the caller's to link durably
	if err := runner.MkdirAllSynced(j.goneDir()); err != nil {
		return err
	}
	if err := syncDir(j.dir); err != nil {
		return err
	}
	u.records.mu.Lock()
	u.journal, u.records.gone = j, j.keep
	u.records.mu.Unlock()
	return nil
}

func (u *UnixUser) currentJournal() *journal {
	if u.records == nil {
		return nil
	}
	u.records.mu.Lock()
	defer u.records.mu.Unlock()
	return u.journal
}

// Tombstones are the records that went since the journal was attached, which the server hasn't taken yet.
func (u *UnixUser) Tombstones() ([]runner.Tombstone, error) {
	j := u.currentJournal()
	if j == nil {
		return nil, nil
	}
	entries, err := os.ReadDir(j.goneDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var all []runner.Tombstone
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" || e.Name()[0] == '.' {
			continue
		}
		b, err := os.ReadFile(filepath.Join(j.goneDir(), e.Name()))
		if err != nil {
			return nil, err
		}
		var t runner.Tombstone
		if err := json.Unmarshal(b, &t); err != nil {
			return nil, err
		}
		all = append(all, t)
	}
	return all, nil
}

// DropTombstone forgets a tombstone the server took.
func (u *UnixUser) DropTombstone(id agent.InventoryIdentity) error {
	j := u.currentJournal()
	if j == nil {
		return nil
	}
	if err := os.Remove(filepath.Join(j.goneDir(), tombstoneName(id))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(j.goneDir())
}

// Survey compares every sandbox the host ever used with its records again, as at a start: the config's accounts,
// those records name, and those the journal remembers.
func (u *UnixUser) Survey(ctx context.Context) error {
	if u.records == nil {
		return nil
	}
	return u.survey(ctx, true)
}
