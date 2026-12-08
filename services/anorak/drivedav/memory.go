// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"context"
	"encoding/xml"
	"maps"
	"strings"
	"sync"
	"time"

	"gitea.dev/modules/graceful"

	"golang.org/x/net/webdav"
)

// Caps of what the mount keeps in memory (docs/anorak/design.md, "WebDAV mount"). Per-person caps evict that person's
// oldest entry, global ones refuse.
var (
	memoryIdle         = time.Hour
	maxPersons         = 10000
	personEvictIdle    = 5 * time.Minute
	maxJunkFiles       = 256
	maxJunkFileSize    = 1024 * 1024
	maxJunkPerson      = 8 * 1024 * 1024
	maxJunkTotal       = 256 * 1024 * 1024
	maxFoldersPerson   = 1024
	maxFoldersTotal    = 100000
	maxPropsPerson     = 4096
	maxPropBytesPerson = 1024 * 1024
	maxPropBytesTotal  = 64 * 1024 * 1024
	maxPlaceholders    = 256
	maxUploadsPerson   = 8
	maxUploadsTotal    = 64
	maxLocksPerson     = 256
	maxLocksTotal      = 100000
)

// store is what the mount keeps per process: each person's client junk, empty folders, dead props and placeholder
// records, the upload counters and the locks. Several Anorak processes don't share it.
type store struct {
	mu        sync.Mutex
	now       func() time.Time
	persons   map[int64]*person
	junkBytes int
	folders   int
	propBytes int
	uploads   int
	seq       uint64
	locks     *lockStore
	testHook  func() // runs in a COPY or MOVE between its snapshots and its writes
}

type person struct {
	seen         time.Time
	junk         map[string]*junkFile // by canonical key
	folders      map[string]*memEntry
	props        map[string]*propSet
	placeholders map[int64]*placeholder // by doc ID
	junkBytes    int
	propCount    int
	propBytes    int
	uploads      int
}

type memEntry struct {
	name string // the last segment as the client wrote it
	mod  time.Time
	seq  uint64
}

type junkFile struct {
	memEntry
	data []byte
}

type propSet struct {
	props map[xml.Name]webdav.Property
	bytes int
	seq   uint64
}

type placeholder struct {
	revisionID int64
	seq        uint64
}

func newStore(now func() time.Time) *store {
	s := &store{now: now, persons: map[int64]*person{}}
	s.locks = newLockStore(s)
	return s
}

var (
	defaultStore     = newStore(time.Now)
	defaultSweepOnce sync.Once
)

func sharedStore() *store {
	defaultSweepOnce.Do(func() {
		go defaultStore.sweepLoop(graceful.GetManager().ShutdownContext())
	})
	return defaultStore
}

func (s *store) sweepLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweep()
		}
	}
}

// sweep drops persons idle past memoryIdle and expired locks.
func (s *store) sweep() {
	s.mu.Lock()
	now := s.now()
	for id, p := range s.persons {
		if now.Sub(p.seen) > memoryIdle && p.uploads == 0 {
			s.dropPerson(id, p)
		}
	}
	s.mu.Unlock()
	s.locks.expire()
}

func (s *store) dropPerson(id int64, p *person) {
	s.junkBytes -= p.junkBytes
	s.folders -= len(p.folders)
	s.propBytes -= p.propBytes
	delete(s.persons, id)
}

func (s *store) next() uint64 {
	s.seq++
	return s.seq
}

// with runs f on the person's memory under the store's lock, making room for a new person when needed.
func (s *store) with(userID int64, f func(p *person) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	p := s.persons[userID]
	if p != nil && now.Sub(p.seen) > memoryIdle && p.uploads == 0 {
		s.dropPerson(userID, p)
		p = nil
	}
	if p == nil {
		if len(s.persons) >= maxPersons {
			var idlest int64
			var idle *person
			for id, q := range s.persons {
				if q.uploads == 0 && (idle == nil || q.seen.Before(idle.seen)) {
					idlest, idle = id, q
				}
			}
			if idle == nil || now.Sub(idle.seen) < personEvictIdle {
				return errBusy
			}
			s.dropPerson(idlest, idle)
		}
		p = &person{junk: map[string]*junkFile{}, folders: map[string]*memEntry{}, props: map[string]*propSet{}, placeholders: map[int64]*placeholder{}}
		s.persons[userID] = p
	}
	p.seen = now
	return f(p)
}

func under(key, root string) bool {
	return key == root || strings.HasPrefix(key, root+"/")
}

func parentKey(key string) string {
	i := strings.LastIndexByte(key, '/')
	if i <= 0 {
		return "/"
	}
	return key[:i]
}

func oldest[V any](m map[string]V, seq func(V) uint64) string {
	var key string
	var low uint64
	for k, v := range m {
		if n := seq(v); key == "" || n < low {
			key, low = k, n
		}
	}
	return key
}

func (s *store) putJunk(p *person, key, name string, data []byte) error {
	if len(data) > maxJunkFileSize {
		return errMemoryFull
	}
	if old := p.junk[key]; s.junkBytes+len(data)-junkSize(old) > maxJunkTotal {
		return errMemoryFull
	}
	s.removeJunk(p, key)
	for len(p.junk) >= maxJunkFiles || p.junkBytes+len(data) > maxJunkPerson {
		s.removeJunk(p, oldest(p.junk, func(j *junkFile) uint64 { return j.seq }))
	}
	p.junk[key] = &junkFile{memEntry: memEntry{name: name, mod: s.now(), seq: s.next()}, data: data}
	p.junkBytes += len(data)
	s.junkBytes += len(data)
	return nil
}

