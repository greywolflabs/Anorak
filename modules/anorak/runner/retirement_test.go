// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// retiringSandbox is a sandbox's records and tombstones in memory, as a retiring host's journal keeps them.
type retiringSandbox struct {
	Sandbox
	mu         sync.Mutex
	inventory  []InventoryEntry
	tombstones []Tombstone
	journaled  string
	surveys    int
	found      []InventoryEntry // what the next survey finds
	cleanups   []bool           // for each cleanup, whether the journal was attached by then
}

func (s *retiringSandbox) Cleanup(_ context.Context, rm agent.WorkspaceRemoval) (string, error) {
	s.mu.Lock()
	s.cleanups = append(s.cleanups, s.journaled != "")
	i := slices.IndexFunc(s.inventory, func(e InventoryEntry) bool { return e.WorkspaceReport == rm.WorkspaceReport })
	s.mu.Unlock()
	if i >= 0 {
		s.gone(s.inventory[i], agent.BasisConfirmedAbsent)
	}
	return "", nil
}

func (s *retiringSandbox) People() ([]agent.HostUser, error)            { return nil, nil }
func (s *retiringSandbox) Workspaces() ([]agent.WorkspaceReport, error) { return nil, nil }
func (s *retiringSandbox) Reconcile(context.Context) ([]SavedWork, error) {
	return nil, nil
}

func (s *retiringSandbox) Inventory() ([]InventoryEntry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.inventory), nil
}

func (s *retiringSandbox) JournalRetirement(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.journaled = dir
	return nil
}

func (s *retiringSandbox) Tombstones() ([]Tombstone, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.tombstones), nil
}

func (s *retiringSandbox) DropTombstone(id agent.InventoryIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tombstones = slices.DeleteFunc(s.tombstones, func(t Tombstone) bool { return t.Entry.Identity() == id })
	return nil
}

func (s *retiringSandbox) Survey(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.surveys++
	s.inventory = append(s.inventory, s.found...)
	s.found = nil
	return nil
}

// gone moves a record from what the host holds to its tombstones, as a removal does.
func (s *retiringSandbox) gone(e InventoryEntry, basis agent.RemovalBasis) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inventory = slices.DeleteFunc(s.inventory, func(x InventoryEntry) bool { return x.Identity() == e.Identity() })
	s.tombstones = append(s.tombstones, Tombstone{Entry: e, Basis: basis})
}

// retirementServer keeps a retirement as the server does: pages in order, a removal only for a registered record, and
// the host deleted once the inventory is complete and resolved.
type retirementServer struct {
	mu         sync.Mutex
	pages      []agent.RetirementPage
	registered map[agent.InventoryIdentity]bool
	resolved   map[agent.InventoryIdentity]bool
	complete   bool
	failNext   bool // the next page call fails, as a lost answer
	removals   int  // removal calls received
	quiet      bool // heartbeats answer no retirement yet
	remove     []agent.WorkspaceRemoval
}

func newRetirementServer(t *testing.T, id string) (*retirementServer, string) {
	srv := &retirementServer{registered: map[agent.InventoryIdentity]bool{}, resolved: map[agent.InventoryIdentity]bool{}}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.handle(w, r, id) }))
	t.Cleanup(hs.Close)
	return srv, hs.URL
}

