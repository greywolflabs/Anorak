// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"testing"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeRunContext(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	admin := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 1})
	actionRun := func(id int64) *actions_model.ActionRun {
		run := unittest.AssertExistsAndLoadBean(t, &actions_model.ActionRun{ID: id})
		require.NoError(t, run.LoadRepo(ctx))
		return run
	}
	node := &actions_model.ActionRunJob{Name: "job2"}
	read := func(runID int64, actor *user_model.User, budget int) string {
		got, err := nodeRunContext(ctx, node, actionRun(runID), actor, "test.yaml", budget)
		require.NoError(t, err)
		return got
	}

	got := read(793, admin, agent.MaxFieldBytes)
	assert.Contains(t, got, nodeRunNote+`{"node":{"job":"job2","file":"test.yaml"},"run":{"repository":"user5/repo4","workflow":"test.yaml","title":"job output","status":"running"`, "a workflow file's run")
	assert.Contains(t, got, `"started_by":"user1"`)
	assert.Contains(t, got, `{"name":"job1 (1)","status":"success"}`)

	small := read(793, admin, len(got)-1)
	assert.Contains(t, small, `"jobs":[],"jobs_left_out":"`+jobsLeftOut+`"`, "the jobs go when it doesn't fit")
	assert.Empty(t, read(793, admin, 100), "nothing when even that doesn't fit")

	require.NoError(t, db.Insert(ctx, &anorak_model.NodeTest{
		RepoID: 4, CIRepoID: 4, File: "test.yaml", NodeID: "job2", Kind: "prompt", SourceActionRunID: 793, ActionRunID: 792, DoerID: 1, CICommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0",
	}))
	assert.Contains(t, read(792, admin, agent.MaxFieldBytes), `{"node":{"job":"job2","file":"test.yaml","test":true},"run":{"repository":"user5/repo4","workflow":"test.yaml","title":"job output"`, "a test reads the run it was pinned from")

	pipelineRun := &anorak_model.Run{OwnerID: 5, RepoID: 4, TriggerName: "build", CommitSHA: "c2d72f548424103f01ee1dc02889c1e2bff816b0", Status: anorak_model.RunRunning, Ref: "refs/heads/master", Event: "push", TriggerEvent: "push", TriggerUserID: 1, Stages: [][]string{{"test.yaml"}}}
	require.NoError(t, db.Insert(ctx, pipelineRun))
	require.NoError(t, db.Insert(ctx, &anorak_model.RunFile{RunID: pipelineRun.ID, File: "test.yaml", ActionRunID: 793}))
	got = read(793, admin, agent.MaxFieldBytes)
	assert.Contains(t, got, `"run":{"repository":"user5/repo4"`, "a pipeline run, as read_pipeline_run reads it")
	assert.Contains(t, got, `"pipeline":{"id":0,"name":"build"}`)
	assert.Contains(t, got, `"started_by":"user1"`)
	assert.Contains(t, got, `"name":"job1 (1)","status":"success"`)
	assert.Contains(t, got, `"name":"job2","status":"waiting"`)

	_, err := db.GetEngine(ctx).ID(4).Cols("is_private").Update(&repo_model.Repository{IsPrivate: true})
	require.NoError(t, err)
	assert.Empty(t, read(791, unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2}), agent.MaxFieldBytes), "a workflow file's run needs Actions read")
	assert.NotEmpty(t, read(791, admin, agent.MaxFieldBytes))
}
