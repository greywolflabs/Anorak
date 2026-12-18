// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestAgentApprovalDecision: an agent asks about deciding an approval node on a card that shows and pins the job's
// waiting approval, never one its own task's run waits on, and the approved call decides only that approval.
func TestAgentApprovalDecision(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	task := f.task(index)
	driver := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})

	taskIDs := int64(91000)
	approval := func(ref string) (*actions_model.ActionRun, *actions_model.ActionRunJob, *anorak_model.NodeApproval) {
		taskIDs++
		run := &actions_model.ActionRun{
			Title: "deploy", RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, Index: taskIDs, WorkflowID: "deploy.yaml", TriggerUserID: 2,
			Ref: ref, CommitSHA: "abc", Event: "push", TriggerEvent: "push", Status: actions_model.StatusRunning,
		}
		require.NoError(t, db.Insert(f.ctx, run))
		job := &actions_model.ActionRunJob{RunID: run.ID, RepoID: f.repo.ID, OwnerID: f.repo.OwnerID, JobID: "approve", Name: "approve", TaskID: taskIDs, Status: actions_model.StatusRunning}
		require.NoError(t, db.Insert(f.ctx, job))
		a, err := anorak_model.ReserveNodeApproval(f.ctx, &anorak_model.NodeApproval{
			ActionsTaskID: taskIDs, RunID: run.ID, JobID: job.ID, RepoID: f.repo.ID, Approvers: "user2", Message: "Ship it?",
			DeadlineUnix: timeutil.TimeStamp(time.Now().Add(time.Hour).Unix()), Status: anorak_model.ApprovalWaiting,
		}, []*anorak_model.NodeApprover{{UserID: 2}})
		require.NoError(t, err)
		return run, job, a
	}
	path := func(run *actions_model.ActionRun, job *actions_model.ActionRunJob) string {
		return fmt.Sprintf("/api/v1/repos/user2/repo1/actions/runs/%d/jobs/%d/approval", run.ID, job.ID)
	}
	check := func(p string) (*agent.PermissionCheck, error) {
		return AgentLeaseCheckPermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, agent.PermissionAskInput{Method: "POST", Path: p, Body: json.Value(`{"decision":"approve"}`), Reason: "the tests passed"})
	}

	run, job, a := approval("refs/heads/main")
	c, err := check(path(run, job))
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("Approve the approval node of job %d in Actions run %d of user2/repo1", job.ID, run.ID), c.Card.Sentence)
	assert.Equal(t, []string{agent.GroupPipelines, agent.UndoNo}, []string{c.Card.Group, c.Card.Undo})
	assert.Contains(t, c.Card.Touches, `Asks: "Ship it?"`)
	assert.JSONEq(t, fmt.Sprintf(`{"decision":"approve","approval_id":%d}`, a.ID), string(c.Card.Request.Body), "the call passes the approval it read")

	task.Branch, task.PRIndex = "task/approval", 7
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("branch", "pr_index").Update(task)
	require.NoError(t, err)
	for _, ref := range []string{"refs/heads/task/approval", "refs/pull/7/head"} {
		own, ownJob, _ := approval(ref)
		_, err = check(path(own, ownJob))
		assertAgentErr(t, err, "refused") // no card for its own task's run
		w, err := agentWriteAnswer(f.ctx, task, agent.PhaseBuild, driver, httptest.NewRequest(http.MethodPost, path(own, ownJob), nil))
		assert.Nil(t, w)
		assertAgentErr(t, err, "refused") // nor the direct call, whatever the group says
	}
	ci := &anorak_model.AgentCIBranch{TaskID: task.ID, RepoID: f.repo.ID, CIRepoID: f.repo.ID, Branch: "ci/task", BaseSHA: "abc"}
	require.NoError(t, anorak_model.InsertAgentCIBranch(f.ctx, ci))
	onCI, onCIJob, _ := approval("refs/heads/ci/task")
	_, err = check(path(onCI, onCIJob))
	assertAgentErr(t, err, "refused") // on its branch in a linked CI repo

	// a re-run of a trigger run the task started by hand
	started := &anorak_model.Run{OwnerID: f.repo.OwnerID, TriggerID: 5, RepoID: f.repo.ID, CommitSHA: "abc", Status: anorak_model.RunRunning, Ref: "refs/heads/main"}
	require.NoError(t, db.Insert(f.ctx, started))
	require.NoError(t, anorak_model.InsertTriggerHistory(f.ctx, &anorak_model.TriggerHistory{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, TriggerID: 5, Action: anorak_model.TriggerHistoryRun, AgentTask: index, RunID: started.ID}))
	rerun := &anorak_model.Run{OwnerID: f.repo.OwnerID, TriggerID: 5, RepoID: f.repo.ID, CommitSHA: "abc", Status: anorak_model.RunRunning, Ref: "refs/heads/main", RerunOfID: started.ID}
	require.NoError(t, db.Insert(f.ctx, rerun))
	rerunRun, rerunJob, _ := approval("refs/heads/main")
	require.NoError(t, db.Insert(f.ctx, &anorak_model.RunFile{RunID: rerun.ID, File: "deploy.yaml", ActionRunID: rerunRun.ID}))
	_, err = check(path(rerunRun, rerunJob))
	assertAgentErr(t, err, "refused")

	// the approved call: the job was re-run since, so another approval waits and the card's is never decided
	t.Cleanup(test.MockVariableValue(&apiDispatcher, http.Handler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("nothing is decided")
	}))))
	requestID := newAgentID()
	_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{
		runnerEvent(agent.KindApprovalRequested, lease.Turn, agent.ApprovalRequested{RequestID: requestID, CallID: "c1", Tool: agent.ToolAskPermission, Summary: c.Card.Sentence, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Permission: &c.Card, PermissionPin: c.Pin, Seal: c.Seal}),
	}})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpAnswer, RequestID: requestID, Decision: agent.AllowOnce})
	taskIDs++
	_, err = db.GetEngine(f.ctx).ID(job.ID).Cols("task_id").Update(&actions_model.ActionRunJob{TaskID: taskIDs})
	require.NoError(t, err)
	_, err = anorak_model.ReserveNodeApproval(f.ctx, &anorak_model.NodeApproval{
		ActionsTaskID: taskIDs, RunID: run.ID, JobID: job.ID, RepoID: f.repo.ID, Approvers: "user2",
		DeadlineUnix: timeutil.TimeStamp(time.Now().Add(time.Hour).Unix()), Status: anorak_model.ApprovalWaiting,
	}, []*anorak_model.NodeApprover{{UserID: 2}})
	require.NoError(t, err)
	ask := agent.PermissionAskInput{Method: "POST", Path: path(run, job), Body: json.Value(`{"decision":"approve"}`), Reason: "the tests passed"}
	_, err = AgentLeasePermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, agent.PermissionCall{PermissionAskInput: ask, RequestID: requestID, Expect: c.Expect})
	assertAgentErr(t, err, "conflict")
	assert.Equal(t, anorak_model.ApprovalWaiting, mustApproval(t, f, a.ID).Status)
}

