// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
)

// The background memory review of docs/anorak/agents.md ("Memory"): after a turn the server granted one with its
// turn.completed ack, the host runs a short session of the turn's engine, as its person, in an empty folder, with only
// the memory tool, through the attempt's review calls.

const (
	reviewTimeout  = 3 * time.Minute
	reviewWait     = 5 * time.Minute // at most behind another review, by the host's clock
	reviewMaxCalls = 8
	reviewPages    = 40
)

// errReviewOtherTool is a review whose engine started a tool other than memory, which ends it at once.
var errReviewOtherTool = errors.New("the review's engine started a tool other than memory")

// ReviewSandbox is a sandbox that starts an engine as a person for a review, in an empty folder of its own with no
// git credential, as Workspace.Start starts one in a workspace.
type ReviewSandbox interface {
	StartReview(ctx context.Context, person int64, stderr io.Writer, engine string, args ...string) (*Process, error)
}

// reviewWorkspace is where a review's engine runs: a folder the sandbox makes for it.
type reviewWorkspace struct {
	sb     ReviewSandbox
	person int64
}

func (w reviewWorkspace) Dir() string { return "" }

func (w reviewWorkspace) Start(ctx context.Context, stderr io.Writer, engine string, args ...string) (*Process, error) {
	return w.sb.StartReview(ctx, w.person, stderr, engine, args...)
}

// reviews reports whether the host runs reviews: its sandbox starts engines for them.
func (r *Runner) reviews() bool {
	_, ok := r.sandbox.(ReviewSandbox)
	return ok
}

// startReview runs a granted review in the background, one at a time, outside the turns' slots; one waiting longer than
// reviewWait for another is dropped, and the host being retired ends a queued or running one. The grant is ended
// whatever happens.
func (r *Runner) startReview(parent context.Context, lease *agent.Lease, grant *agent.MemoryReview) {
	r.wg.Go(func() {
		ctx, cancel := context.WithCancel(parent)
		defer cancel()
		go func() {
			select {
			case <-r.retired:
				cancel()
			case <-ctx.Done():
			}
		}()
		log := r.log.With("attempt", lease.Attempt, "engine", lease.Engine)
		defer func() {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := r.client.ReviewDone(dctx, lease.Attempt); err != nil && !IsFenced(err) {
				log.Warn("end the review", "err", err)
			}
		}()
		wait := time.NewTimer(reviewWait)
		defer wait.Stop()
		select {
		case r.reviewSlot <- struct{}{}:
		case <-wait.C:
			return
		case <-ctx.Done():
			return
		}
		defer func() { <-r.reviewSlot }()
		if r.isRetiring() {
			return
		}
		if err := r.review(ctx, lease, grant); err != nil && ctx.Err() == nil {
			log.Warn("review the turn for memory", "err", err)
		}
	})
}

// review runs one review session to its end, its deadline or the grant's.
func (r *Runner) review(ctx context.Context, lease *agent.Lease, grant *agent.MemoryReview) error {
	sb, ok := r.sandbox.(ReviewSandbox)
	engine := r.engineMap()[lease.Engine]
	if !ok || engine == nil {
		return errors.New("this host can't run the review")
	}
	ctx, cancel := context.WithTimeout(ctx, reviewTimeout) // the server's clock decides its grant's expiry
	defer cancel()
	var events []agent.Envelope
	after := int64(0)
	for range reviewPages {
		page, err := r.client.ReviewConversation(ctx, lease.Attempt, after)
		if err != nil {
			return err
		}
		events = append(events, page.Events...)
		if page.Next == 0 {
			break
		}
		after = page.Next
	}
	notes, err := r.client.ReviewMemory(ctx, lease.Attempt)
	if err != nil {
		return err
	}
	tool := memoryTool(func(ctx context.Context, req *agent.MemoryRequest) (*agent.MemoryAnswer, error) {
		return r.client.ReviewMemoryCall(ctx, lease.Attempt, req)
	}, notes.Shared)
	var calls atomic.Int32
	call := tool.Call // counted per call of the model's, not per try
	tool.Call = func(ctx context.Context, input json.Value) (string, error) {
		if calls.Add(1) > reviewMaxCalls {
			return "", errors.New("that's all the memory calls this review gets: end with what you saved")
		}
		return call(ctx, input)
	}
	l := *lease
	l.Mode, l.Model, l.Effort = agent.PhaseBuild, grant.Model, grant.Effort
	session, err := engine.Start(ctx, &Turn{
		Lease: &l, Worktree: &Worktree{ws: reviewWorkspace{sb: sb, person: lease.CredentialOwner}, r: r.redact, log: r.log.With("review", lease.Attempt)},
		State: transientState(), Tools: []Tool{tool}, MemoryReview: true, Conversation: events, Memory: notes,
	})
	if err != nil {
		return err
	}
	stopped := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
		case <-stopped:
		}
		_ = session.Stop()
	}()
	var failed error
	for out := range session.Output() {
		if out.Event == nil {
			continue
		}
		switch out.Event.Kind {
		case agent.KindTurnCompleted:
			close(stopped)
		case agent.KindTurnFailed:
			failed = errors.New("the review's session failed")
			close(stopped)
		case agent.KindToolCall:
			if c, ok := out.Event.Data.(agent.ToolCall); ok && (c.Tool == agent.MemoryTool || c.Tool == agent.MCPMemoryTool) {
				continue
			}
			failed = errReviewOtherTool // a Codex shell runs read-only commands without asking: end it before it reads more
			close(stopped)
		default:
			continue
		}
		for range session.Output() { // the engine ends after the stop
		}
		return failed
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.New("the review's engine ended before it finished")
}
