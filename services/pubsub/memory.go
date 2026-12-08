// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package pubsub

import (
	"context"
	"sync"

	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
)

// MemoryBroker fans out within a single process. Suitable for single-instance
// deployments; multi-process deployments need a backend that crosses processes.
type MemoryBroker struct {
	mu   sync.RWMutex
	subs map[string][]*memorySub
}

// memorySub pairs a delivery channel with the once that guards its close, so
// either cancel() or an overflowing Publish can close it.
type memorySub struct {
	ch     chan []byte
	strict bool
	once   sync.Once
}

func (s *memorySub) close() { s.once.Do(func() { close(s.ch) }) }

var _ Broker = (*MemoryBroker)(nil)

func NewMemoryBroker() *MemoryBroker {
	return &MemoryBroker{
		subs: make(map[string][]*memorySub),
	}
}

func (b *MemoryBroker) Subscribe(topic string) (<-chan []byte, func()) {
	return b.subscribe(topic, false)
}

func (b *MemoryBroker) SubscribeStrict(ctx context.Context, topic string) (<-chan []byte, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	ch, cancel := b.subscribe(topic, true)
	return ch, cancel, nil
}

func (b *MemoryBroker) subscribe(topic string, strict bool) (<-chan []byte, func()) {
	sub := &memorySub{ch: make(chan []byte, subChanBuffer), strict: strict}

	b.mu.Lock()
	b.subs[topic] = append(b.subs[topic], sub)
	b.mu.Unlock()

	return sub.ch, func() { b.remove(topic, sub) }
}

// remove is idempotent, and closes the channel under the write lock so no
// Publish can be sending to it.
func (b *MemoryBroker) remove(topic string, sub *memorySub) {
	b.mu.Lock()
	defer b.mu.Unlock()
	subs := util.SliceRemoveAll(b.subs[topic], sub)
	if len(subs) == 0 {
		delete(b.subs, topic)
	} else {
		b.subs[topic] = subs
	}
	sub.close()
}

func (b *MemoryBroker) HasTopicSubscribers(topic string) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return len(b.subs[topic]) > 0
}

// Non-blocking: slow subscribers drop, slow strict ones are closed. RLock held
// across fan-out to block cancel() from closing a channel between slice read
// and send.
func (b *MemoryBroker) Publish(topic string, msg []byte) {
	var overflowed []*memorySub
	b.mu.RLock()
	for _, sub := range b.subs[topic] {
		select {
		case sub.ch <- msg:
		default:
			if sub.strict {
				overflowed = append(overflowed, sub)
			} else {
				log.Trace("pubsub: dropping message on topic %q — subscriber channel full", topic)
			}
		}
	}
	b.mu.RUnlock()
	for _, sub := range overflowed {
		b.remove(topic, sub)
	}
}
