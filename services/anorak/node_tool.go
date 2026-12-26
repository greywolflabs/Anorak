// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"errors"
	"strings"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	repo_model "gitea.dev/models/repo"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	"gitea.dev/modules/util"
	"gitea.dev/services/anorak/builtin"
)

// toolExecutor runs a pipeline's tool nodes: one call of one
// Anorak tool on the run's code repo, as the person #405's Runs as picks. A write is reserved first, so a retry or a
// restart reads back what an earlier attempt wrote instead of writing it twice.
type toolExecutor struct {
	readCIFile ciFileReader // nil reads the run's CI repo
}

// toolCallResult is what a reserved write stored: its outputs, or why it was refused.
type toolCallResult struct {
	Outputs    map[string]string `json:"outputs,omitempty"`
	Refused    string            `json:"refused,omitempty"`
	earlier    bool              // read back from what an earlier attempt wrote
	connection bool              // refused for the person's MCP connection, which fails the node
}

// CheckToolActor checks that u may still act: an active person who may sign in. What the tool needs on the repo, each
// tool checks right before it acts.
func CheckToolActor(u *user_model.User) error {
	if !u.IsActive || u.ProhibitLogin {
		return runAsErr("%s can't sign in, so the node can't act as them", u.Name)
	}
	return nil
}

func (e toolExecutor) Run(stop context.Context, job *builtin.Job) (builtin.Result, error) {
	ctx := context.WithoutCancel(stop)
	if name := strings.TrimSpace(job.Inputs["tool"]); pipeline.IsMCPToolName(name) {
		return e.runMCP(stop, job, name)
	}
	spec, ok := pipeline.LookupTool(strings.TrimSpace(job.Inputs["tool"]))
	impl, built := sharedTools[spec.Name]
	switch {
	case !ok:
		return nodeFailed(job, "tool: %q isn't an Anorak tool or an MCP tool named server.tool", job.Inputs["tool"])
	case !spec.Implemented || !built:
		return nodeFailed(job, "the tool %s isn't available yet", spec.Name)
	}
	fields, err := readToolFields(spec, job.Inputs)
	if err != nil {
		return nodeFailed(job, "%v", err)
	}
	run := job.Run
	if run.Repo == nil {
		if run.Repo, err = repo_model.GetRepositoryByID(ctx, run.RepoID); err != nil {
			return builtin.Result{}, err
		}
	}
	c := &toolCall{spec: spec, repo: run.Repo, runPR: runPullRequest(run), fields: fields, run: run}

	var res *anorak_model.NodeToolCall
	if spec.Write {
		if res, err = anorak_model.GetNodeToolCall(ctx, job.Task.ID); err != nil {
			return builtin.Result{}, err
		}
		if res != nil && res.Done {
			return storedToolResult(job, res)
		}
	}
	if res != nil {
		if c.actor, err = user_model.GetUserByID(ctx, res.ActorID); user_model.IsErrUserNotExist(err) {
			return nodeFailed(job, "The person this node runs as is gone")
		} else if err != nil {
			return builtin.Result{}, err
		}
	} else {
		file, err := nodeFile(ctx, job.Task.Job)
		if err != nil {
			return builtin.Result{}, err
		}
		if c.actor, err = NodeActor(ctx, run, file, job.Task.Job.JobID); err != nil {
			return runAsFailure(job, err)
		}
	}
	if err := CheckToolActor(c.actor); err != nil {
		return runAsFailure(job, err)
	}
	job.Log("Runs as %s", builtin.Plain(c.actor.Name))

	var stored toolCallResult
	if spec.Write {
		if c.runID, err = anorakRunOf(ctx, run.ID); err != nil {
			return builtin.Result{}, err
		}
		fresh := res == nil
		if fresh {
			if res, err = anorak_model.ReserveNodeToolCall(ctx, &anorak_model.NodeToolCall{ActionsTaskID: job.Task.ID, RepoID: run.Repo.ID, ActorID: c.actor.ID, Tool: spec.Name, RunID: c.runID}); err != nil {
				return builtin.Result{}, err
			}
		}
		c.res = res
		stored, err = writeOnce(ctx, c, impl, fresh)
	} else {
		stored, err = answerRead(ctx, c, impl)
	}
	if err != nil {
		return builtin.Result{}, err // a write's reservation stays open: a retry reads back what the call did
	}
	if stored.earlier {
		job.Log("An earlier attempt already did this")
	}
	if stored.Refused != "" {
		return nodeFailed(job, "%s", stored.Refused)
	}
	job.Log("%s%s: done", c.spec.Name, toolTarget(c))
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: stored.Outputs}, nil
}

