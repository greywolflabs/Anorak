// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// retirementState is a retiring host's account of what it held, kept in its spool: the pages it froze and how many
// the server took, the records they register, whether the last page is frozen, and whether the server deleted the host.
type retirementState struct {
	NextPage   int      `json:"next_page"`
	SentPages  int      `json:"sent_pages"`
	Registered []string `json:"registered"`
	Complete   bool     `json:"complete"`
	Finalized  bool     `json:"finalized"`
}

// retirement drives a retiring host's inventory: every record it holds or held is registered on a page frozen before it
// is sent, each tombstone goes once its record is registered, and the empty last page only once a last survey finds
// nothing left. Its files live in the spool, under the retirement's ID.
type retirement struct {
	id         string
	dir        string
	sandbox    RetirementSandbox
	state      retirementState
	registered map[string]bool
}

func (r *Runner) openRetirement(id string) error {
	rs, ok := r.sandbox.(RetirementSandbox)
	if !ok || r.retirement != nil {
		return nil
	}
	ret := &retirement{id: id, dir: filepath.Join(r.spool.dir, "retirements", id), sandbox: rs, registered: map[string]bool{}}
	b, err := os.ReadFile(filepath.Join(ret.dir, "state.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &ret.state); err != nil {
			return fmt.Errorf("the retirement's state: %w", err)
		}
	}
	for _, k := range ret.state.Registered {
		ret.registered[k] = true
	}
	journal := filepath.Join(ret.dir, "journal")
	if err := MkdirAllSynced(journal); err != nil {
		return err
	}
	// also folders an interrupted start made but never linked durably
	if err := syncUp(journal, r.spool.dir); err != nil {
		return err
	}
	if err := rs.JournalRetirement(journal); err != nil {
		return err
	}
	r.retirement = ret
	return nil
}

func (ret *retirement) save() error { return ret.saveState(ret.state) }

func (ret *retirement) saveState(s retirementState) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return writeFileSynced(ret.dir, "state.json", b)
}

func (ret *retirement) pagePath(n int) string {
	return filepath.Join(ret.dir, "pages", strconv.Itoa(n)+".json")
}

// freeze writes a page before it is ever sent, so a retry sends exactly it, and registers its records. It counts only
// once the state naming it is kept: until then the page is never sent, and the next freeze writes it again.
func (ret *retirement) freeze(records []InventoryEntry, complete bool) error {
	page := agent.RetirementPage{Retirement: ret.id, Page: ret.state.NextPage, Records: records, Complete: complete}
	b, err := json.Marshal(page)
	if err != nil {
		return err
	}
	if err := writeFileSynced(filepath.Dir(ret.pagePath(page.Page)), filepath.Base(ret.pagePath(page.Page)), b); err != nil {
		return err
	}
	next := ret.state
	next.Registered = slices.Clone(next.Registered)
	for _, e := range records {
		next.Registered = append(next.Registered, e.Identity().Key())
	}
	next.NextPage++
	next.Complete = complete
	if err := ret.saveState(next); err != nil {
		return err
	}
	ret.state = next
	for _, k := range next.Registered[len(next.Registered)-len(records):] {
		ret.registered[k] = true
	}
	return nil
}

// retirementEntry is an entry as a page registers it: a long blocker detail cut on a character boundary.
func retirementEntry(e InventoryEntry) InventoryEntry {
	if b := e.Blocker; b != nil && len(b.Detail) > agent.MaxBlockerDetail {
		e.Blocker = &agent.Blocker{Code: b.Code, Detail: strings.ToValidUTF8(b.Detail[:agent.MaxBlockerDetail], ""), Since: b.Since}
	}
	return e
}

// advanceRetirement takes the next steps of the host's retirement, after a heartbeat: it registers what is new, sends
// the frozen pages in order, says which records went, and once nothing is left and a last survey finds nothing either,
// sends the last page. It answers whether the server deleted the host.
func (r *Runner) advanceRetirement(ctx context.Context) (bool, error) {
	ret := r.retirement
	if ret == nil {
		return false, nil
	}
	if ret.state.Finalized {
		return true, nil
	}
	inventory, err := r.sandbox.Inventory()
	if err != nil {
		return false, err
	}
	tombstones, err := ret.sandbox.Tombstones()
	if err != nil {
		return false, err
	}
	if err := ret.register(r, inventory, tombstones); err != nil {
		return false, err
	}
	if done, err := ret.send(ctx, r); err != nil || done {
		return done, err
	}
	left := 0
	for _, t := range tombstones {
		id := t.Entry.Identity()
		if !ret.registered[id.Key()] {
			left++
			continue
		}
		progress, err := r.client.RetirementRemoved(ctx, &agent.RetirementRemovals{Retirement: ret.id, Removals: []agent.RetirementRemoval{
			{Subject: id, Basis: t.Basis, Disposition: t.Disposition, ProgramsGone: true, RelaysGone: true},
		}})
		if err != nil {
			left++
			r.log.Warn("say a record of the retiring host went", "person", id.Person, "repo", id.Repo, "kind", id.Kind, "gen", id.Gen,
				"quarantine", id.Quarantine, "basis", t.Basis, "err", err)
			continue
		}
		if err := ret.sandbox.DropTombstone(id); err != nil {
			return false, err
		}
		if progress.Finalized {
			return true, ret.finalized(r)
		}
	}
	if ret.state.Complete || left > 0 || len(inventory) > 0 {
		return false, nil
	}
	r.mu.Lock()
	running := len(r.attempts)
	r.mu.Unlock()
	if running > 0 {
		return false, nil
	}
	// a last look at every sandbox the host ever used, which may still find a mirror no record names
	if err := ret.sandbox.Survey(ctx); err != nil {
		return false, err
	}
	if inventory, err = r.sandbox.Inventory(); err != nil || len(inventory) > 0 {
		return false, err
	}
	if tombstones, err = ret.sandbox.Tombstones(); err != nil || len(tombstones) > 0 {
		return false, err
	}
	if err := ret.freeze(nil, true); err != nil {
		return false, err
	}
	return ret.send(ctx, r)
}

