// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package runner

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gitea.dev/modules/anorak/agent"
)

// The title jobs of docs/anorak/agents.md ("Title jobs"): the host names a task from its first instruction with a
// one-shot call of the task's engine, as its driver, in an empty folder of the sandbox's, one job at a time, outside
// the turns' slots.

const (
	titleCallTimeout = 45 * time.Second
	titleCalls       = 2 // an answer that breaks the title rules gets one more call
	titleSends       = 3
)

var titleSendRetry = 2 * time.Second

// ErrAnswerLong is a one-shot call's answer past its limit, which the call refuses as no answer at all; for a title, a
// broken rule, as an answer the cleaner refuses.
var ErrAnswerLong = errors.New("the answer is past its limit")

// OneShot is a one-shot call of an engine as a turn's driver: the system prompt and one message, on the model and
// effort, answered as text of at most Limit bytes. It runs no tool and keeps nothing on disk.
type OneShot struct {
	Repo   int64
	Task   int64 // its index in the repo
	Engine string
	Model  string
	Effort string
	System string
	Text   string // the message, with the data between tags the system prompt names
	Limit  int
}

// OneShotCaller is an engine that makes one-shot calls, for titles and history summaries. It returns the model's answer
// as it is; its errors never hold the answer, since the host logs them.
type OneShotCaller interface {
	OneShot(ctx context.Context, ws Workspace, call *OneShot) (string, error)
}

// maxTitleAnswer bounds a title call's answer.
const maxTitleAnswer = 4 * 1024

// TitleCall is the one-shot call that names a task for a title job.
func TitleCall(job *agent.TitleJob) *OneShot {
	return &OneShot{
		Repo: job.Repo, Task: job.Task, Engine: job.Engine, Model: job.Model, Effort: job.Effort,
		System: agent.TitleSystemPrompt, Text: "<request>\n" + job.Text + "\n</request>", Limit: maxTitleAnswer,
	}
}

// OneShotTurn is a turn a OneShotCaller may start a session of its engine with, locked down as a memory review: the
// call's model and effort, in ws, with no tools, nothing kept and its engine's standard error dropped, as it may hold the
// answer, which the host never logs.
func OneShotTurn(ws Workspace, call *OneShot) *Turn {
	return &Turn{
		Lease:    &agent.Lease{Repo: agent.LeaseRepo{ID: call.Repo}, Task: call.Task, Engine: call.Engine, Model: call.Model, Effort: call.Effort, Mode: agent.PhaseBuild},
		Worktree: &Worktree{ws: ws, quiet: true}, State: transientState(), MemoryReview: true, OneShot: call,
	}
}

// titles reports whether the host runs title jobs: its sandbox starts engines outside a workspace and one of its
// engines makes titles.
func (r *Runner) titles() bool {
	if !r.reviews() {
		return false
	}
	for _, e := range r.engineMap() {
		if _, ok := e.(OneShotCaller); ok {
			return true
		}
	}
	return false
}

// titleRoom is 1 while the host could start a title job now, which it tells the server when it asks for work.
func (r *Runner) titleRoom() int {
	if !r.titles() || r.isRetiring() || len(r.titleSlot) > 0 {
		return 0
	}
	return 1
}

// startTitles runs the title jobs the server handed out; one that finds a job running, or the host retiring, goes back
// as busy. The host stopping or being retired ends a running one, which goes back as busy too, counting no try.
func (r *Runner) startTitles(ctx context.Context, jobs ...agent.TitleJob) {
	for _, job := range jobs {
		if r.isRetiring() {
			r.wg.Go(func() { r.sendTitle(ctx, &job, agent.TitleResult{Error: agent.TitleErrorBusy}) })
			continue
		}
		select {
		case r.titleSlot <- struct{}{}:
			r.wg.Go(func() {
				defer func() { <-r.titleSlot }()
				jctx, cancel := context.WithCancel(ctx)
				defer cancel()
				go func() {
					select {
					case <-r.retired:
						cancel()
					case <-jctx.Done():
					}
				}()
				res := r.makeTitle(jctx, &job)
				if jctx.Err() != nil {
					res = agent.TitleResult{Error: agent.TitleErrorBusy}
				}
				r.sendTitle(ctx, &job, res)
			})
		default:
			r.wg.Go(func() { r.sendTitle(ctx, &job, agent.TitleResult{Error: agent.TitleErrorBusy}) })
		}
	}
}

// makeTitle runs the job's engine for a title that keeps the title rules, as the server cleans it.
func (r *Runner) makeTitle(ctx context.Context, job *agent.TitleJob) agent.TitleResult {
	sb, ok := r.sandbox.(ReviewSandbox)
	maker, _ := r.engineMap()[job.Engine].(OneShotCaller)
	if !ok || maker == nil {
		return agent.TitleResult{Error: agent.TitleErrorEngine}
	}
	ws := reviewWorkspace{sb: sb, person: job.Person}
	code := agent.TitleErrorInvalid
	for range titleCalls {
		cctx, cancel := context.WithTimeout(ctx, titleCallTimeout)
		answer, err := maker.OneShot(cctx, ws, TitleCall(job))
		timedOut := cctx.Err() != nil
		cancel()
		switch {
		case errors.Is(err, ErrAnswerLong):
			code = agent.TitleErrorInvalid
			continue
		case err != nil && timedOut:
			return agent.TitleResult{Error: agent.TitleErrorTimeout}
		case err != nil:
			r.log.Warn("make a task's title", "repo", job.Repo, "task", job.Task, "engine", job.Engine, "err", err)
			return agent.TitleResult{Error: agent.TitleErrorEngine}
		}
		if title := agent.CleanAutoTitle(answer, job.Text); title != "" {
			return agent.TitleResult{Title: title}
		}
		if strings.TrimSpace(answer) == "" {
			code = agent.TitleErrorEmpty
		} else {
			code = agent.TitleErrorInvalid
		}
	}
	return agent.TitleResult{Error: code}
}

// sendTitle answers the job, trying again after a failure the server may get over; a job that is no longer the host's
// is let go.
func (r *Runner) sendTitle(ctx context.Context, job *agent.TitleJob, res agent.TitleResult) {
	res.ClaimGen = job.ClaimGen
	err := sendRetrying(ctx, 20*time.Second, titleSends, titleSendRetry, func(ctx context.Context) error { return r.client.TitleResult(ctx, job.ID, &res) })
	if err != nil {
		r.log.Warn("send a task's title", "repo", job.Repo, "task", job.Task, "job", strconv.FormatInt(job.ID, 10), "err", err)
	}
}

// sendRetrying sends an answer within limit, trying sends times while the server may get over the failure; fenced, it
// is no longer the host's to send, and nil comes back.
func sendRetrying(ctx context.Context, limit time.Duration, sends int, wait time.Duration, send func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	var err error
	for try := range sends {
		if err = send(ctx); err == nil || IsFenced(err) {
			return nil
		}
		if e, ok := errors.AsType[*APIError](err); ok && e.Status < http.StatusInternalServerError || try == sends-1 {
			break
		}
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	return err
}
