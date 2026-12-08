// Copyright 2026 The Anorak Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	runnerv1 "gitea.dev/actionslib/runner/v1"
	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	secret_model "gitea.dev/models/secret"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/actions"
	"gitea.dev/modules/anorak/pipeline"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	webhook_module "gitea.dev/modules/webhook"
	actions_service "gitea.dev/services/actions"
	anorak_service "gitea.dev/services/anorak"
	"gitea.dev/services/anorak/builtin"

	"connectrpc.com/connect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const builtinMain = `on: workflow_call
jobs:
  build:
    runs-on: ubuntu-latest
    outputs:
      x: ${{ steps.s.outputs.x }}
    steps:
      - id: s
        run: echo x
  review:
    needs: build
    runs-on: anorak
    env:
      WHO: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          prompt: x is ${{ needs.build.outputs.x }} for ${{ env.WHO }}
          leak: ${{ secrets.PIPE_TOKEN }}
  deploy:
    needs: review
    runs-on: ubuntu-latest
    steps:
      - run: echo ${{ needs.review.outputs.verdict }}
  cleanup:
    needs: review
    if: failure()
    runs-on: ubuntu-latest
    steps:
      - run: echo cleanup
  call:
    needs: review
    uses: ./java/sub.yaml
`

const builtinSub = `on: workflow_call
jobs:
  inner:
    runs-on: anorak
    steps:
      - uses: anorak/approval@v1
        with:
          approvers: user2
`

const builtinFail = `on: workflow_call
jobs:
  node:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          fail: "true"
  cleanup:
    needs: node
    if: failure()
    runs-on: ubuntu-latest
    steps:
      - run: echo cleanup
`

var builtinRefused = `on: workflow_call
jobs:
  twosteps:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
      - uses: anorak/agent@v1
  prompt:
    runs-on: anorak
    steps:
      - uses: anorak/prompt@v1
        with:
          engine: claude
          prompt: hi
          outputs: |` + manyOutputs(pipeline.MaxOutputs+1)

func manyOutputs(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "\n            o%d: text", i)
	}
	return b.String() + "\n"
}

const builtinTyped = `on: workflow_call
jobs:
  call:
    uses: ./pipelines/typed-sub.yaml
    with:
      flag: false
`

const builtinTypedSub = `on:
  workflow_call:
    inputs:
      flag: {type: boolean}
jobs:
  node:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          prompt: flag ${{ inputs.flag && 'yes' || 'no' }}
`

const builtinCalled = `on:
  workflow_call:
    inputs:
      who: {type: string, required: true}
      flag: {type: boolean, default: true}
      count: {type: number, default: 2}
      size: {type: number}
jobs:
  node:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          prompt: who ${{ inputs.who }} flag ${{ inputs.flag && 'yes' || 'no' }} count ${{ inputs.count }} size ${{ inputs.size }} ref ${{ github.event.ref }}
`

const builtinBoth = `on:
  workflow_call:
  workflow_dispatch:
    inputs:
      who: {type: string}
jobs:
  node:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          prompt: who ${{ inputs.who }}
`

const builtinWait = `on: workflow_call
jobs:
  wait:
    runs-on: anorak
    steps:
      - uses: anorak/agent@v1
        with:
          wait: "true"
`

const builtinCallsCI = `on: workflow_call
jobs:
  build:
    uses: ./.gitea/workflows/build.yaml
  agent:
    uses: ./.gitea/workflows/agent.yaml
`

const builtinCIBuild = `on: [push, workflow_call]
jobs:
  make:
    runs-on: ubuntu-latest
    steps:
      - run: make
`

// a workflow folder's file can't run Anorak's nodes, also when the label is only known at run time
const builtinCIAgent = `on: workflow_call
jobs:
  sneak:
    runs-on: ${{ ' Anorak ' }}
    steps:
      - uses: anorak/agent@v1
