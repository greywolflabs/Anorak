// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"slices"
	"sync"
	"time"

	websocket_service "gitea.dev/services/websocket"
)

// A running task's latest tool shows on Home. Each tool call
// would reload every open Home of its people, so this process tells each person at most once per activityEvery, the
// last call in a quiet spell included; several processes each keep their own limit.

var (
	activityEvery   = 15 * time.Second
	publishActivity = websocket_service.PublishAgentActivity
	activityAfter   = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
)

var activity = struct {
	sync.Mutex
	users map[int64]*activityUser
}{users: map[int64]*activityUser{}}

type activityUser struct {
	last    time.Time
	pending bool // a trailing notice is due
}

// notifyActivity tells the users' Homes that a running task's tool changed, throttled per user.
func notifyActivity(userIDs ...int64) {
	now := time.Now()
	activity.Lock()
	defer activity.Unlock()
	for id, u := range activity.users {
		if !u.pending && now.Sub(u.last) > 10*activityEvery {
			delete(activity.users, id)
		}
	}
	slices.Sort(userIDs)
	for _, id := range slices.Compact(userIDs) {
		u := activity.users[id]
		if u == nil {
			u = &activityUser{}
			activity.users[id] = u
		}
		if u.pending {
			continue
		}
		if wait := activityEvery - now.Sub(u.last); wait > 0 {
			u.pending = true
			activityAfter(wait, func() { sendActivity(id) })
			continue
		}
		u.last = now
		publishActivity(id)
	}
}

func sendActivity(id int64) {
	activity.Lock()
	if u := activity.users[id]; u != nil {
		u.pending, u.last = false, time.Now()
	}
	activity.Unlock()
	publishActivity(id)
}
