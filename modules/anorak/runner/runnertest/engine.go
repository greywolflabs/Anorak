// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runnertest has a scripted engine for tests of the agent runner. Only tests import it: a real runner has no
// engine that runs arbitrary commands.
package runnertest

import (
	"cmp"
	"context"
	"sync"
	"time"

	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/anorak/runner"
)

// Engine plays Script for every turn, in its own goroutine, and records the sessions.
type Engine struct {
	Name   string
	Login  agent.Login
	Script func(*Session)

	StartErr    error // Start fails with it
	BlockStart  bool  // Start waits until its context ends
	AnswerErr   error // Answer fails with it
	BlockAnswer bool  // Answer waits until the session stops, ignoring its context
	Resumable   bool  // Resume starts a session like Start
	StopDelay   time.Duration
	Efforts     []string // the reasoning efforts it says it takes
	Version     string   // the version it says it is, "test" when empty
	Models      []agent.ModelInfo
	// StartCancelled gets a value when a blocked Start returns because its context ended
	StartCancelled chan struct{}

	mu       sync.Mutex
	sessions []*Session
}

func (e *Engine) Info() agent.EngineInfo {
	return agent.EngineInfo{Name: e.Name, Version: cmp.Or(e.Version, "test"), Logins: []agent.Login{e.Login}, Efforts: e.Efforts, Models: e.Models}
}

func (e *Engine) Start(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	if e.BlockStart {
		<-ctx.Done()
		if e.StartCancelled != nil {
			e.StartCancelled <- struct{}{}
		}
		return nil, ctx.Err()
	}
	if e.StartErr != nil {
		return nil, e.StartErr
	}
	s := &Session{Turn: turn, engine: e, out: make(chan runner.Output), answers: make(chan Answer, 8), stopped: make(chan struct{}), stopDone: make(chan struct{})}
	e.mu.Lock()
	e.sessions = append(e.sessions, s)
	e.mu.Unlock()
	go func() {
		defer close(s.out)
		e.Script(s)
	}()
	return s, nil
}

func (e *Engine) Resume(ctx context.Context, turn *runner.Turn) (runner.Session, error) {
	if !e.Resumable {
		return nil, runner.ErrResumeUnsupported
	}
	return e.Start(ctx, turn)
}

func (e *Engine) Sessions() []*Session {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]*Session(nil), e.sessions...)
}

type Answer struct {
	RequestID string
	Decision  agent.ApprovalDecision
}

// Session is a scripted turn. Its emit calls return false once the runner stopped it.
type Session struct {
	Turn     *runner.Turn
	engine   *Engine
	out      chan runner.Output
	answers  chan Answer
	stopped  chan struct{}
	stopDone chan struct{}
	stopOnce sync.Once
}

func (s *Session) Output() <-chan runner.Output { return s.out }

func (s *Session) Send(context.Context, string) error { return nil }

func (s *Session) Answer(_ context.Context, requestID string, decision agent.ApprovalDecision) error {
	if s.engine.BlockAnswer {
		<-s.stopped
		return nil
	}
	if s.engine.AnswerErr != nil {
		return s.engine.AnswerErr
	}
	s.answers <- Answer{requestID, decision}
	return nil
}

func (s *Session) Interrupt(context.Context) error { return nil }

func (s *Session) Stop() error {
	s.stopOnce.Do(func() {
		close(s.stopped)
		time.Sleep(s.engine.StopDelay)
		close(s.stopDone)
	})
	return nil
}

// StopDone is closed when Stop has returned.
func (s *Session) StopDone() <-chan struct{} { return s.stopDone }

// Answered is how many answers reached the session and wait to be taken.
func (s *Session) Answered() int { return len(s.answers) }

// Stopped is closed when the runner stopped the session.
func (s *Session) Stopped() <-chan struct{} { return s.stopped }

func (s *Session) emit(o runner.Output) bool {
	select {
	case s.out <- o:
		return true
	case <-s.stopped:
		return false
	}
}

func (s *Session) Event(kind agent.Kind, data any) bool {
	return s.emit(runner.Output{Event: &runner.Event{Kind: kind, Data: data}})
}

func (s *Session) Delta(d runner.Delta) bool {
	return s.emit(runner.Output{Delta: &d})
}

// WaitAnswer waits for the driver's answer to an approval, or for the stop.
func (s *Session) WaitAnswer() (Answer, bool) {
	select {
	case a := <-s.answers:
		return a, true
	case <-s.stopped:
		return Answer{}, false
	}
}

// TitleEngine is an Engine that also makes one-shot calls, titles and history summaries, with Title.
type TitleEngine struct {
	*Engine
	Title func(ctx context.Context, ws runner.Workspace, call *runner.OneShot) (string, error)
}

func (e *TitleEngine) OneShot(ctx context.Context, ws runner.Workspace, call *runner.OneShot) (string, error) {
	return e.Title(ctx, ws, call)
}
