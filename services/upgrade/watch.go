// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package upgrade

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"gitea.dev/modules/graceful"
	"gitea.dev/modules/log"
	websocket_service "gitea.dev/services/websocket"
)

var (
	upgrading  atomic.Pointer[string] // the version every page's line names while an ask is under way
	watching   atomic.Bool
	watchEvery = 2 * time.Second
)

// Upgrading is the release the line on every page names, empty when no upgrade is under way; no file is read.
func Upgrading() string {
	if v := upgrading.Load(); v != nil {
		return *v
	}
	return ""
}

func setUpgrading(version string) {
	if old := upgrading.Swap(&version); old == nil || *old != version {
		websocket_service.PublishUpgrading(version)
	}
}

// Init keeps the result the helper left, which a database put back by a restore may lack, and follows an ask from
// before the restart.
func Init(ctx context.Context) error {
	if st := ReadStatus(); st.Result.Ended() {
		keep(ctx, st.Result)
	}
	if p := Current(ctx); p.State != StateNone {
		follow(ctx, p)
		if !p.Ended() {
			startWatch()
		}
	}
	if anyUnsaved() {
		startWatch()
	}
	return nil
}

// Ended reports an ask the server no longer waits on.
func (p *Progress) Ended() bool {
	switch p.State {
	case StateNone, StateRefused, StateEnded, StateWithdrawn:
		return true
	}
	return false
}

var (
	unsavedMu sync.Mutex
	unsaved   = map[int64]*Result{} // ended results Keep failed on, by ID, tried again by the watcher
)

func keep(ctx context.Context, r *Result) {
	if err := Keep(ctx, r); err != nil {
		log.Error("upgrade: %v", err)
		unsavedMu.Lock()
		unsaved[r.ID] = r
		unsavedMu.Unlock()
	}
}

func anyUnsaved() bool {
	unsavedMu.Lock()
	defer unsavedMu.Unlock()
	return len(unsaved) > 0
}

// saved tries the results Keep failed on again; true once none is left.
func saved(ctx context.Context) bool {
	unsavedMu.Lock()
	defer unsavedMu.Unlock()
	for id, r := range unsaved {
		if err := Keep(ctx, r); err != nil {
			log.Error("upgrade: %v", err)
			return false
		}
		delete(unsaved, id)
	}
	return true
}

func follow(ctx context.Context, p *Progress) {
	if p.State == StateEnded {
		keep(ctx, p.Result)
	}
	version := ""
	if p.Underway() {
		version = p.Ask.Version
	}
	setUpgrading(version)
}

// startWatch follows the ask until it ends, so the line comes and goes on every page as the helper writes.
func startWatch() {
	if !watching.CompareAndSwap(false, true) {
		return
	}
	go func() {
		ctx := graceful.GetManager().ShutdownContext()
		ticker := time.NewTicker(watchEvery)
		defer ticker.Stop()
		for {
			p := Current(ctx)
			follow(ctx, p)
			if saved(ctx) && p.Ended() {
				watching.Store(false)
				if (Current(ctx).Ended() && !anyUnsaved()) || !watching.CompareAndSwap(false, true) { // an ask or a failed save that came as this one ended
					return
				}
				continue
			}
			select {
			case <-ctx.Done():
				watching.Store(false)
				return
			case <-ticker.C:
			}
		}
	}()
}