func junkSize(j *junkFile) int {
	if j == nil {
		return 0
	}
	return len(j.data)
}

func (s *store) removeJunk(p *person, key string) {
	if j := p.junk[key]; j != nil {
		p.junkBytes -= len(j.data)
		s.junkBytes -= len(j.data)
		delete(p.junk, key)
	}
}

func (s *store) addFolder(p *person, key, name string) error {
	if p.folders[key] != nil {
		return nil
	}
	if s.folders >= maxFoldersTotal {
		return errMemoryFull
	}
	for len(p.folders) >= maxFoldersPerson {
		delete(p.folders, oldest(p.folders, func(e *memEntry) uint64 { return e.seq }))
		s.folders--
	}
	p.folders[key] = &memEntry{name: name, mod: s.now(), seq: s.next()}
	s.folders++
	return nil
}

// dropFoldersAbove drops the person's empty folders at key and above it, once a stored file lands under them.
func (s *store) dropFoldersAbove(p *person, key string) {
	for k := key; k != "/"; k = parentKey(k) {
		if p.folders[k] != nil {
			delete(p.folders, k)
			s.folders--
		}
	}
}

func (s *store) setProps(p *person, key string, props map[xml.Name]webdav.Property) error {
	size := 0
	for name, prop := range props {
		size += len(name.Space) + len(name.Local) + len(prop.InnerXML)
	}
	oldBytes := 0
	if old := p.props[key]; old != nil {
		oldBytes = old.bytes
	}
	if size > maxPropBytesPerson || s.propBytes-oldBytes+size > maxPropBytesTotal {
		return errMemoryFull // refused before the old set goes, so it stays
	}
	s.removeProps(p, key)
	if len(props) == 0 {
		return nil
	}
	for p.propCount+len(props) > maxPropsPerson || p.propBytes+size > maxPropBytesPerson {
		s.removeProps(p, oldest(p.props, func(ps *propSet) uint64 { return ps.seq }))
	}
	p.props[key] = &propSet{props: props, bytes: size, seq: s.next()}
	p.propCount += len(props)
	p.propBytes += size
	s.propBytes += size
	return nil
}

func (s *store) removeProps(p *person, key string) {
	if ps := p.props[key]; ps != nil {
		p.propCount -= len(ps.props)
		p.propBytes -= ps.bytes
		s.propBytes -= ps.bytes
		delete(p.props, key)
	}
}

// removeUnder forgets the person's junk, empty folders and props at key and under it.
func (s *store) removeUnder(p *person, key string) {
	for k := range p.junk {
		if under(k, key) {
			s.removeJunk(p, k)
		}
	}
	for k := range p.folders {
		if under(k, key) {
			delete(p.folders, k)
			s.folders--
		}
	}
	for k := range p.props {
		if under(k, key) {
			s.removeProps(p, k)
		}
	}
}

// copyUnder copies the person's junk, empty folders and props at from and under it to the same places under to, the
// entry at from itself taking name; with move it then forgets them at from. Junk and folders only go along with
// withFiles, as a move of stored files carries their props alone.
func (s *store) copyUnder(p *person, from, to, name string, withFiles, move bool) error {
	target := func(k string) string { return to + k[len(from):] }
	rename := func(k string, e memEntry) memEntry {
		if k == from {
			e.name = name
		}
		e.seq = s.next()
		return e
	}
	if withFiles {
		for k, j := range maps.Clone(p.junk) {
			if under(k, from) {
				if err := s.putJunk(p, target(k), rename(k, j.memEntry).name, j.data); err != nil {
					return err
				}
			}
		}
		for k, e := range maps.Clone(p.folders) {
			if under(k, from) {
				if err := s.addFolder(p, target(k), rename(k, *e).name); err != nil {
					return err
				}
			}
		}
	}
	for k, ps := range maps.Clone(p.props) {
		if under(k, from) {
			if err := s.setProps(p, target(k), maps.Clone(ps.props)); err != nil {
				return err
			}
		}
	}
	if move {
		for k := range p.junk {
			if under(k, from) && !under(k, to) {
				s.removeJunk(p, k)
			}
		}
		for k := range p.folders {
			if under(k, from) && !under(k, to) {
				delete(p.folders, k)
				s.folders--
			}
		}
		for k := range p.props {
			if under(k, from) && !under(k, to) {
				s.removeProps(p, k)
			}
		}
	}
	return nil
}

func (s *store) notePlaceholder(p *person, docID, revisionID int64) {
	for len(p.placeholders) >= maxPlaceholders {
		var id int64
		var low uint64
		for k, v := range p.placeholders {
			if id == 0 || v.seq < low {
				id, low = k, v.seq
			}
		}
		delete(p.placeholders, id)
	}
	p.placeholders[docID] = &placeholder{revisionID: revisionID, seq: s.next()}
}

// acquireUpload takes one of the person's upload slots and one of the process's; release frees both, once.
func (s *store) acquireUpload(userID int64) (release func(), err error) {
	err = s.with(userID, func(p *person) error {
		if p.uploads >= maxUploadsPerson || s.uploads >= maxUploadsTotal {
			return errUploadsBusy
		}
		p.uploads++
		s.uploads++
		return nil
	})
	if err != nil {
		return nil, err
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.uploads--
			if p := s.persons[userID]; p != nil {
				p.uploads--
			}
		})
	}, nil
}