func mustApproval(t *testing.T, f *agentsFixture, id int64) *anorak_model.NodeApproval {
	a, err := anorak_model.GetNodeApprovalByID(f.ctx, id)
	require.NoError(t, err)
	return a
}

// TestAgentPipelineActionCards: linking a pipeline repository names it and pins it by ID; a node test's card pins the
// ref's commit, which the call passes.
func TestAgentPipelineActionCards(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	check := func(method, path, body string) (*agent.PermissionCheck, error) {
		return AgentLeaseCheckPermissionAsk(f.ctx, runner, lease.Attempt, lease.Gen, agent.PermissionAskInput{Method: method, Path: path, Body: json.Value(body), Reason: "set up CI"})
	}
	_, err = check("PUT", "/api/v1/repos/user2/repo1/pipelines/links/User2/Repo2", "")
	assertAgentErr(t, err, "refused") // link_pipeline_repo's card only
	assert.ErrorContains(t, err, "link_pipeline_repo")

	c, err := check("POST", "/api/v1/repos/user2/repo1/pipelines/node-tests", `{"ref_type":"branch","ref":"master","file":"pipelines/ci.yaml","node":"build","run":5}`)
	require.NoError(t, err)
	assert.Equal(t, `Test node "build" of "pipelines/ci.yaml" in user2/repo1, given the needs and inputs it had in run 5: it runs as you in that run's repository, with its Actions secrets`, c.Card.Sentence)
	var body map[string]any
	require.NoError(t, json.Unmarshal(c.Card.Request.Body, &body))
	assert.Len(t, body["commit"], 40, "the card's commit is the one tested")
	_, err = check("POST", "/api/v1/repos/user2/repo1/pipelines/node-tests", `{"ref_type":"branch","ref":"master","commit":"0000000000000000000000000000000000000000","file":"pipelines/ci.yaml","node":"build","run":5}`)
	assertAgentErr(t, err, "conflict")

	// a Run as OK or a program allowance lends the driver themself: People and access (TJ 2026-12-07)
	c, err = check("POST", "/api/v1/repos/user2/repo1/pipelines/run-as", `{"ref_type":"branch","ref":"master","file":"pipelines/ci.yaml","node":"review"}`)
	require.NoError(t, err)
	assert.Equal(t, []string{agent.GroupAccess, `Let node "review" of "pipelines/ci.yaml" in user2/repo1 run as you when no person starts its run, as "branch" "master" has it`}, []string{c.Card.Group, c.Card.Sentence})
	c, err = check("PUT", "/api/v1/repos/user2/repo1/pipelines/mcp-servers/github/allowance", `{"digest":"abc"}`)
	require.NoError(t, err)
	assert.Equal(t, agent.GroupAccess, c.Card.Group)
	require.NoError(t, json.Unmarshal(c.Card.Request.Body, &body))
	assert.Len(t, body["commit"], 40, "allowed as the default branch has it now")
}

