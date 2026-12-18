// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// How long one look at the task branch may take, and how often the agent's tool results trigger one.
var (
	branchTimeout = 5 * time.Second
	branchEvery   = 2 * time.Second
)

// branchWatch records the agent's pushes as checkpoints. Anorak commits nothing itself.
type branchWatch struct {
	mu       sync.Mutex       // one look at a time, held until its checkpoint is queued, so none lands after the turn's end
	recorded string           // the last checkpoint, recorded or queued
	repos    map[int64]string // the added repos' last checkpoints, by repo ID, likewise
	adopt    bool             // no look succeeded yet, so a moved head is one the attempt didn't push
	off      bool             // the server has no branch call
	poke     chan struct{}
}

// watchesBranch: only build turns push; the next one records what a planning or review turn finds.
func (a *attempt) watchesBranch() bool {
	return a.lease.Mode == agent.PhaseBuild && a.lease.Branch != ""
}

// startBranchWatch looks before the engine starts, for a head a crashed attempt left, then after tool results.
func (a *attempt) startBranchWatch() {
	if !a.watchesBranch() {
		return
	}
	a.branch.mu.Lock()
	a.branch.adopt = true
	a.lookAtBranch()
	a.branch.mu.Unlock()
	a.wg.Go(func() {
		for {
			select {
			case <-a.ctx.Done():
				return
			case <-a.branch.poke:
			}
			a.branch.mu.Lock()
			a.lookAtBranch()
			a.branch.mu.Unlock()
			select {
			case <-a.ctx.Done():
				return
			case <-time.After(branchEvery):
			}
		}
	})
}

// endTurn queues the turn's end after a last look at the branch, so its last checkpoint comes first. A look that
// fails is skipped: the next build turn adopts the head.
func (a *attempt) endTurn(kind agent.Kind, data any) {
	if a.watchesBranch() {
		a.branch.mu.Lock()
		defer a.branch.mu.Unlock()
		a.lookAtBranch()
	}
	a.queueEvent(kind, data)
}

// lookAtBranch asks the server where the branch stands and queues a checkpoint when it moved. The caller holds
// a.branch.mu.
func (a *attempt) lookAtBranch() {
	a.mu.Lock()
	ended := a.ended
	a.mu.Unlock()
	if a.branch.off || ended {
		return
	}
	ctx, cancel := context.WithTimeout(a.ctx, branchTimeout)
	b, err := a.r.client.Branch(ctx, a.lease.Attempt, a.lease.Gen)
	cancel()
	switch {
	case errors.Is(err, ErrNoBranchCall):
		a.log.Info("the server can't tell where the task branch stands; the turn records no checkpoints")
		a.branch.off = true
		return
	case IsFenced(err):
		a.stop("the lease ended", true)
		return
	case err != nil:
		if a.ctx.Err() == nil {
			a.log.Warn("look at the task branch", "err", err)
		}
		return
	}
	adopted := a.branch.adopt
	a.branch.adopt = false
	if a.branch.recorded == "" { // a checkpoint this attempt queued is newer than the server's until acknowledged
		a.branch.recorded = b.Checkpoint
	}
	moved := map[int64]agent.RepoCheckpoint{}
	for _, r := range a.leaseRepos() {
		rb, ok := b.Repos[r.ID]
		if !ok {
			continue
		}
		if a.branch.repos == nil {
			a.branch.repos = map[int64]string{}
		}
		if a.branch.repos[r.ID] == "" {
			a.branch.repos[r.ID] = rb.Checkpoint
		}
		if rb.Head != "" && rb.Head != a.branch.repos[r.ID] {
			moved[r.ID] = agent.RepoCheckpoint{SHA: rb.Head, Adopted: adopted, AddedSeq: r.AddedSeq}
		}
	}
	head := cmp.Or(b.Head, a.branch.recorded) // an added repo's move is recorded beside the home branch where it stands
	if head == "" || head == a.branch.recorded && len(moved) == 0 {
		return
	}
	a.queueEvent(agent.KindCheckpoint, agent.Checkpoint{SHA: head, Branch: a.lease.Branch, Adopted: adopted && head != a.branch.recorded, Repos: moved})
	a.branch.recorded = head
	for id, c := range moved {
		a.branch.repos[id] = c.SHA
	}
}