// anorakRunOf is the Anorak run an Actions run belongs to, 0 for one that belongs to none.
func anorakRunOf(ctx context.Context, actionRunID int64) (int64, error) {
	f, err := anorak_model.GetRunFileByActionRun(ctx, actionRunID)
	if errors.Is(err, util.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return f.RunID, nil
}

func isRefusal(err error) bool {
	var r *ToolRefusedError
	return errors.As(err, &r)
}

// answerRead runs a read, which reserves nothing: a refusal is its result.
func answerRead(ctx context.Context, c *toolCall, impl sharedTool) (toolCallResult, error) {
	out, err := impl.call(ctx, c)
	return toolResult(c, out, err)
}

// writeOnce runs the write c.res reserves. One an earlier attempt left open reads back what that attempt wrote first,
// so it never writes twice; the outcome is stored on the reservation.
func writeOnce(ctx context.Context, c *toolCall, impl sharedTool, fresh bool) (toolCallResult, error) {
	if !fresh && impl.readBack != nil {
		out, done, err := impl.readBack(ctx, c)
		switch {
		case isRefusal(err): // such as its comment deleted since: never write it again
			return finishWrite(ctx, c, nil, err)
		case err != nil:
			return toolCallResult{}, err
		case done:
			r, err := finishWrite(ctx, c, out, nil)
			r.earlier = true
			return r, err
		}
	}
	out, err := impl.call(ctx, c)
	return finishWrite(ctx, c, out, err)
}

func finishWrite(ctx context.Context, c *toolCall, out map[string]any, callErr error) (toolCallResult, error) {
	stored, err := toolResult(c, out, callErr)
	if err != nil {
		return stored, err
	}
	b, err := json.Marshal(stored)
	if err != nil {
		return stored, err
	}
	return stored, anorak_model.FinishNodeToolCall(ctx, c.res.ID, string(b), stored.Refused != "")
}

// toolResult is a call's outputs as strings, or its refusal; another error stays an error.
func toolResult(c *toolCall, out map[string]any, callErr error) (toolCallResult, error) {
	var r *ToolRefusedError
	switch {
	case errors.As(callErr, &r):
		return toolCallResult{Refused: r.Message}, nil
	case callErr != nil:
		return toolCallResult{}, callErr
	}
	outputs, err := toolOutputs(c.spec, out)
	return toolCallResult{Outputs: outputs}, err
}

// storedResult is what a done reservation stored; one that ended without a result is refused.
func storedResult(res *anorak_model.NodeToolCall) toolCallResult {
	var stored toolCallResult
	if res.Result == "" || json.Unmarshal([]byte(res.Result), &stored) != nil {
		return toolCallResult{Refused: "This tool call ended without a result"}
	}
	return stored
}

func storedToolResult(job *builtin.Job, res *anorak_model.NodeToolCall) (builtin.Result, error) {
	stored := storedResult(res)
	if stored.Refused != "" {
		return nodeFailed(job, "%s", stored.Refused)
	}
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: stored.Outputs}, nil
}

// Resumes reports whether the Actions task reserved a write: the reconcile runs it again, which answers what an
// earlier attempt stored or wrote.
func (toolExecutor) Resumes(ctx context.Context, task *actions_model.ActionTask) (bool, error) {
	res, err := anorak_model.GetNodeToolCall(ctx, task.ID)
	return res != nil, err
}

// Sweep closes the reservations whose Actions task ended while no one ran them, and drops the MCP jobs of ended tasks,
// which nobody waits on: a host's late call about one is fenced.
func (toolExecutor) Sweep(ctx context.Context, owned func(actionsTaskID int64) bool) {
	left, err := anorak_model.NodeToolCallsLeftOpen(ctx)
	if err != nil {
		log.Error("Anorak tool nodes: sweep: %v", err)
		return
	}
	for _, res := range left {
		if owned(res.ActionsTaskID) {
			continue
		}
		if err := anorak_model.FinishNodeToolCall(ctx, res.ID, "", true); err != nil {
			log.Error("Anorak tool nodes: close the call of Actions task %d: %v", res.ActionsTaskID, err)
		}
	}
	if err := anorak_model.DeleteMCPJobsOfEndedTasks(ctx); err != nil {
		log.Error("Anorak tool nodes: sweep MCP jobs: %v", err)
	}
}
