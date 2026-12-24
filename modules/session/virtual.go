// Copyright 2019 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package session

import (
	"errors"
	"fmt"
	"hash/maphash"
	"sync"

	"gitea.dev/modules/json"

	"gitea.com/go-chi/session"
	couchbase "gitea.com/go-chi/session/couchbase"
	memcache "gitea.com/go-chi/session/memcache"
	mysql "gitea.com/go-chi/session/mysql"
	postgres "gitea.com/go-chi/session/postgres"
)

// VirtualSessionProvider represents a shadowed session provider implementation.
type VirtualSessionProvider struct {
	locks    [256]sync.RWMutex // by session ID, so saving one session doesn't hold up everyone's
	provider session.Provider
}

var lockSeed = maphash.MakeSeed()

func (o *VirtualSessionProvider) lockOf(sid string) *sync.RWMutex {
	return &o.locks[maphash.String(lockSeed, sid)%uint64(len(o.locks))]
}

// Init initializes the cookie session provider with the given config.
func (o *VirtualSessionProvider) Init(gcLifetime int64, config string) error {
	var opts session.Options
	if err := json.Unmarshal([]byte(config), &opts); err != nil {
		return err
	}
	// Note that these options are unprepared so we can't just use NewManager here.
	// Nor can we access the provider map in session.
	// So we will just have to do this by hand.
	// This is only slightly more wrong than modules/setting/session.go:23
	switch opts.Provider {
	case "memory":
		o.provider = &session.MemProvider{}
	case "file":
		o.provider = &session.FileProvider{}
	case "redis":
		o.provider = &RedisProvider{}
	case "db":
		o.provider = &DBProvider{}
	case "mysql":
		o.provider = &mysql.MysqlProvider{}
	case "postgres":
		o.provider = &postgres.PostgresProvider{}
	case "couchbase":
		o.provider = &couchbase.CouchbaseProvider{}
	case "memcache":
		o.provider = &memcache.MemcacheProvider{}
	default:
		return fmt.Errorf("VirtualSessionProvider: Unknown Provider: %s", opts.Provider)
	}
	return o.provider.Init(gcLifetime, opts.ProviderConfig)
}

// Read returns raw session store by session ID.
func (o *VirtualSessionProvider) Read(sid string) (session.RawStore, error) {
	lock := o.lockOf(sid)
	lock.RLock()
	defer lock.RUnlock()
	if exist, err := o.provider.Exist(sid); err == nil && exist {
		stored, err := o.provider.Read(sid)
		if err != nil {
			return nil, err
		}
		return o.track(sid, stored), nil
	} else if err != nil {
		return nil, fmt.Errorf("check if '%s' exist failed: %w", sid, err)
	}
	return NewVirtualStore(o, sid, nil), nil
}

// track returns the stored session for one request. A memory session is the same one for every request already.
func (o *VirtualSessionProvider) track(sid string, stored session.RawStore) session.RawStore {
	if _, ok := stored.(*session.MemStore); ok {
		return stored
	}
	return NewVirtualStore(o, sid, stored)
}

// Exist returns true if session with given ID exists.
func (o *VirtualSessionProvider) Exist(sid string) (bool, error) {
	return true, nil
}

// Destroy deletes a session by session ID.
func (o *VirtualSessionProvider) Destroy(sid string) error {
	lock := o.lockOf(sid)
	lock.Lock()
	defer lock.Unlock()
	return o.provider.Destroy(sid)
}

// Regenerate regenerates a session store from old session ID to new one.
func (o *VirtualSessionProvider) Regenerate(oldsid, sid string) (session.RawStore, error) {
	lock := o.lockOf(oldsid) // nobody else knows the new one yet
	lock.Lock()
	defer lock.Unlock()
	stored, err := o.provider.Regenerate(oldsid, sid)
	if err != nil {
		return nil, err
	}
	return o.track(sid, stored), nil
}

// Count counts and returns number of sessions.
func (o *VirtualSessionProvider) Count() (int, error) {
	return o.provider.Count()
}

// GC calls GC to clean expired sessions.
func (o *VirtualSessionProvider) GC() {
	o.provider.GC()
}

// latestProvider is the provider the newest session manager made, kept for Exists. Every backing store but
// memory is shared by all of them, and only the web routes keep a memory store.
var latestProvider struct {
	sync.RWMutex
	p *VirtualSessionProvider
}

func init() {
	session.RegisterFn("VirtualSession", func() session.Provider {
		p := &VirtualSessionProvider{}
		latestProvider.Lock()
		latestProvider.p = p
		latestProvider.Unlock()
		return p
	})
}