// register freezes pages for the records not registered yet: those the host holds and those that went since.
func (ret *retirement) register(r *Runner, inventory []InventoryEntry, tombstones []Tombstone) error {
	if ret.state.Complete {
		return nil
	}
	seen := map[string]bool{}
	var fresh []InventoryEntry
	for _, e := range append(inventory, func() []InventoryEntry {
		gone := make([]InventoryEntry, 0, len(tombstones))
		for _, t := range tombstones {
			gone = append(gone, t.Entry)
		}
		return gone
	}()...) {
		e = retirementEntry(e)
		k := e.Identity().Key()
		if ret.registered[k] || seen[k] {
			continue
		}
		seen[k] = true
		if err := agent.ValidateInventory([]InventoryEntry{e}); err != nil {
			// never left out of a complete inventory: the host stays retiring while it is there
			r.log.Error("a record the retirement can't register", "person", e.Person, "repo", e.Repo, "kind", e.Kind, "gen", e.Gen, "err", err)
			continue
		}
		fresh = append(fresh, e)
	}
	for len(fresh) > 0 {
		n, size := 0, 0
		for n < len(fresh) && n < agent.MaxWorkspaces {
			s := agent.InventorySize(fresh[n : n+1])
			if size+s > agent.MaxInventoryBytes {
				break
			}
			size += s
			n++
		}
		if err := ret.freeze(fresh[:n], false); err != nil {
			return err
		}
		fresh = fresh[n:]
	}
	return nil
}

// send sends the frozen pages the server hasn't taken, in order, and answers whether the server deleted the host.
func (ret *retirement) send(ctx context.Context, r *Runner) (bool, error) {
	for ret.state.SentPages < ret.state.NextPage {
		b, err := os.ReadFile(ret.pagePath(ret.state.SentPages))
		if err != nil {
			return false, err
		}
		var page agent.RetirementPage
		if err := json.Unmarshal(b, &page); err != nil {
			return false, err
		}
		progress, err := r.client.RetirementPage(ctx, &page)
		if err != nil {
			return false, err
		}
		ret.state.SentPages++
		if progress.Finalized {
			return true, ret.finalized(r)
		}
		if err := ret.save(); err != nil {
			return false, err
		}
	}
	return false, nil
}

func (ret *retirement) finalized(r *Runner) error {
	ret.state.Finalized = true
	r.log.Info("the server deleted this retired host: everything it held is saved or removed", "retirement", ret.id)
	return ret.save()
}

// syncUp syncs each directory from dir's parent up to root, so dir and every folder between stay linked after a power
// loss.
func syncUp(dir, root string) error {
	root = filepath.Clean(root)
	for d := filepath.Dir(filepath.Clean(dir)); ; d = filepath.Dir(d) {
		f, err := os.Open(d)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil || d == root || filepath.Dir(d) == d {
			return err
		}
	}
}

// writeFileSynced writes name in dir through a temporary file, synced with dir, making dir and its parents private.
func writeFileSynced(dir, name string, b []byte) error {
	if err := MkdirAllSynced(dir); err != nil {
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
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// KeepRetirement keeps the server's word that the host is retiring in its spool, as a heartbeat does, so no run polls
// again.
func KeepRetirement(spoolDir, id string) error {
	return (&spool{dir: spoolDir}).saveRetirement(id)
}

// RetirementFinalized reports whether the spool says the server deleted this retired host.
func RetirementFinalized(spoolDir string) (bool, error) {
	id, err := (&spool{dir: spoolDir}).retirement()
	if err != nil || id == "" {
		return false, err
	}
	b, err := os.ReadFile(filepath.Join(spoolDir, "retirements", id, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var state retirementState
	if err := json.Unmarshal(b, &state); err != nil {
		return false, fmt.Errorf("the retirement's state: %w", err)
	}
	return state.Finalized, nil
}
