// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"crypto/rand"
	"errors"
	"sync"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/log"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/timeutil"
)

// TerminalControlTTL is how long a claim of a host's terminal control holds unrenewed, and TerminalControlRenew how
// often the holding process renews it. Tests shorten them.
var (
	TerminalControlTTL   = 30 * time.Second
	TerminalControlRenew = 10 * time.Second
)

// terminalControlSkew is how far the processes' clocks may disagree: a process stops using its claim that much before
// the claim expires by its own clock, so another process's clock running ahead can't take it while it is still used.
const terminalControlSkew = 10 * time.Second

// terminalControlReleaseTimeout bounds giving a claim up; one not recorded expires by itself.
const terminalControlReleaseTimeout = 5 * time.Second

// terminalControlNow is the clock claims count their deadlines by, and terminalControlAnswered the one read once a
// renewal answered; tests move them apart.
var (
	terminalControlNow      = time.Now
	terminalControlAnswered = time.Now
)

// terminalProcess is this process's incarnation, new each time it starts, so a restarted process never passes for the
// one whose claims it finds.
var terminalProcess = rand.Text()

// ErrTerminalControlHeld is a claim refused because another process's claim of the host's control is live.
var ErrTerminalControlHeld = errors.New("another connection holds the host's terminal control")

// TerminalControl is this process's claim of a host's terminal control socket, renewed until it is released, its
// context ends, or a renewal finds it gone. Its context ends first, so whatever it carries stops before the claim is
// given up.
type TerminalControl struct {
	HostID, Generation int64

	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{} // closed once the claim is released

	mu       sync.Mutex
	deadline time.Time // by the monotonic clock: the claim is no longer used from then on
}

// ClaimTerminalControl claims the host's terminal control for this process, refusing with ErrTerminalControlHeld while
// another claim is live, and keeps it renewed until ctx ends or Release.
func ClaimTerminalControl(ctx context.Context, hostID int64) (*TerminalControl, error) {
	start := terminalControlNow()
	now := timeutil.TimeStamp(start.Unix())
	gen, ok, err := anorak_model.ClaimAgentTerminalControl(ctx, hostID, terminalProcess, setting.AnorakAgents.TerminalRelayURL, now, now.AddDuration(TerminalControlTTL))
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrTerminalControlHeld
	}
	c := &TerminalControl{HostID: hostID, Generation: gen, done: make(chan struct{}), deadline: terminalControlDeadline(start)}
	c.ctx, c.cancel = context.WithCancel(ctx)
	go c.keep()
	return c, nil
}

// terminalControlDeadline is when a claim renewed at start stops being used: the skew before its recorded expiry,
// which counts from start's whole second.
func terminalControlDeadline(start time.Time) time.Time {
	return start.Add(TerminalControlTTL - terminalControlSkew - time.Duration(start.Nanosecond()))
}

// Context ends once the claim is lost or released.
func (c *TerminalControl) Context() context.Context { return c.ctx }

// Live reports whether the claim may still be used by this process's clock.
func (c *TerminalControl) Live() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ctx.Err() == nil && terminalControlNow().Before(c.deadline)
}

// Release ends the claim's context, then gives the claim up, and waits until that is recorded.
func (c *TerminalControl) Release() {
	c.cancel()
	<-c.done
}

// keep renews the claim every TerminalControlRenew, and a renewal that failed again after a fifth of that, so a
// transient error has several tries before the claim's deadline. A renewal that finds the claim gone, or the deadline
// passing without one that succeeded, ends its context for good: a renewal that starts or ends after the deadline
// revives nothing. Either way, and once released, the claim is given up.
func (c *TerminalControl) keep() {
	defer close(c.done)
	defer func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(c.ctx), terminalControlReleaseTimeout)
		defer cancel()
		if err := anorak_model.ReleaseAgentTerminalControl(releaseCtx, c.HostID, terminalProcess, c.Generation); err != nil {
			log.Warn("terminal control of host %d: release: %v", c.HostID, err) // it expires by itself
		}
	}()
	renew := time.NewTimer(TerminalControlRenew)
	defer renew.Stop()
	c.mu.Lock()
	expiry := time.NewTimer(time.Until(c.deadline))
	c.mu.Unlock()
	defer expiry.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-expiry.C:
			c.cancel()
			return
		case <-renew.C:
			start := terminalControlNow()
			c.mu.Lock()
			deadline := c.deadline
			c.mu.Unlock()
			if !start.Before(deadline) {
				c.cancel()
				return
			}
			now := timeutil.TimeStamp(start.Unix())
			renewCtx, cancel := context.WithTimeout(c.ctx, TerminalControlRenew/5)
			ok, err := anorak_model.RenewAgentTerminalControl(renewCtx, c.HostID, terminalProcess, c.Generation, now, now.AddDuration(TerminalControlTTL))
			cancel()
			switch {
			case err != nil:
				if c.ctx.Err() == nil {
					log.Warn("terminal control of host %d: renew: %v", c.HostID, err)
				}
				renew.Reset(TerminalControlRenew / 5)
			case !ok || !terminalControlAnswered().Before(deadline):
				c.cancel()
				return
			default:
				// from the renewal's start: an answer that came late extends nothing past the recorded expiry
				deadline := terminalControlDeadline(start)
				c.mu.Lock()
				c.deadline = deadline
				c.mu.Unlock()
				expiry.Reset(time.Until(deadline))
				renew.Reset(TerminalControlRenew)
			}
		}
	}
}
