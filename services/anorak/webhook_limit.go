// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"strconv"
	"sync"
	"time"
)

const (
	webhookGuessesPerMinute = 10 // calls with an unknown token from one address
	webhookCallsPerMinute   = 30 // calls a trigger's webhook URL takes
)

// minuteLimiter counts per key in fixed one-minute windows, in this process's memory: a restart starts them over.
type minuteLimiter struct {
	mu     sync.Mutex
	limit  int
	start  time.Time
	counts map[string]int
}

var (
	webhookGuesses = &minuteLimiter{limit: webhookGuessesPerMinute}
	webhookCalls   = &minuteLimiter{limit: webhookCallsPerMinute}
	limiterNow     = time.Now // replaced in tests
)

// window starts a new window once the old one is over, and returns how long the current one has left.
func (l *minuteLimiter) window() time.Duration {
	now := limiterNow()
	if now.Sub(l.start) >= time.Minute || l.counts == nil {
		l.start, l.counts = now, map[string]int{}
	}
	return l.start.Add(time.Minute).Sub(now)
}

// take counts one for key in the window it returns, and reports false, with how long until the next window, when it
// is past the limit.
func (l *minuteLimiter) take(key string) (time.Time, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	left := l.window()
	l.counts[key]++
	return l.start, l.counts[key] <= l.limit, left
}

// give returns one take counted for key in window, unless a new window began since.
func (l *minuteLimiter) give(key string, window time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.start.Equal(window) && l.counts[key] > 0 {
		l.counts[key]--
	}
}

// WebhookGuess is a call counted as a guess, until its token turns out to be a trigger's.
type WebhookGuess struct {
	addr   string
	window time.Time
}

// TakeWebhookGuess counts a call from addr as a guess before its token is looked up, so calls at the same time can't
// all get past the limit, and reports false, with how long until the next window, once addr guessed too often.
func TakeWebhookGuess(addr string) (WebhookGuess, bool, time.Duration) {
	window, ok, left := webhookGuesses.take(addr)
	return WebhookGuess{addr: addr, window: window}, ok, left
}

// Right gives the guess back: its token was a trigger's.
func (g WebhookGuess) Right() {
	webhookGuesses.give(g.addr, g.window)
}

// TakeWebhookCall counts a call to a trigger's webhook URL, and reports false, with how long until the next window,
// once the trigger took its calls for this minute.
func TakeWebhookCall(triggerID int64) (bool, time.Duration) {
	_, ok, left := webhookCalls.take(strconv.FormatInt(triggerID, 10))
	return ok, left
}