func (s *retirementServer) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func (s *retirementServer) handle(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	finalized := func() bool { return s.complete && len(s.resolved) == len(s.registered) }
	switch strings.TrimPrefix(r.URL.Path, agent.RunnerAPIPrefix) {
	case "/heartbeat":
		cfg := agent.RunnerConfig{ID: 1, Protocol: 3, Retirement: id, Remove: s.remove}
		if s.quiet {
			cfg.Retirement = ""
		}
		_ = json.NewEncoder(w).Encode(cfg)
	case "/retirement":
		var p agent.RetirementPage
		_ = json.NewDecoder(r.Body).Decode(&p)
		if s.failNext {
			s.failNext = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if p.Page < len(s.pages) {
			if b1, _ := json.Marshal(p); string(b1) != func() string { b2, _ := json.Marshal(s.pages[p.Page]); return string(b2) }() {
				w.WriteHeader(http.StatusConflict)
				return
			}
		} else {
			if p.Page != len(s.pages) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			s.pages = append(s.pages, p)
			for _, e := range p.Records {
				s.registered[e.Identity()] = true
			}
			s.complete = s.complete || p.Complete
		}
		_ = json.NewEncoder(w).Encode(agent.RetirementProgress{Retirement: id, NextPage: len(s.pages), Complete: s.complete, Finalized: finalized()})
	case "/retirement/removed":
		s.removals++
		var b agent.RetirementRemovals
		_ = json.NewDecoder(r.Body).Decode(&b)
		for _, rm := range b.Removals {
			if !s.registered[rm.Subject] {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
		for _, rm := range b.Removals {
			s.resolved[rm.Subject] = true
		}
		_ = json.NewEncoder(w).Encode(agent.RetirementProgress{Retirement: id, Complete: s.complete, Finalized: finalized()})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// TestRunnerRetirementInventory registers every record a retiring host holds or held on frozen pages sent in order,
// says each went only once registered, and sends the last page only once nothing is left and a last survey finds
// nothing either; then the runner stops, the host deleted.
func TestRunnerRetirementInventory(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcfa"
	sb := &retiringSandbox{}
	ws := func(gen int64) InventoryEntry {
		return InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceProjectFolder, Gen: gen}, State: "ready"}
	}
	a, b, c, d := ws(1), ws(2), ws(3), ws(4)
	sb.inventory = []InventoryEntry{a, b}
	srv := &retirementServer{registered: map[agent.InventoryIdentity]bool{}, resolved: map[agent.InventoryIdentity]bool{}}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.handle(w, r, id) }))
	t.Cleanup(hs.Close)
	dir := filepath.Join(t.TempDir(), "spool")
	r := New(&Config{URL: hs.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: dir}, nil, io.Discard).WithSandbox(sb)
	assert.Contains(t, r.capabilities().Extensions, agent.ExtensionRetirementInventory)

	srv.failNext = true
	require.Error(t, r.heartbeat(t.Context()), "the first page's answer is lost")
	assert.Equal(t, filepath.Join(dir, "retirements", id, "journal"), sb.journaled)
	frozen, err := os.ReadFile(filepath.Join(dir, "retirements", id, "pages", "0.json"))
	require.NoError(t, err)
	sb.mu.Lock()
	sb.inventory = append(sb.inventory, ws(9)) // what appears after a page is frozen goes on the next one
	sb.mu.Unlock()
	require.NoError(t, r.heartbeat(t.Context()))
	again, err := os.ReadFile(filepath.Join(dir, "retirements", id, "pages", "0.json"))
	require.NoError(t, err)
	assert.Equal(t, string(frozen), string(again), "a page is sent again exactly as frozen")
	require.Len(t, srv.pages, 2)
	assert.Len(t, srv.pages[0].Records, 2)

	// records that went, one never registered before it went: registered first, then said gone
	sb.gone(a, agent.BasisSaved)
	sb.mu.Lock()
	sb.tombstones = append(sb.tombstones, Tombstone{Entry: c, Basis: agent.BasisConfirmedAbsent})
	sb.mu.Unlock()
	require.NoError(t, r.heartbeat(t.Context()))
	assert.True(t, srv.resolved[a.Identity()])
	assert.True(t, srv.resolved[c.Identity()], "registered on a page before it was said gone")
	tombstones, _ := sb.Tombstones()
	assert.Empty(t, tombstones, "taken, so forgotten")
	assert.False(t, srv.complete, "records are left")

	// nothing left but what the last survey finds: no last page yet
	sb.gone(b, agent.BasisRepoDeleted)
	sb.gone(ws(9), agent.BasisRepoDeleted)
	sb.mu.Lock()
	sb.found = []InventoryEntry{d}
	sb.mu.Unlock()
	require.NoError(t, r.heartbeat(t.Context()))
	assert.Equal(t, 1, sb.surveys)
	assert.False(t, srv.complete, "the survey found a record")
	sb.gone(d, agent.BasisConfirmedAbsent)
	require.NoError(t, r.heartbeat(t.Context()))
	assert.True(t, srv.complete)
	select {
	case <-r.retired:
	default:
		t.Fatal("the runner doesn't stop once the host is deleted")
	}
	assert.True(t, r.retirement.state.Finalized)

	var calls atomic.Int32
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(gone.Close)
	restarted := New(&Config{URL: gone.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: dir}, nil, io.Discard).WithSandbox(sb)
	require.NoError(t, restarted.Run(t.Context()), "a start once deleted has nothing left to do")
	assert.Zero(t, calls.Load(), "nor anything to send")
}