// Exists reports whether the session store still holds sid. Signing out and expiry remove it.
func Exists(sid string) (bool, error) {
	latestProvider.RLock()
	p := latestProvider.p
	latestProvider.RUnlock()
	if p == nil {
		return false, errors.New("no session manager")
	}
	lock := p.lockOf(sid)
	lock.RLock()
	defer lock.RUnlock()
	if p.provider == nil {
		return false, errors.New("the session provider is not initialized")
	}
	return p.provider.Exist(sid)
}

// VirtualStore is a session as one request reads and changes it. Releasing it saves only what the request changed, into
// the session as it is by then: requests of one session overlap, and one must not undo what another saved meanwhile.
type VirtualStore struct {
	p       *VirtualSessionProvider
	sid     string
	lock    sync.RWMutex
	stored  session.RawStore // as last read, nil while the provider doesn't have it
	flushed bool
	changes map[any]change // not saved yet
}

type change struct {
	val     any
	deleted bool
}

// NewVirtualStore creates and returns a virtual session store, of a session not stored yet when stored is nil.
func NewVirtualStore(p *VirtualSessionProvider, sid string, stored session.RawStore) *VirtualStore {
	return &VirtualStore{p: p, sid: sid, stored: stored, changes: map[any]change{}}
}

// Set sets value to given key in session.
func (s *VirtualStore) Set(key, val any) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.changes[key] = change{val: val}
	return nil
}

// Get gets value by given key in session.
func (s *VirtualStore) Get(key any) any {
	s.lock.RLock()
	defer s.lock.RUnlock()

	if c, ok := s.changes[key]; ok {
		return c.val
	}
	return s.getStored(key)
}

func (s *VirtualStore) getStored(key any) any {
	if s.stored == nil || s.flushed {
		return nil
	}
	return s.stored.Get(key)
}

// Delete delete a key from session.
func (s *VirtualStore) Delete(key any) error {
	s.lock.Lock()
	defer s.lock.Unlock()

	if s.getStored(key) == nil {
		delete(s.changes, key) // nothing to save: every signed-out request deletes keys it doesn't have
	} else {
		s.changes[key] = change{deleted: true}
	}
	return nil
}

// ID returns current session ID.
func (s *VirtualStore) ID() string {
	return s.sid
}

// Release releases resource and save data to provider.
func (s *VirtualStore) Release() error {
	s.lock.Lock()
	defer s.lock.Unlock()
	if len(s.changes) == 0 && !s.flushed {
		return s.touch()
	}

	lock := s.p.lockOf(s.sid)
	lock.Lock()
	defer lock.Unlock()
	exist, err := s.p.provider.Exist(s.sid)
	if err != nil {
		return fmt.Errorf("check if '%s' exist failed: %w", s.sid, err)
	}
	if s.stored == nil && exist {
		return fmt.Errorf("new sid '%s' already exists", s.sid)
	}
	if s.stored != nil && !exist {
		return nil // signed out or moved to a new ID meanwhile, which must not bring it back
	}
	current, err := s.p.provider.Read(s.sid)
	if err != nil {
		return err
	}
	if s.flushed {
		if err := current.Flush(); err != nil {
			return err
		}
	}
	for key, c := range s.changes {
		if c.deleted {
			err = current.Delete(key)
		} else {
			err = current.Set(key, c.val)
		}
		if err != nil {
			return err
		}
	}
	if err := current.Release(); err != nil {
		return err
	}
	s.stored, s.flushed = current, false
	clear(s.changes)
	return nil
}

// touch counts the request as a use of the session, which keeps it from expiring, without saving the data it read.
func (s *VirtualStore) touch() error {
	if s.stored == nil {
		return nil
	}
	if stored, ok := s.stored.(interface{ Touch() error }); ok {
		return stored.Touch()
	}
	// the library's stores can only save: under the read lock what's read again is still current when it's saved
	lock := s.p.lockOf(s.sid)
	lock.RLock()
	defer lock.RUnlock()
	if exist, err := s.p.provider.Exist(s.sid); err != nil || !exist {
		return err
	}
	current, err := s.p.provider.Read(s.sid)
	if err != nil {
		return err
	}
	return current.Release()
}

// Flush deletes all session data.
func (s *VirtualStore) Flush() error {
	s.lock.Lock()
	defer s.lock.Unlock()

	s.flushed = s.stored != nil
	clear(s.changes)
	return nil
}
