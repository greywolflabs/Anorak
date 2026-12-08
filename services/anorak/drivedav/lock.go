// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package drivedav

import (
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"golang.org/x/net/webdav"
)

// maxLockDuration caps every lock, Infinite included; clients refresh theirs (TJ question 2, recommended answer).
var maxLockDuration = time.Hour

// lockStore wraps x/net's in-memory locks: its tokens are a guessable counter tied to nobody, and it compares roots as
// given. Here every root is a canonical key, so case and NFD variants of a file are one lock, and every token is a random
// one bound to the person who took it.
type lockStore struct {
	mu      sync.Mutex
	s       *store
	inner   webdav.LockSystem
	byToken map[string]*lockEntry
	count   map[int64]int
	total   int
}

type lockEntry struct {
	inner  string
	userID int64
	key    string // canonical root
	root   string // the root as the client named it
	expiry time.Time
	temp   bool // x/net's own lock for the length of one request
}

func newLockStore(s *store) *lockStore {
	return &lockStore{s: s, inner: webdav.NewMemLS(), byToken: map[string]*lockEntry{}, count: map[int64]int{}}
}

func (l *lockStore) expireLocked(now time.Time) {
	for token, e := range l.byToken {
		if !e.temp && !now.Before(e.expiry) {
			l.removeLocked(token, e)
		}
	}
}

func (l *lockStore) removeLocked(token string, e *lockEntry) {
	delete(l.byToken, token)
	if !e.temp {
		l.count[e.userID]--
		if l.count[e.userID] <= 0 {
			delete(l.count, e.userID)
		}
		l.total--
	}
}

func (l *lockStore) expire() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.s.now()
	l.expireLocked(now)
	_, _ = l.inner.Confirm(now, "", "") // lets x/net drop its expired locks
}

// lockView is the lock system one request sees, as its person.
type lockView struct {
	l  *lockStore
	fs *FileSystem
}

func (v *lockView) Create(_ time.Time, details webdav.LockDetails) (string, error) {
	l := v.l
	n, err := v.fs.resolve(v.fs.ctx, details.Root)
	if err != nil {
		return "", v.fs.fail(err)
	}
	taken := v.fs.method == "LOCK"
	if n.drive == nil {
		if taken {
			return "", v.fs.fail(errForbidden)
		}
		return "", nil // nothing outside a Drive can be locked, so nothing there needs x/net's request lock either
	}
	if !taken && v.fs.descendantsMatter(details.Root) {
		details.ZeroDepth = false // so a lock anywhere under the path refuses it, which x/net's zero-depth one doesn't
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.s.now()
	l.expireLocked(now)
	userID := v.fs.access.Doer.ID
	if taken {
		switch {
		case l.count[userID] >= maxLocksPerson:
			return "", v.fs.fail(errLockCap)
		case l.total >= maxLocksTotal:
			return "", v.fs.fail(errBusy)
		}
		if details.Duration < 0 || details.Duration > maxLockDuration {
			details.Duration = maxLockDuration
		}
	}
	root := details.Root
	details.Root = n.key
	inner, err := l.inner.Create(now, details)
	if err != nil {
		return "", err
	}
	token := "opaquelocktoken:" + uuid.NewString()
	e := &lockEntry{inner: inner, userID: userID, key: n.key, root: root, temp: !taken}
	if taken {
		e.expiry = now.Add(details.Duration)
		l.count[userID]++
		l.total++
	}
	l.byToken[token] = e
	return token, nil
}

func (v *lockView) Confirm(_ time.Time, name0, name1 string, conditions ...webdav.Condition) (func(), error) {
	l := v.l
	keys := make([]string, 2)
	for i, name := range []string{name0, name1} {
		if name == "" {
			continue
		}
		n, err := v.fs.resolve(v.fs.ctx, name)
		if err != nil {
			return nil, v.fs.fail(err)
		}
		keys[i] = n.key
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.s.now()
	l.expireLocked(now)
	var mine []webdav.Condition
	var tokens []string
	for _, c := range conditions {
		if e := l.byToken[c.Token]; e != nil && !e.temp && e.userID == v.fs.access.Doer.ID && !c.Not {
			mine = append(mine, webdav.Condition{Token: e.inner})
			tokens = append(tokens, c.Token)
		}
	}
	if len(mine) == 0 {
		return nil, webdav.ErrConfirmationFailed
	}
	release, err := l.inner.Confirm(now, keys[0], keys[1], mine...)
	if err != nil {
		return nil, err
	}
	for i, name := range []string{name0, name1} {
		if keys[i] == "" || !v.fs.descendantsMatter(name) {
			continue
		}
		for token, e := range l.byToken {
			if !e.temp && e.key != keys[i] && under(e.key, keys[i]) && !slices.Contains(tokens, token) {
				release()
				return nil, webdav.ErrConfirmationFailed
			}
		}
	}
	return release, nil
}

func (v *lockView) Refresh(_ time.Time, token string, duration time.Duration) (webdav.LockDetails, error) {
	l := v.l
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.s.now()
	l.expireLocked(now)
	e := l.byToken[token]
	if e == nil || e.temp || e.userID != v.fs.access.Doer.ID {
		return webdav.LockDetails{}, webdav.ErrNoSuchLock
	}
	if duration < 0 || duration > maxLockDuration {
		duration = maxLockDuration
	}
	details, err := l.inner.Refresh(now, e.inner, duration)
	if err != nil {
		return details, err
	}
	e.expiry = now.Add(duration)
	details.Root = e.root
	return details, nil
}

func (v *lockView) Unlock(_ time.Time, token string) error {
	if token == "" {
		return nil // the request lock Create didn't take
	}
	l := v.l
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.s.now()
	l.expireLocked(now)
	e := l.byToken[token]
	switch {
	case e == nil:
		return webdav.ErrNoSuchLock
	case e.userID != v.fs.access.Doer.ID:
		return webdav.ErrForbidden
	}
	if err := l.inner.Unlock(now, e.inner); err != nil && err != webdav.ErrNoSuchLock {
		return err
	}
	l.removeLocked(token, e)
	return nil
}