// TestRunnerRetirementBeforeRemovals attaches the journal before the answer that first names the retirement removes
// anything, so what that answer removes is accounted for too.
func TestRunnerRetirementBeforeRemovals(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcfc"
	done := InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceBuild, Task: 5, Gen: 1}, State: "ready"}
	sb := &retiringSandbox{inventory: []InventoryEntry{done}}
	srv, url := newRetirementServer(t, id)
	srv.set(func() { srv.quiet = true })
	r := New(&Config{URL: url, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil, io.Discard).WithSandbox(sb)
	require.NoError(t, r.heartbeat(t.Context()), "protocol 3, not retiring yet")
	srv.set(func() {
		srv.quiet = false
		srv.remove = []agent.WorkspaceRemoval{{WorkspaceReport: done.WorkspaceReport, Reason: agent.RemovalTaskDone}}
	})
	require.NoError(t, r.heartbeat(t.Context()))
	assert.Equal(t, []bool{true}, sb.cleanups, "removed with the journal attached")
	srv.set(func() { assert.True(t, srv.resolved[done.Identity()], "so registered and said gone") })
}

// TestRunnerRetirementFreezeKept never sends a page whose freeze wasn't kept, so a start freezes it again from what the
// host holds then, and the server takes it.
func TestRunnerRetirementFreezeKept(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes into a read-only directory")
	}
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcfd"
	ws := func(gen int64) InventoryEntry {
		return InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", OSUID: 1002, Repo: 7, Kind: agent.WorkspaceProjectFolder, Gen: gen}, State: "ready"}
	}
	a, b := ws(1), ws(2)
	sb := &retiringSandbox{inventory: []InventoryEntry{a}}
	srv, url := newRetirementServer(t, id)
	cfg := &Config{URL: url, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}
	r := New(cfg, nil, io.Discard).WithSandbox(sb)
	require.NoError(t, r.heartbeat(t.Context()))

	sb.mu.Lock()
	sb.inventory = append(sb.inventory, b)
	sb.mu.Unlock()
	dir := filepath.Join(cfg.SpoolDir, "retirements", id)
	require.NoError(t, os.Chmod(dir, 0o500)) // its state can't be kept
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	require.Error(t, r.heartbeat(t.Context()))
	require.Error(t, r.heartbeat(t.Context()))
	srv.set(func() { assert.Len(t, srv.pages, 1, "the page whose freeze wasn't kept is never sent") })

	require.NoError(t, os.Chmod(dir, 0o700))
	b.Blocker = &agent.Blocker{Code: agent.BlockerSpoolFull} // changed before the start
	sb.mu.Lock()
	sb.inventory = []InventoryEntry{a, b}
	sb.mu.Unlock()
	require.NoError(t, New(cfg, nil, io.Discard).WithSandbox(sb).heartbeat(t.Context()))
	srv.set(func() {
		require.Len(t, srv.pages, 2)
		assert.Equal(t, []InventoryEntry{b}, srv.pages[1].Records, "frozen again from what it holds now, and taken")
	})
}

// TestRunnerRetirementUnregistrable never says gone, or completes the inventory around, a record the server wouldn't
// register: the host stays retiring with it.
func TestRunnerRetirementUnregistrable(t *testing.T) {
	const id = "01a1eb52-d2a5-71c2-82d5-86848515dcfb"
	bad := InventoryEntry{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "", Repo: 7, Kind: agent.WorkspaceProjectFolder, Gen: 1}, State: "ready"}
	sb := &retiringSandbox{tombstones: []Tombstone{{Entry: bad, Basis: agent.BasisConfirmedAbsent}}}
	srv := &retirementServer{registered: map[agent.InventoryIdentity]bool{}, resolved: map[agent.InventoryIdentity]bool{}}
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.handle(w, r, id) }))
	t.Cleanup(hs.Close)
	r := New(&Config{URL: hs.URL, UUID: "u", Token: "t", MaxParallel: 1, SpoolDir: filepath.Join(t.TempDir(), "spool")}, nil, io.Discard).WithSandbox(sb)
	require.NoError(t, r.heartbeat(t.Context()))
	require.NoError(t, r.heartbeat(t.Context()))
	assert.Zero(t, srv.removals, "never said gone unregistered")
	assert.False(t, srv.complete, "nor left out of a complete inventory")
	tombstones, _ := sb.Tombstones()
	assert.Len(t, tombstones, 1)
}
