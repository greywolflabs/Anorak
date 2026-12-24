// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package agent

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// frameEnd is one end of a pump: a socket, a terminal, an app's connection.
type frameEnd[F any] interface {
	ReadFrame(ctx context.Context) (F, error)
	WriteFrame(ctx context.Context, f F) error
}

// pumpRules are what a pump needs to know of its frames: how many bytes one holds, which one is the last, after
// which the pump ends, and whether an end's io.EOF finishes only its own way: then the zero frame goes through after
// what it sent, telling the other end that way is finished, and the other way goes on.
type pumpRules[F any] struct {
	size        func(F) int
	last        func(F) bool
	eofFinishes bool
}

// pumpFrames carries frames both ways between a and b until either end's reading ends (with eofFinishes, both),
// a write fails, a way's queue would pass TerminalQueueBytes or TerminalQueueFrames, or a last frame went through, and
// answers why: ErrTerminalEnded for a last frame, nil for both ways finished.
func pumpFrames[F any](ctx context.Context, a, b frameEnd[F], rules pumpRules[F]) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	carry := func(src, dst frameEnd[F]) {
		queue := make(chan F, TerminalQueueFrames)
		var queued atomic.Int64
		wg.Go(func() {
			defer close(queue)
			for {
				f, err := src.ReadFrame(ctx)
				if rules.eofFinishes && errors.Is(err, io.EOF) {
					var finished F
					select {
					case queue <- finished:
					default:
						cancel(ErrTerminalOverflow)
					}
					return
				}
				if err != nil {
					cancel(err)
					return
				}
				if queued.Add(int64(rules.size(f))) > TerminalQueueBytes {
					cancel(ErrTerminalOverflow)
					return
				}
				select {
				case queue <- f:
				default:
					cancel(ErrTerminalOverflow)
					return
				}
				if rules.last(f) {
					return
				}
			}
		})
		wg.Go(func() {
			for f := range queue {
				writeCtx, stop := context.WithTimeout(ctx, TerminalWriteTimeout)
				err := dst.WriteFrame(writeCtx, f)
				stop()
				queued.Add(-int64(rules.size(f)))
				if err != nil {
					cancel(err)
					return
				}
				if rules.last(f) {
					cancel(ErrTerminalEnded)
					return
				}
			}
		})
	}
	carry(a, b)
	carry(b, a)
	wg.Wait()
	return context.Cause(ctx)
}
