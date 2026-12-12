// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"fmt"

	"gitea.dev/modules/json"
)

const userKeptGenTTL = 24 * 3600 // far longer than a kept value

// userKept keeps a value per person for ttl seconds. Each person has a generation that a change moves on (forget), so
// a value read before the change is never taken for current: a reader takes the generation before it reads and keeps
// what it read under it. A generation that's gone, evicted or expired, is made anew, never back to one seen before.
type userKept[T any] struct {
	name string // in the cache keys
	ttl  int64
}

type keptValue[T any] struct {
	Gen   string `json:"gen"`
	Value T      `json:"value"`
}

func (k userKept[T]) key(userID int64) string {
	return fmt.Sprintf("anorak-kept-%s:%d", k.name, userID)
}

func (k userKept[T]) genKey(userID int64) string {
	return fmt.Sprintf("anorak-kept-%s-gen:%d", k.name, userID)
}

func (k userKept[T]) gen(c inboxDiffCache, userID int64) string {
	if gen, ok := c.Get(k.genKey(userID)); ok && gen != "" {
		return gen
	}
	gen := newAgentID() // unique, so no generation comes back
	_ = c.Put(k.genKey(userID), gen, userKeptGenTTL)
	return gen
}

func (k userKept[T]) get(c inboxDiffCache, userID int64, gen string) (v T, ok bool) {
	cached, ok := c.Get(k.key(userID))
	if !ok {
		return v, false
	}
	var kept keptValue[T]
	if json.Unmarshal([]byte(cached), &kept) != nil || kept.Gen != gen {
		return v, false
	}
	return kept.Value, true
}

func (k userKept[T]) keep(c inboxDiffCache, userID int64, gen string, v T) {
	if b, err := json.Marshal(keptValue[T]{Gen: gen, Value: v}); err == nil {
		_ = c.Put(k.key(userID), string(b), k.ttl)
	}
}

func (k userKept[T]) forget(c inboxDiffCache, userID int64) {
	_ = c.Put(k.genKey(userID), newAgentID(), userKeptGenTTL)
	_ = c.Delete(k.key(userID))
}
