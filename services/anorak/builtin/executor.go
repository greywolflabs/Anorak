// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

// Package builtin is Anorak's own runner: it runs the `runs-on: anorak` jobs of CI repo pipeline files in process.
package builtin

import (
	"context"
	"errors"
	"sync"

	actions_model "gitea.dev/models/actions"
	"gitea.dev/modules/anorak/pipeline"
)

// Executor runs one kind of node. It returns when the node is done or ctx ends: with Cancelled(ctx) when the node was
// cancelled, else because Anorak shuts down.
type Executor interface {
	Run(ctx context.Context, job *Job) (Result, error)
}

// Resumer is an executor whose nodes outlive a restart. The reconcile runs a node no one owns again when Resumes says
// so, rather than failing it as lost, and calls Sweep each time with whether the runner owns a task.
type Resumer interface {
	Executor
	Resumes(ctx context.Context, task *actions_model.ActionTask) (bool, error)
	Sweep(ctx context.Context, owned func(taskID int64) bool)
}

// Plain is a Log argument Anorak builds from names and links anyone reading the log may see, like the person a node
// runs as, which the log doesn't mask: a secret that happens to equal a user name would otherwise break the line.
type Plain string

type Job struct {
	Kind   pipeline.Kind
	Inputs map[string]string // the step's with:, expressions evaluated, but a condition input as written
	Task   *actions_model.ActionTask
	Run    *actions_model.ActionRun
	Log    func(format string, args ...any)
	Mask   func(string) string // hides the task's secrets and tokens, as the log does
	// Condition evaluates a condition input, like fail-if, where outputs is the node's outputs and the rest are the contexts its with: sees.
	Condition func(expr string, outputs map[string]any) (bool, error)
}

type Result struct {
	Status  actions_model.Status // success, failure, cancelled or skipped
	Outputs map[string]string
}

// Cancelled reports whether an executor's ctx ended because its node was cancelled.
func Cancelled(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), errStopped)
}

var (
	executorsMu sync.RWMutex
	executors   = map[pipeline.Kind]Executor{}
)

// RegisterExecutor makes a kind of node runnable; the returned func brings back the executor it replaced.
func RegisterExecutor(kind pipeline.Kind, e Executor) (unregister func()) {
	executorsMu.Lock()
	defer executorsMu.Unlock()
	old, had := executors[kind]
	executors[kind] = e
	return func() {
		executorsMu.Lock()
		defer executorsMu.Unlock()
		if had {
			executors[kind] = old
		} else {
			delete(executors, kind)
		}
	}
}

func executorFor(kind pipeline.Kind) (Executor, bool) {
	executorsMu.RLock()
	defer executorsMu.RUnlock()
	e, ok := executors[kind]
	return e, ok
}

func resumers() []Resumer {
	executorsMu.RLock()
	defer executorsMu.RUnlock()
	var out []Resumer
	for _, e := range executors {
		if r, ok := e.(Resumer); ok {
			out = append(out, r)
		}
	}
	return out
}
