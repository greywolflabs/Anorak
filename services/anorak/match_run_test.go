// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"strconv"
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	git_model "gitea.dev/models/git"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/git"
	"gitea.dev/modules/json"
	"gitea.dev/modules/test"
	actions_service "gitea.dev/services/actions"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMatchFinishedRuns(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	defer test.MockVariableValue(&createStatus, func(context.Context, *repo_model.Repository, *user_model.User, string, *git_model.CommitStatus) error {
		return nil
	})()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})  // user2/repo1, public, default branch master
	other := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2}) // user2/repo2, private
	require.NoError(t, db.Insert(t.Context(), &anorak_model.PipelineRepo{OwnerID: 2, RepoID: repo.ID}))
	gitRepo, err := git.OpenRepository(t.Context(), repo)
	require.NoError(t, err)
	defer gitRepo.Close()
	master, err := gitRepo.GetBranchCommitID(t.Context(), "master")
	require.NoError(t, err)

	trigger := func(r *repo_model.Repository, name, file string, saver int64, events ...*anorak_model.EventConfig) *anorak_model.Trigger {
		tr := &anorak_model.Trigger{
			OwnerID: r.OwnerID, RepoID: r.ID, Name: name, CIRepoID: repo.ID, CIRefType: anorak_model.CIRefBranch, Stages: [][]string{{file}},
			Enabled: true, CreatedBy: saver, Events: events,
		}
		if r.ID == repo.ID { // a pipeline repo runs only its runs-here files' start rules
			tr.File = file
		}
		require.NoError(t, anorak_model.InsertTrigger(t.Context(), tr))
		require.NoError(t, anorak_model.InsertTriggerHistory(t.Context(), &anorak_model.TriggerHistory{RepoID: r.ID, TriggerID: tr.ID, Action: anorak_model.TriggerHistoryCreate, DoerID: saver}))
		return tr
	}
	chain := func(results []string, triggers ...string) *anorak_model.EventConfig {
		return &anorak_model.EventConfig{Type: "workflow_run", Triggers: triggers, Results: results}
	}
	success := []string{"success"}
	trigger(repo, "build", "build.yaml", 2, &anorak_model.EventConfig{Type: "push"}, chain(success, "deploy"))
	trigger(repo, "deploy", "deploy.yaml", 2, chain(success, "build"))
	trigger(repo, "notify", "notify.yaml", 2, chain([]string{"failure", "cancelled"}, "user2/repo1/build"))
	apps := trigger(repo, "apps", "apps.yaml", 2, chain(success, "user2/repo2/release"))
	trigger(other, "release", "release.yaml", 2, &anorak_model.EventConfig{Type: "push"})

	finished := func(r *repo_model.Repository, name, file string, status anorak_model.RunStatus, edit func(*anorak_model.Run)) []*RunRequest {
		t.Helper()
		run := &anorak_model.Run{
			OwnerID: r.OwnerID, RepoID: r.ID, TriggerName: name, CommitSHA: "abc", CIRepoID: repo.ID, Status: status, Ref: "refs/heads/feature",
			TriggerEvent: "push", TriggerUserID: 2, PipelinePath: file, Title: "a commit",
		}
		if edit != nil {
			edit(run)
		}
		require.NoError(t, anorak_model.InsertRun(t.Context(), run))
		got = nil
		matchFinishedRun(t.Context(), run)
		return got
	}
	names := func(reqs []*RunRequest) (out []string) {
		for _, r := range reqs {
			out = append(out, r.TriggerName)
		}
		return out
	}

	reqs := finished(repo, "build", "build.yaml", anorak_model.RunSuccess, nil)
	require.Equal(t, []string{"deploy"}, names(reqs), "notify waits for a failure")
	req := reqs[0]
	assert.Equal(t, git.RefName("refs/heads/feature"), req.Ref, "the finished run's ref")
	assert.Equal(t, "abc", req.CommitSHA, "and commit")
	assert.False(t, req.NoStatus, "posts its status there")
	assert.Nil(t, req.History)
	assert.Equal(t, int64(2), req.Doer.ID, "who started the finished run")
	assert.False(t, req.NeedApproval)
	require.NotNil(t, req.Cause, "the finished run is its cause")
	assert.Empty(t, req.LoopGuard)
	payload, err := req.Payload()
	require.NoError(t, err)
	assert.Equal(t, "workflow_run", payload.TriggerEvent)
	checkEventFields(t, payload.TriggerEvent, payload.JSON)
	assert.Equal(t, "workflow_run", string(payload.HookEvent))
	var p struct {
		Action      string `json:"action"`
		WorkflowRun struct {
			ID           int64  `json:"id"`
			DisplayTitle string `json:"display_title"`
			Conclusion   string `json:"conclusion"`
			Status       string `json:"status"`
			HeadSha      string `json:"head_sha"`
			HeadBranch   string `json:"head_branch"`
		} `json:"workflow_run"`
		Workflow struct {
			Name string `json:"name"`
			Path string `json:"path"`
		} `json:"workflow"`
		TriggerRun struct {
			ID         int64  `json:"id"`
			Trigger    string `json:"trigger"`
			Repository string `json:"repository"`
			Result     string `json:"result"`
		} `json:"trigger_run"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload.JSON), &p))
	assert.Equal(t, "completed", p.Action)
	assert.Equal(t, "success", p.WorkflowRun.Conclusion)
	assert.Equal(t, "completed", p.WorkflowRun.Status)
	assert.Zero(t, p.WorkflowRun.ID, "no Actions run: one made of the Anorak run")
	assert.Equal(t, "a commit", p.WorkflowRun.DisplayTitle)
	assert.Equal(t, "abc", p.WorkflowRun.HeadSha)
	assert.Equal(t, "feature", p.WorkflowRun.HeadBranch)
	assert.Equal(t, "build", p.Workflow.Name)
	assert.Equal(t, "build.yaml", p.Workflow.Path)
	assert.Equal(t, req.Cause.ID, p.TriggerRun.ID)
	assert.Equal(t, "build", p.TriggerRun.Trigger)
	assert.Equal(t, "user2/repo1", p.TriggerRun.Repository)
	assert.Equal(t, "success", p.TriggerRun.Result)

	assert.Equal(t, []string{"notify"}, names(finished(repo, "build", "build.yaml", anorak_model.RunFailure, nil)), "by its full name")
	assert.Equal(t, []string{"notify"}, names(finished(repo, "build", "build.yaml", anorak_model.RunCancelled, nil)))
	assert.Empty(t, finished(repo, "lint", "lint.yaml", anorak_model.RunSuccess, nil), "nothing waits for it")
	assert.Empty(t, finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.Debug = true }), "a debug run tests its trigger")
	assert.Empty(t, finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.TriggerUserID = 99999 }), "its starter is gone")

	reqs = finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.TriggerUserID = 4 })
	require.Len(t, reqs, 1)
	assert.True(t, reqs[0].NeedApproval, "its starter can't write the code")
	reqs = finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.TriggerUserID = 0 })
	require.Len(t, reqs, 1)
	assert.Nil(t, reqs[0].Doer, "a schedule's")
	assert.False(t, reqs[0].NeedApproval)
	reqs = finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.IsForkPullRequest, r.Ref = true, "refs/pull/3/head" })
	require.Len(t, reqs, 1)
	assert.True(t, reqs[0].ForkPullRequest, "a fork's code gets no secrets through a chain")
	assert.Equal(t, git.RefName("refs/pull/3/head"), reqs[0].Ref)

	reqs = finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.NoStatus, r.CommitSHA, r.Ref = true, master, "refs/heads/master" })
	require.Len(t, reqs, 1)
	assert.True(t, reqs[0].NoStatus, "a run without a commit of its own passes that on")
	require.NotNil(t, reqs[0].History)
	assert.Contains(t, reqs[0].History.Changes, anorak_model.TriggerFieldChange{Field: "result", After: "success"})

	reqs = finished(other, "release", "release.yaml", anorak_model.RunSuccess, nil)
	require.Equal(t, []string{"apps"}, names(reqs), "another repo's trigger")
	assert.Equal(t, git.RefName("refs/heads/master"), reqs[0].Ref, "on its default branch")
	assert.Equal(t, master, reqs[0].CommitSHA)
	assert.True(t, reqs[0].NoStatus)
	assert.False(t, reqs[0].CancelOlder)
	require.NotNil(t, reqs[0].History)
	assert.Contains(t, reqs[0].History.Changes, anorak_model.TriggerFieldChange{Field: "trigger_run", After: "user2/repo2 › release #" + strconv.FormatInt(reqs[0].Cause.ID, 10)})
	reqs = finished(other, "release", "release.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.IsForkPullRequest = true })
	require.Len(t, reqs, 1)
	assert.True(t, reqs[0].ForkPullRequest, "nor in another repo")
	require.NoError(t, anorak_model.InsertTriggerHistory(t.Context(), &anorak_model.TriggerHistory{RepoID: repo.ID, TriggerID: apps.ID, Action: anorak_model.TriggerHistoryUpdate, DoerID: 4}))
	assert.Empty(t, finished(other, "release", "release.yaml", anorak_model.RunSuccess, nil), "whoever last saved it can't read user2/repo2")

	// the loop guard: build → deploy → build stops, as does a chain past maxLoopDepth
	first := &anorak_model.Run{OwnerID: 2, RepoID: repo.ID, TriggerName: "build", CommitSHA: "abc", CIRepoID: repo.ID, Status: anorak_model.RunSuccess, PipelinePath: "build.yaml"}
	require.NoError(t, anorak_model.InsertRun(t.Context(), first))
	reqs = finished(repo, "deploy", "deploy.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.CausedByRunID, r.Depth = first.ID, 1 })
	require.Equal(t, []string{"build"}, names(reqs))
	assert.Contains(t, reqs[0].LoopGuard, "build.yaml already ran in that chain")
	reqs = finished(repo, "build", "build.yaml", anorak_model.RunSuccess, func(r *anorak_model.Run) { r.Depth = 3 })
	require.Equal(t, []string{"deploy"}, names(reqs))
	assert.Contains(t, reqs[0].LoopGuard, "this event is 4 runs from one a person caused")
}

func TestFinishRunStartsChainOnce(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&actions_service.EmitJobsIfReadyByRun, func(int64) error { return nil })()
	var got []*RunRequest
	defer test.MockVariableValue(&executeRun, func(_ context.Context, req *RunRequest) { got = append(got, req) })()
	defer test.MockVariableValue(&createStatus, func(context.Context, *repo_model.Repository, *user_model.User, string, *git_model.CommitStatus) error {
		return nil
	})()
	require.NoError(t, anorak_model.InsertTrigger(t.Context(), &anorak_model.Trigger{
		OwnerID: 2, RepoID: 1, Name: "deploy", CIRefType: anorak_model.CIRefBranch, Enabled: true, CreatedBy: 2,
		Events: []*anorak_model.EventConfig{{Type: "workflow_run", Triggers: []string{"build"}, Results: []string{"failure", "cancelled"}}},
	}))
	run := &anorak_model.Run{OwnerID: 2, RepoID: 1, TriggerName: "build", CommitSHA: "abc", Status: anorak_model.RunRunning, TriggerUserID: 2, Ref: "refs/heads/main"}
	require.NoError(t, anorak_model.InsertRun(t.Context(), run))
	actionRun := &actions_model.ActionRun{RepoID: 1, Index: 9001, WorkflowID: "build.yaml", Status: actions_model.StatusFailure, TriggerUserID: 2, Ref: "refs/heads/main", CommitSHA: "abc"}
	require.NoError(t, db.Insert(t.Context(), actionRun))
	require.NoError(t, anorak_model.InsertRunFile(t.Context(), &anorak_model.RunFile{RunID: run.ID, File: "build.yaml", ActionRunID: actionRun.ID}))

	assert.True(t, finishRun(t.Context(), run.ID, anorak_model.RunFailure, "build.yaml failed"))
	assert.False(t, finishRun(t.Context(), run.ID, anorak_model.RunFailure, "build.yaml failed"))
	require.Len(t, got, 1, "only the call that ended it")
	payload, err := got[0].Payload()
	require.NoError(t, err)
	var p struct {
		WorkflowRun struct {
			ID         int64  `json:"id"`
			Conclusion string `json:"conclusion"`
		} `json:"workflow_run"`
	}
	require.NoError(t, json.Unmarshal([]byte(payload.JSON), &p))
	assert.Equal(t, actionRun.ID, p.WorkflowRun.ID, "its file's Actions run, whose artifacts a chained run downloads")
	assert.Equal(t, "failure", p.WorkflowRun.Conclusion)

	run.ID, run.Status = 0, anorak_model.RunRunning
	require.NoError(t, anorak_model.InsertRun(t.Context(), run))
	got = nil
	require.NoError(t, cancelRun(t.Context(), run.ID, "cancelled by user2", false, false))
	require.NoError(t, cancelRun(t.Context(), run.ID, "cancelled by user2", false, false))
	assert.Len(t, got, 1, "a cancel ends it once")

	run.ID, run.Debug = 0, true
	require.NoError(t, anorak_model.InsertRun(t.Context(), run))
	got = nil
	assert.True(t, finishRun(t.Context(), run.ID, anorak_model.RunFailure, "build.yaml failed"))
	assert.Empty(t, got, "a debug run tests its trigger")
}
