// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package builtin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/modules/actions/jobparser"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/log"
	actions_service "gitea.dev/services/actions"

	"go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	errStopped    = errors.New("the node was cancelled")
	errOutOfScope = errors.New("`runs-on: anorak` runs only in a pipeline repository's pipeline files")
)

// taskLog collects a task's masked log rows and writes them every second and at the end.
type taskLog struct {
	mu      sync.Mutex
	taskID  int64
	mask    *masker
	pending []*runnerv1.LogRow
	written int64
}

func (l *taskLog) printf(format string, args ...any) {
	var content string
	if slices.ContainsFunc(args, isPlain) {
		args = slices.Clone(args)
		for i, a := range args {
			if !isPlain(a) {
				args[i] = maskedArg{a, l.mask}
			}
		}
		content = fmt.Sprintf(format, args...)
	} else {
		content = l.mask.mask(fmt.Sprintf(format, args...))
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := timestamppb.Now()
	for line := range strings.SplitSeq(content, "\n") { // a row holds one line: the log file writes a newline in a row as \n
		l.pending = append(l.pending, &runnerv1.LogRow{Time: now, Content: line})
	}
}

func isPlain(a any) bool {
	_, ok := a.(Plain)
	return ok
}

// maskedArg formats a log argument as its verb asks, then masks it, for a line whose Plain arguments stay as they are.
type maskedArg struct {
	v    any
	mask *masker
}

func (m maskedArg) Format(f fmt.State, verb rune) {
	_, _ = io.WriteString(f, m.mask.mask(fmt.Sprintf(fmt.FormatString(f, verb), m.v)))
}

// flush writes the pending rows, keeping them in order for the next try when the write fails. It reports whether none are left.
func (l *taskLog) flush(ctx context.Context) bool {
	l.mu.Lock()
	rows := l.pending
	l.pending = nil
	l.mu.Unlock()
	if len(rows) == 0 {
		return true
	}
	if err := actions_service.AppendTaskLog(ctx, l.taskID, rows); err != nil {
		log.Error("Write the log of task %d: %v", l.taskID, err)
		l.mu.Lock()
		l.pending = append(rows, l.pending...)
		l.mu.Unlock()
		return false
	}
	l.mu.Lock()
	l.written += int64(len(rows))
	l.mu.Unlock()
	return true
}

// flushAll keeps trying until every row is written, for the end of a task: the task stays owned meanwhile, so no one seals a log missing rows.
// It gives up only when Anorak shuts down.
func (l *taskLog) flushAll(ctx, root context.Context) bool {
	for wait := time.Second; !l.flush(ctx); wait = min(2*wait, 30*time.Second) {
		select {
		case <-root.Done():
			return false
		case <-time.After(wait):
		}
	}
	return true
}

// runTask runs one claimed task to its end. stop ends with errStopped when the task is cancelled, and with the
// loop's own end when Anorak shuts down, which leaves the task for the next start's reconcile.
// logged is how many log rows the task has already, from before a restart.
func (r *Runner) runTask(stop context.Context, payload *runnerv1.Task, logged int64) {
	defer r.release(payload.GetId())
	ctx := context.WithoutCancel(stop)
	started := timestamppb.Now()

	values := make([]string, 0, len(payload.GetSecrets())+len(credentials))
	for _, v := range payload.GetSecrets() {
		values = append(values, v)
	}
	for _, k := range credentials {
		values = append(values, payload.GetContext().GetFields()[k].GetStringValue())
	}
	tl := &taskLog{taskID: payload.GetId(), mask: newMasker(values...), written: logged}
	done, flushed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(flushed)
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				tl.flush(ctx)
			}
		}
	}()

	result := r.execute(stop, payload, tl)
	close(done)
	<-flushed
	if stop.Err() != nil && !errors.Is(context.Cause(stop), errStopped) {
		tl.flushAll(ctx, r.root)
		return // shutting down: the next start settles it
	}

	outputs := map[string]string{}
	for k, v := range result.Outputs {
		switch {
		case len(k) > 255:
			tl.printf("output %.40q… dropped: its name is over 255 bytes", k)
		case len(v) > 1024*1024:
			tl.printf("output %q dropped: its value is over 1 MiB", k)
		case tl.mask.holdsDecoded(v):
			tl.printf("output %q dropped: it may hold a secret", k)
		default:
			outputs[k] = v
		}
	}
	tl.printf("%s", result.Status)
	if !tl.flushAll(ctx, r.root) {
		return // shutting down: the next start settles it, without the rows it couldn't write
	}

	state := &runnerv1.TaskState{
		Id: payload.GetId(), Result: result.Status.AsResult(), StoppedAt: timestamppb.Now(),
		Steps: []*runnerv1.StepState{{Id: 0, Result: result.Status.AsResult(), StartedAt: started, StoppedAt: timestamppb.Now(), LogLength: tl.written}},
	}
	for attempt, wait := 0, time.Second; ; attempt, wait = attempt+1, wait*2 {
		_, err := actions_service.SettleTask(ctx, r.runnerID(), state, outputs)
		if err == nil {
			break
		}
		if attempt == 4 {
			log.Error("Settle task %d: %v; the reconcile settles it", payload.GetId(), err)
			return
		}
		time.Sleep(wait)
	}
	if err := actions_service.SealTaskLog(ctx, payload.GetId()); err != nil {
		log.Error("Seal the log of task %d: %v; the reconcile seals it", payload.GetId(), err)
	}
}