// TestAgentLeaseLinkPipelineRepo: link_pipeline_repo's write follows the task's Pipelines and Actions, refuses a card
// whose repository or state changed, and only a build turn has it.
func TestAgentLeaseLinkPipelineRepo(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, SetPipelineRepo(f.ctx, repo2, true))
	t.Cleanup(func() { _ = SetPipelineRepo(context.Background(), repo2, false) })
	_, err = anorak_model.RemoveCILink(f.ctx, f.repo.ID, repo2.ID)
	require.NoError(t, err)

	_, _, err = AgentLeasePipelineLinks(f.ctx, runner, lease.Attempt, lease.Gen, "user2/repo2")
	assertAgentErr(t, err, "refused") // a planning turn
	_, err = db.GetEngine(f.ctx).Table(new(anorak_model.AgentTurn)).Where(builder.Eq{"turn_id": lease.Turn}).Update(map[string]any{"mode": agent.PhaseBuild})
	require.NoError(t, err)
	links, state, err := AgentLeasePipelineLinks(f.ctx, runner, lease.Attempt, lease.Gen, "user2/repo2")
	require.NoError(t, err)
	assert.Contains(t, links.Linkable, "user2/repo2")
	assert.Equal(t, agent.PipelineLinkState{Repo: "user2/repo2", RepoID: repo2.ID, Private: true}, *state)

	change := agent.PipelineLinkChange{Repo: "user2/repo2", RepoID: repo2.ID}
	_, err = AgentLeaseLinkPipelineRepo(f.ctx, runner, lease.Attempt, lease.Gen, change)
	assertAgentErr(t, err, "refused") // Ask me, and no card allowed
	setPermissions := func(answer agent.PermissionAnswer) {
		task := f.task(index)
		task.Permissions = agent.Permissions{agent.GroupPipelines: answer}
		_, err := db.GetEngine(f.ctx).ID(task.ID).Cols("permissions").Update(task)
		require.NoError(t, err)
	}
	setPermissions(agent.PermissionNever)
	_, err = AgentLeaseLinkPipelineRepo(f.ctx, runner, lease.Attempt, lease.Gen, change)
	assertAgentErr(t, err, "refused")
	setPermissions(agent.PermissionDo)
	_, err = AgentLeaseLinkPipelineRepo(f.ctx, runner, lease.Attempt, lease.Gen, agent.PipelineLinkChange{Repo: "user2/repo2", RepoID: repo2.ID, Linked: true})
	assertAgentErr(t, err, "conflict") // the card read it linked
	_, err = AgentLeaseLinkPipelineRepo(f.ctx, runner, lease.Attempt, lease.Gen, change)
	assertAgentErr(t, err, "refused") // Do it still asks on a card: a link runs its pipelines with this repo's secrets

	allowed := func(input string) (string, json.Value) {
		t.Helper()
		card, err := AgentLeaseToolCard(f.ctx, runner, lease.Attempt, lease.Gen, agent.ToolCardAsk{Tool: "link_pipeline_repo", Input: json.Value(input)})
		require.NoError(t, err)
		id := newAgentID()
		r := agent.ApprovalRequested{RequestID: id, CallID: "c-" + id, Tool: "link_pipeline_repo", Summary: card.Summary, Options: []agent.ApprovalDecision{agent.AllowOnce, agent.Deny}, Pin: card.Pin, Seal: card.Seal}
		_, err = IngestAgentLease(f.ctx, runner, lease.Attempt, &agent.EventBatch{Gen: lease.Gen, Events: []agent.RunnerEvent{runnerEvent(agent.KindApprovalRequested, f.task(index).TurnID, r)}})
		require.NoError(t, err)
		f.must(index, AgentCommand{Op: OpAnswer, RequestID: id, Decision: agent.AllowOnce})
		return id, card.Request.Body
	}
	id, body := allowed(`{"repo":"user2/repo2"}`)
	var in agent.PipelineLinkChange
	require.NoError(t, json.Unmarshal(body, &in))
	linked, err := AgentLeaseLinkPipelineRepo(pinnedCall(f.ctx, t, id, "POST", "/pipeline-links", body), runner, lease.Attempt, lease.Gen, in)
	require.NoError(t, err)
	assert.Contains(t, linked.Linked, agent.PipelineLink{FullName: "user2/repo2"})
	_, err = AgentLeaseLinkPipelineRepo(f.ctx, runner, lease.Attempt, lease.Gen, change)
	assertAgentErr(t, err, "conflict") // linked since
	id, body = allowed(`{"repo":"user2/repo2","unlink":true}`)
	require.NoError(t, json.Unmarshal(body, &in))
	unlinked, err := AgentLeaseLinkPipelineRepo(pinnedCall(f.ctx, t, id, "POST", "/pipeline-links", body), runner, lease.Attempt, lease.Gen, in)
	require.NoError(t, err)
	assert.NotContains(t, unlinked.Linked, agent.PipelineLink{FullName: "user2/repo2"})
}
