// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package driveplace

import (
	"context"
	"sync"
)

// Config is where a share Drive's files live: a Samba share, or a folder on the server.
type Config struct {
	Kind      string // "smb" or "folder"
	SMB       SMBConfig
	Folder    string
	Protected []string // for a folder; nil takes ProtectedPaths
}

// Key names a Drive's storage settings: the storage row's ID and version, which every change bumps.
type Key struct{ ID, Version int64 }

var shared = struct {
	sync.Mutex
	places  map[int64]*keptPlace
	opening map[int64]*opening // one login under way per Drive, which every caller of it waits for
	gone    map[int64]bool     // forgotten storage rows: a login that started before Forget is never kept
}{places: map[int64]*keptPlace{}, opening: map[int64]*opening{}, gone: map[int64]bool{}}

type opening struct {
	version   int64
	done      chan struct{}
	place     Place
	err       error
	cancelled bool // the opener's own request ended, which says nothing about the share
}

var (
	openSMB     = OpenSMB   // tests swap it
	openWaiting = func() {} // lets a test see a caller waiting for another's login
)

type keptPlace struct {
	Place
	version int64
}

// Close keeps the shared place open; it closes once its settings change or Forget drops it.
func (*keptPlace) Close() error { return nil }

// Open opens a place for a Drive. A Samba share is shared by every caller of the same key, so its logins are reused;
// a folder opens afresh each time, so what is mounted there is checked each time. Callers Close what they get.
func Open(ctx context.Context, key Key, cfg Config) (Place, error) {
	if cfg.Kind == "folder" {
		return OpenFolder(cfg.Folder, cfg.protected())
	}
	if key.ID == 0 {
		return openSMB(ctx, cfg.SMB)
	}
	var o *opening
	for o == nil {
		shared.Lock()
		if shared.gone[key.ID] {
			shared.Unlock()
			return nil, errGone()
		}
		if kept := shared.places[key.ID]; kept != nil && kept.version == key.Version {
			shared.Unlock()
			return kept, nil
		}
		other := shared.opening[key.ID]
		if other == nil {
			o = &opening{version: key.Version, done: make(chan struct{})}
			shared.opening[key.ID] = o
		}
		shared.Unlock()
		if other == nil {
			break
		}
		openWaiting()
		select {
		case <-other.done:
			if other.version == key.Version && !other.cancelled {
				return other.place, other.err // a refused login isn't tried again by every waiter
			}
		case <-ctx.Done():
			return nil, newError(ErrUnreachable, "the share took too long to answer")
		}
	}
	p, err := openSMB(ctx, cfg.SMB) // outside the lock: a login can take connectTimeout
	shared.Lock()
	defer shared.Unlock()
	delete(shared.opening, key.ID)
	defer close(o.done)
	switch {
	case err != nil:
	case shared.gone[key.ID]:
		_ = p.Close()
		err = errGone()
	case shared.places[key.ID] != nil && shared.places[key.ID].version > key.Version: // newer settings won meanwhile
		_ = p.Close()
		o.place = shared.places[key.ID]
	default:
		if kept := shared.places[key.ID]; kept != nil {
			_ = kept.Place.Close()
		}
		kept := &keptPlace{Place: p, version: key.Version}
		shared.places[key.ID] = kept
		o.place = kept
	}
	o.err, o.cancelled = err, err != nil && ctx.Err() != nil
	return o.place, err
}

func errGone() error { return newError(ErrNotFound, "the Drive is no longer on this share") }

// Forget closes a Drive's shared place once its storage row is deleted; that row's ID never opens again.
func Forget(id int64) {
	shared.Lock()
	defer shared.Unlock()
	shared.gone[id] = true
	if kept := shared.places[id]; kept != nil {
		_ = kept.Place.Close()
		delete(shared.places, id)
	}
}

func (c Config) protected() []string {
	if c.Protected == nil {
		return ProtectedPaths()
	}
	return c.Protected
}