func (r *Runner) execute(stop context.Context, payload *runnerv1.Task, tl *taskLog) Result {
	failed := func(format string, args ...any) Result {
		tl.printf(format, args...)
		return Result{Status: actions_model.StatusFailure}
	}
	ctx := context.WithoutCancel(stop)
	task, err := actions_model.GetTaskByID(ctx, payload.GetId())
	if err != nil {
		return failed("Anorak couldn't load this node: %v", err)
	}
	if err := task.LoadAttributes(ctx); err != nil {
		return failed("Anorak couldn't load this node: %v", err)
	}
	if err := checkScope(ctx, task); err != nil {
		return failed("%v", err)
	}
	swf, job, err := jobparser.ParseRawSingleWorkflow(task.Job.WorkflowPayload)
	if err != nil {
		return failed("Anorak couldn't read this node: %v", err)
	}
	if len(job.Steps) != 1 {
		return failed("an anorak node has exactly one step, `uses: anorak/<kind>@v1` or `./nodes/<name>.yaml`")
	}
	ev, err := newEvaluator(ctx, task, payload, swf, job)
	if err != nil {
		return failed("%v", err)
	}
	var (
		kind      pipeline.Kind
		inputs    map[string]string
		condition = ev.condition
	)
	if p, ok := pipeline.NodeFileUses(job.Steps[0].Uses); ok {
		node, err := resolveNodeFile(ctx, task.Job.Run, p, ev, job.Steps[0].With)
		if err != nil {
			return failed("%v", err)
		}
		tl.printf("Uses %s (%s)", p, node.kind)
		kind, inputs, condition = node.kind, node.inputs, node.condition
	} else {
		k, ok := pipeline.BuiltinKind(job.Steps[0].Uses)
		if !ok || k == pipeline.KindUnknown {
			return failed("%q isn't a node Anorak runs; the step needs `uses: anorak/<kind>@v1` or `./nodes/<name>.yaml`", job.Steps[0].Uses)
		}
		kind = k
		var conditions []string // evaluated by the executor, once it has the node's outputs
		for _, in := range pipeline.Kinds()[kind].Inputs {
			if in.Type == pipeline.InputCondition {
				conditions = append(conditions, in.Name)
			}
			if in.Literal || in.Type == pipeline.InputPeople {
				if v := withValue(job.Steps[0].With, in.Name); strings.Contains(v, "${{") {
					return failed("with.%s must be written out, not come from an expression", in.Name)
				}
			}
		}
		if inputs, err = ev.mapping(job.Steps[0].With, "with", conditions); err != nil {
			return failed("%v", err)
		}
	}
	executor, ok := executorFor(kind)
	if !ok {
		return failed("%s nodes aren't available yet", kind)
	}
	res, err := executor.Run(stop, &Job{Kind: kind, Inputs: inputs, Task: task, Run: task.Job.Run, Log: tl.printf, Mask: tl.mask.mask, Condition: condition})
	switch {
	case errors.Is(context.Cause(stop), errStopped):
		return Result{Status: actions_model.StatusCancelled}
	case stop.Err() != nil:
		return Result{} // shutting down: runTask leaves it for the next start
	case err != nil:
		return failed("%v", err)
	case !res.Status.In(actions_model.StatusSuccess, actions_model.StatusFailure, actions_model.StatusCancelled, actions_model.StatusSkipped):
		return failed("the %s node ended without a result", kind)
	}
	return res
}

// withValue is a with: entry as written, "" without it.
func withValue(with yaml.Node, name string) string {
	for i := 0; i+1 < len(with.Content); i += 2 {
		if with.Content[i].Value == name {
			return with.Content[i+1].Value
		}
	}
	return ""
}

// checkScope refuses a job unless every file from the run's own down to the job's is a pipeline file of the run's CI repo, at its commit.
func checkScope(ctx context.Context, task *actions_model.ActionTask) error {
	job, run := task.Job, task.Job.Run
	if !run.IsScopedRun {
		return errOutOfScope
	}
	if run.WorkflowID == anorak_model.BeforePublishingWorkflow { // Anorak's own run of the before-push agent, while its attempt names it
		if run.RepoID != run.WorkflowRepoID || job.ParentJobID != 0 {
			return errOutOfScope
		}
		if running, err := anorak_model.PublishAttemptRunning(ctx, run.RepoID, run.ID); err != nil {
			return err
		} else if !running {
			return errOutOfScope
		}
		return nil
	}
	if ok, err := anorak_model.IsPipelineRepo(ctx, run.WorkflowRepoID); err != nil {
		return err
	} else if !ok {
		return errOutOfScope
	}
	for j := job; j.ParentJobID != 0; {
		if j.WorkflowSourceRepoID != run.WorkflowRepoID || j.WorkflowSourceCommitSHA != run.WorkflowCommitSHA {
			return errOutOfScope
		}
		parent, err := actions_model.GetRunJobByRunAndID(ctx, run.ID, j.ParentJobID)
		if err != nil {
			return err
		}
		ref, err := actions_service.ResolveUses(ctx, parent.CallUses)
		if err != nil || !ref.IsLocal() || !pipeline.IsPipelinePath(ref.Path) {
			return errOutOfScope
		}
		j = parent
	}
	if !pipeline.IsPipelinePath(run.WorkflowID) {
		return errOutOfScope
	}
	return nil
}
