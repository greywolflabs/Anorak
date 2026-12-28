// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package speech

import "context"

// Queue lets at most a few calls reach the speech server at once, for the whole server (the epic's rule 4): calls
// that must happen wait their turn, live ones are dropped when it is busy.
type Queue struct {
	slots chan struct{}
}

// NewQueue makes a queue of n calls at a time.
func NewQueue(n int) *Queue {
	return &Queue{slots: make(chan struct{}, max(n, 1))}
}

// Wait takes a turn, waiting while the queue is full, and returns the function that gives it back.
func (q *Queue) Wait(ctx context.Context) (release func(), err error) {
	select {
	case q.slots <- struct{}{}:
		return q.release, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// TryTake takes a turn only when one is free at once.
func (q *Queue) TryTake() (release func(), ok bool) {
	select {
	case q.slots <- struct{}{}:
		return q.release, true
	default:
		return nil, false
	}
}

func (q *Queue) release() { <-q.slots }