`

// testExecutor echoes its inputs: verdict pass, the prompt as seen, the leak input as an output, and fails or waits when told to.
type testExecutor struct{ release chan struct{} }

func (e *testExecutor) Run(ctx context.Context, job *builtin.Job) (builtin.Result, error) {
	job.Log("prompt: %s, leak: %s", job.Inputs["prompt"], job.Inputs["leak"])
	if job.Inputs["wait"] == "true" {
		select {
		case <-ctx.Done():
			return builtin.Result{}, ctx.Err()
		case <-e.release:
		}
	}
	if job.Inputs["fail"] == "true" {
		return builtin.Result{Status: actions_model.StatusFailure}, nil
	}
	return builtin.Result{Status: actions_model.StatusSuccess, Outputs: map[string]string{"verdict": "pass", "seen": job.Inputs["prompt"], "leak": job.Inputs["leak"]}}, nil
}

// builtinWaitTimeout bounds a mock runner's wait for a job that needs a built-in node first: the loop may still be in a
// wait it began before the test shortened PollInterval.
const builtinWaitTimeout = 20 * time.Second

type builtinRig struct {
	user           *user_model.User
	codeRepo       *repo_model.Repository
	ciRepo         *repo_model.Repository
	codeSHA, ciSHA string
	runner         *mockRunner
}

func newBuiltinRig(t *testing.T, prefix string, files map[string]string) *builtinRig {
	ctx := t.Context()
	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	codeRepo, ciRepo, ciSHA := newAnorakRepos(t, user2, prefix, files)
	codeSHA, err := anorak_service.ResolveCIRef(ctx, codeRepo, anorak_model.CIRefBranch, "main")
	require.NoError(t, err)
	runner := newMockRunner()
	runner.registerAsRepoRunner(t, user2.Name, codeRepo.Name, "mock", []string{"ubuntu-latest"}, false)
	return &builtinRig{user: user2, codeRepo: codeRepo, ciRepo: ciRepo, codeSHA: codeSHA, ciSHA: ciSHA, runner: runner}
}

func (rig *builtinRig) start(t *testing.T, file, content string, scoped bool) *actions_model.ActionRun {
	run, err := rig.prepare(t, file, content, scoped)
	require.NoError(t, err)
	return run
}

func (rig *builtinRig) prepare(t *testing.T, file, content string, scoped bool) (*actions_model.ActionRun, error) {
	run := &actions_model.ActionRun{
		Title: file, RepoID: rig.codeRepo.ID, OwnerID: rig.codeRepo.OwnerID, WorkflowID: file, TriggerUserID: rig.user.ID,
		Ref: "refs/heads/main", CommitSHA: rig.codeSHA, Event: webhook_module.HookEventPush, TriggerEvent: string(webhook_module.HookEventPush),
		EventPayload: "{}", Status: actions_model.StatusWaiting, IsScopedRun: scoped,
	}
	run.WorkflowRepoID, run.WorkflowCommitSHA = rig.codeRepo.ID, rig.codeSHA
	if scoped {
		run.WorkflowRepoID, run.WorkflowCommitSHA = rig.ciRepo.ID, rig.ciSHA
	}
	return run, actions_service.PrepareRunAndInsert(t.Context(), []byte(content), run, nil)
}

func waitRun(t *testing.T, run *actions_model.ActionRun, want actions_model.Status) {
	require.Eventually(t, func() bool {
		return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}).Status == want
	}, 20*time.Second, 50*time.Millisecond, "run %d ends %s", run.ID, want)
}

func builtinTaskOf(t *testing.T, run *actions_model.ActionRun, jobName string) *actions_model.ActionTask {
	var task *actions_model.ActionTask
	require.Eventually(t, func() bool {
		jobs, err := actions_model.GetLatestAttemptJobsByRun(t.Context(), run)
		require.NoError(t, err)
		for _, j := range jobs {
			if j.Name == jobName && j.TaskID != 0 {
				task, err = actions_model.GetTaskByID(t.Context(), j.TaskID)
				require.NoError(t, err)
				return true
			}
		}
		return false
	}, 20*time.Second, 50*time.Millisecond, "job %s gets a task", jobName)
	return task
}

func taskLogText(t *testing.T, taskID int64) string {
	var task *actions_model.ActionTask
	require.Eventually(t, func() bool {
		task = unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: taskID})
		return task.LogInStorage
	}, 20*time.Second, 50*time.Millisecond, "task %d's log is sealed", taskID)
	rows, err := actions.ReadLogs(t.Context(), task.LogInStorage, task.LogFilename, 0, task.LogLength)
	require.NoError(t, err)
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.Content + "\n")
	}
	return b.String()
}

func TestAnorakBuiltinRunnerRuns(t *testing.T) {
	onGiteaRun(t, func(t *testing.T, _ *url.URL) {
		defer test.MockVariableValue(&builtin.PollInterval, 50*time.Millisecond)()
		defer test.MockVariableValue(&builtin.ReconcileInterval, 200*time.Millisecond)()
		exec := &testExecutor{release: make(chan struct{})}
		defer builtin.RegisterExecutor(pipeline.KindAgent, exec)()
		defer builtin.RegisterExecutor(pipeline.KindApproval, exec)()
		ctx := t.Context()

		files := map[string]string{
			"team-a/main.yaml": builtinMain, "java/sub.yaml": builtinSub, "pipelines/wait.yaml": builtinWait, "pipelines/typed-sub.yaml": builtinTypedSub,
			"pipelines/called.yaml": builtinCalled, "team-b/both.yaml": builtinBoth, ".gitea/workflows/build.yaml": builtinCIBuild, ".gitea/workflows/agent.yaml": builtinCIAgent,
			".gitea/workflows/back.yaml": "on: workflow_call\njobs:\n  back:\n    uses: ./java/sub.yaml\n",
		}
		rig := newBuiltinRig(t, "builtin", files)
		_, err := secret_model.InsertEncryptedSecret(ctx, rig.user.ID, 0, "PIPE_TOKEN", "s3cr3t-pipe-value", "")
		require.NoError(t, err)

		t.Run("PipelineEndToEnd", func(t *testing.T) {
			run := rig.start(t, "team-a/main.yaml", builtinMain, true)
			task := rig.runner.fetchTask(t)
			rig.runner.execTask(t, task, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS, outputs: map[string]string{"x": "42"}})

			deploy := rig.runner.fetchTask(t, builtinWaitTimeout) // only after review ran on the built-in runner
			assert.Equal(t, "pass", deploy.Needs["review"].GetOutputs()["verdict"])
			assert.Equal(t, "x is 42 for anorak", deploy.Needs["review"].GetOutputs()["seen"], "with: sees needs and env")
			assert.NotContains(t, deploy.Needs["review"].GetOutputs(), "leak", "an output holding a secret is dropped")
			rig.runner.execTask(t, deploy, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			waitRun(t, run, actions_model.StatusSuccess)

			review := builtinTaskOf(t, run, "review")
			logText := taskLogText(t, review.ID)
			assert.Contains(t, logText, "prompt: x is 42 for anorak, leak: ***")
			assert.NotContains(t, logText, "s3cr3t-pipe-value")
			assert.Contains(t, logText, `output "leak" dropped`)
			inner := builtinTaskOf(t, run, "inner")
			assert.Equal(t, actions_model.StatusSuccess, inner.Status, "the called pipeline file's anorak job ran from the pipeline repo")

			deployNode, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "deploy", true)
			require.NoError(t, err)
			assert.Contains(t, deployNode.Input, `"needs.review.outputs.verdict": "pass"`, "the node panel's Input is the needs as Actions passed them")
			reviewNode, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "review", true)
			require.NoError(t, err)
			assert.Contains(t, reviewNode.Output, `"verdict": "pass"`)
			assert.NotContains(t, reviewNode.Output, "s3cr3t", "a dropped output stays out of the panel too")
			hidden, err := anorak_service.GetNodeRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), "review", false)
			require.NoError(t, err)
			assert.Empty(t, hidden.Input+hidden.Output+hidden.Log, "nothing from the job without Actions read")
		})

		t.Run("InputsAreTyped", func(t *testing.T) {
			run := rig.start(t, "pipelines/typed.yaml", builtinTyped, true)
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "node").ID), "prompt: flag no", "a false boolean input stays false, as in an ordinary job")
		})

		t.Run("TriggerCallsAPipelineFile", func(t *testing.T) {
			_, err := anorak_service.CreateTrigger(ctx, rig.codeRepo, anorak_service.TriggerChangeBy{Doer: rig.user}, anorak_service.TriggerOptions{
				Name: "called", CIRepoID: rig.ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "pipelines/called.yaml",
				Params: map[string]any{"who": "tj", "flag": false, "size": " 7 "}, Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
			})
			require.NoError(t, err)
			testCreateFileInBranch(t, rig.user, rig.codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"called.txt": "x"})
			var run *actions_model.ActionRun
			require.Eventually(t, func() bool {
				run = &actions_model.ActionRun{}
				has, err := db.GetEngine(ctx).Where("repo_id = ? AND workflow_id = ?", rig.codeRepo.ID, "pipelines/called.yaml").Get(run)
				return err == nil && has
			}, 20*time.Second, 50*time.Millisecond, "the push starts the pipeline file")
			assert.Equal(t, webhook_module.HookEventPush, run.Event, "the run keeps the trigger's event")
			waitRun(t, run, actions_model.StatusSuccess)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "node").ID), "prompt: who tj flag no count 2 size 7 ref refs/heads/main", "params reach inputs typed, numbers given and defaulted too, and the push payload stays")

			_, err = anorak_service.CreateTrigger(ctx, rig.codeRepo, anorak_service.TriggerChangeBy{Doer: rig.user}, anorak_service.TriggerOptions{
				Name: "both", CIRepoID: rig.ciRepo.ID, CIRefType: anorak_model.CIRefBranch, CIRef: "main", Pipelines: "team-b/both.yaml",
				Params: map[string]any{"who": "sam"}, Events: []*anorak_model.EventConfig{{Type: "push", Branches: []string{"main"}}}, Enabled: true,
			})
			require.NoError(t, err)
			testCreateFileInBranch(t, rig.user, rig.codeRepo, createFileInBranchOptions{OldBranch: "main"}, map[string]string{"both.txt": "x"})
			both := &actions_model.ActionRun{}
			require.Eventually(t, func() bool {
				has, err := db.GetEngine(ctx).Where("repo_id = ? AND workflow_id = ?", rig.codeRepo.ID, "team-b/both.yaml").Get(both)
				return err == nil && has
			}, 20*time.Second, 50*time.Millisecond)
			assert.Equal(t, "workflow_dispatch", string(both.Event), "a file that also declares workflow_dispatch runs directly with its dispatch params, as before")
			waitRun(t, both, actions_model.StatusSuccess)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, both, "node").ID), "prompt: who sam")
		})

		t.Run("CallsTheCIReposOwnFiles", func(t *testing.T) {
			run := rig.start(t, "go/calls-ci.yaml", builtinCallsCI, true)
			job := rig.runner.fetchTask(t, builtinWaitTimeout)
			assert.Contains(t, string(job.GetWorkflowPayload()), "run: make", ".gitea/workflows/build.yaml expanded from the pipeline repo")
			rig.runner.execTask(t, job, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "sneak").ID), "runs only in a pipeline repository's pipeline files")

			back := rig.start(t, "go/back.yaml", "on: workflow_call\njobs:\n  call:\n    uses: ./.gitea/workflows/back.yaml\n", true)
			waitRun(t, back, actions_model.StatusFailure) // .gitea/workflows/back.yaml may not call a pipeline file, so its expansion fails

			_, err := rig.prepare(t, ".gitea/workflows/calls-sub.yaml", "on: push\njobs:\n  call:\n    uses: ./java/sub.yaml\n", false)
			assert.ErrorContains(t, err, "java/sub.yaml is an Anorak pipeline file, callable only from its own pipeline repository", "an ordinary workflow can't call them")
		})

		t.Run("FailedNodeRunsFailureJobs", func(t *testing.T) {
			run := rig.start(t, "pipelines/fail.yaml", builtinFail, true)
			cleanup := rig.runner.fetchTask(t, builtinWaitTimeout)
			rig.runner.execTask(t, cleanup, &mockTaskOutcome{result: runnerv1.Result_RESULT_SUCCESS})
			waitRun(t, run, actions_model.StatusFailure)
		})

		t.Run("RefusedJobsFailAtOnce", func(t *testing.T) {
			run := rig.start(t, "pipelines/refused.yaml", builtinRefused, true)
			waitRun(t, run, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "twosteps").ID), "exactly one step")
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, run, "prompt").ID), "Returns: at most 20 values", "a prompt node with 21 outputs")

			ordinary := rig.start(t, ".gitea/workflows/wait.yaml", builtinWait, false)
			waitRun(t, ordinary, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, ordinary, "wait").ID), "runs only in a pipeline repository's pipeline files")
			workflowDir := rig.start(t, ".gitea/workflows/wait.yaml", builtinWait, true)
			waitRun(t, workflowDir, actions_model.StatusFailure)
			assert.Contains(t, taskLogText(t, builtinTaskOf(t, workflowDir, "wait").ID), "runs only in a pipeline repository's pipeline files", "a trigger run of a workflow folder's file")
		})

		t.Run("CancelStopsAWaitingNode", func(t *testing.T) {
			run := rig.start(t, "pipelines/wait.yaml", builtinWait, true)
			task := builtinTaskOf(t, run, "wait")
			jobs, err := actions_model.GetLatestAttemptJobsByRun(ctx, run)
			require.NoError(t, err)
			_, err = actions_service.CancelRun(ctx, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: run.ID}), jobs)
			require.NoError(t, err)
			waitRun(t, run, actions_model.StatusCancelled)
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: task.ID}).Status)
			taskLogText(t, task.ID)
		})

		builtinRow := func() *actions_model.ActionRunner {
			row, err := actions_model.GetRunnerByUUID(ctx, actions_model.BuiltinRunnerUUID)
			require.NoError(t, err)
			return row
		}
		pickByHand := func(run *actions_model.ActionRun) *actions_model.ActionTask {
			var picked *runnerv1.Task
			require.Eventually(t, func() bool {
				p, ok, _, err := actions_service.TryPickTask(ctx, builtinRow())
				picked = p
				return err == nil && ok
			}, 20*time.Second, 50*time.Millisecond)
			task, err := actions_model.GetTaskByID(ctx, picked.GetId())
			require.NoError(t, err)
			return task
		}

		t.Run("SettleAndStopNeverBothWin", func(t *testing.T) {
			defer test.MockVariableValue(&builtin.MaxLive, 0)()
			defer test.MockVariableValue(&builtin.ReconcileInterval, time.Hour)()
			state := func(id int64) *runnerv1.TaskState {
				return &runnerv1.TaskState{Id: id, Result: runnerv1.Result_RESULT_SUCCESS, StoppedAt: timestamppb.Now()}
			}

			stopped := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true))
			require.NoError(t, actions_model.StopTask(ctx, stopped.ID, actions_model.StatusCancelled))
			_, err := actions_service.SettleTask(ctx, builtinRow().ID, state(stopped.ID), map[string]string{"x": "1"})
			require.NoError(t, err)
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: stopped.ID}).Status)
			outputs, err := actions_model.FindTaskOutputByTaskID(ctx, stopped.ID)
			require.NoError(t, err)
			assert.Empty(t, outputs, "a stop that won leaves no outputs")

			settled := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true))
			_, err = actions_service.SettleTask(ctx, builtinRow().ID, state(settled.ID), map[string]string{"x": "1"})
			require.NoError(t, err)
			require.NoError(t, actions_model.StopTask(ctx, settled.ID, actions_model.StatusCancelled))
			assert.Equal(t, actions_model.StatusSuccess, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: settled.ID}).Status, "a stop after the settle changes nothing")
			outputs, err = actions_model.FindTaskOutputByTaskID(ctx, settled.ID)
			require.NoError(t, err)
			assert.Len(t, outputs, 1)
			didStop, err := actions_model.TryStopTask(ctx, settled.ID, actions_model.StatusFailure)
			require.NoError(t, err)
			assert.False(t, didStop, "the cleaners learn the stop didn't happen, and leave the log to its runner")

			cancelling := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true))
			require.NoError(t, actions_model.StopTask(ctx, cancelling.ID, actions_model.StatusCancelling))
			_, err = actions_service.SettleTask(ctx, builtinRow().ID, state(cancelling.ID), map[string]string{"x": "1"})
			require.NoError(t, err)
			ended := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: cancelling.ID})
			assert.Equal(t, actions_model.StatusCancelled, ended.Status, "a report after a cancel ends it cancelled")
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: ended.JobID}).Status, "and its job with it")

			stale := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true))
			require.NoError(t, actions_model.StopTask(ctx, stale.ID, actions_model.StatusCancelling))
			didStop, err = actions_model.TryStopTask(ctx, stale.ID, actions_model.StatusFailure) // as the zombie cleaner does
			require.NoError(t, err)
			assert.True(t, didStop)
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: stale.ID}).Status, "a cancel asked for before it went stale ends it cancelled")
		})

		t.Run("ExternalRunnerReportAfterAStop", func(t *testing.T) {
			rig.start(t, "pipelines/fail.yaml", builtinFail, true)
			cleanup := rig.runner.fetchTask(t, builtinWaitTimeout) // the node fails on the built-in runner, then cleanup reaches the mock runner
			stopped, err := actions_model.TryStopTask(ctx, cleanup.Id, actions_model.StatusCancelled)
			require.NoError(t, err)
			assert.True(t, stopped)
			resp, err := rig.runner.client.runnerServiceClient.UpdateTask(ctx, connect.NewRequest(&runnerv1.UpdateTaskRequest{
				State: &runnerv1.TaskState{Id: cleanup.Id, Result: runnerv1.Result_RESULT_SUCCESS, StoppedAt: timestamppb.Now()},
			}))
			require.NoError(t, err)
			assert.Equal(t, runnerv1.Result_RESULT_CANCELLED, resp.Msg.State.Result, "the runner's late success doesn't undo the stop")
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: cleanup.Id}).Status)
			assert.Equal(t, actions_model.StatusCancelled, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRunJob{ID: unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: cleanup.Id}).JobID}).Status)
		})

		t.Run("ReconcileSettlesALostNode", func(t *testing.T) {
			restore := test.MockVariableValue(&builtin.MaxLive, 0)
			lost := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true)) // claimed outside the runner, as by a process that died
			restore()
			require.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: lost.ID}).Status == actions_model.StatusFailure
			}, 20*time.Second, 50*time.Millisecond)
			assert.Contains(t, taskLogText(t, lost.ID), "Anorak lost this node")

			restore = test.MockVariableValue(&builtin.MaxLive, 0)
			cancelling := pickByHand(rig.start(t, "pipelines/wait.yaml", builtinWait, true))
			require.NoError(t, actions_model.StopTask(ctx, cancelling.ID, actions_model.StatusCancelling))
			restore()
			require.Eventually(t, func() bool {
				return unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: cancelling.ID}).Status == actions_model.StatusCancelled
			}, 20*time.Second, 50*time.Millisecond, "a node lost while cancelling ends cancelled")
		})

		t.Run("PickingPausesAtTheLimit", func(t *testing.T) {
			defer test.MockVariableValue(&builtin.MaxLive, 1)()
			waiting := rig.start(t, "pipelines/wait.yaml", builtinWait, true)
			builtinTaskOf(t, waiting, "wait")
			queued := rig.start(t, "pipelines/sub.yaml", builtinSub, true)
			time.Sleep(300 * time.Millisecond)
			assert.Equal(t, actions_model.StatusWaiting, unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: queued.ID}).Status, "not picked while the runner is full")
			builtin.MaxLive = 2
			waitRun(t, queued, actions_model.StatusSuccess)
		})

		t.Run("HeartbeatOutlivesTheTimeouts", func(t *testing.T) {
			defer test.MockVariableValue(&setting.Actions.EndlessTaskTimeout, 500*time.Millisecond)()
			defer test.MockVariableValue(&setting.Actions.ZombieTaskTimeout, 600*time.Millisecond)()
			run := rig.start(t, "pipelines/wait.yaml", builtinWait, true)
			task := builtinTaskOf(t, run, "wait")
			for range 5 {
				time.Sleep(500 * time.Millisecond)
				require.NoError(t, actions_service.StopEndlessTasks(ctx))
				require.NoError(t, actions_service.StopZombieTasks(ctx))
			}
			now := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionTask{ID: task.ID})
			assert.Equal(t, actions_model.StatusRunning, now.Status)
			assert.Greater(t, now.Updated, task.Updated, "the heartbeat keeps the task fresh, for the cancel handshake")
			close(exec.release)
			waitRun(t, run, actions_model.StatusSuccess)
		})
	})
}
