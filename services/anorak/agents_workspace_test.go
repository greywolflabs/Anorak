// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/git/gitcmd"
	"gitea.dev/modules/globallock"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// toBuild runs a task's planning turn to a plan and approves it, so its build turn is queued.
func toBuild(t *testing.T, f *agentsFixture, index int64) int64 {
	task := f.task(index)
	attempt, gen := f.lease(index)
	revision := newAgentID()
	_, err := IngestRunnerBatch(f.ctx, f.repo, index, 1, attempt, gen, []RunnerEvent{
		runnerEvent(agent.KindPlanRevised, task.TurnID, agent.PlanRevised{RevisionID: revision, Number: 1, Text: "1. do it"}),
		runnerEvent(agent.KindTurnCompleted, task.TurnID, agent.TurnCompleted{PlanRevision: revision}),
	})
	require.NoError(t, err)
	f.must(index, AgentCommand{Op: OpApprovePlan, RevisionID: revision})
	task = f.task(index)
	require.Equal(t, agent.PhaseBuild, task.Phase)
	// a unit test's git hooks can't run, so the branch service can't create it
	require.NoError(t, gitcmd.NewCommand("update-ref").AddDynamicArguments("refs/heads/"+task.Branch, task.BranchSHA).WithRepo(f.repo).Run(f.ctx))
	t.Cleanup(func() {
		_ = gitcmd.NewCommand("update-ref", "-d").AddDynamicArguments("refs/heads/" + task.Branch).WithRepo(f.repo).Run(context.Background())
	})
	return index
}

// TestWorkspaceMode records the repo's mode in each task when it is created and carries it in the lease, so changing
// the setting, or rebuilding from the journal, never reinterprets an existing task.
func TestWorkspaceMode(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	worktree := f.create()
	require.NoError(t, SetRepoWorkspaceMode(f.ctx, f.repo, agent.WorkspaceProject))
	project := f.create()
	assertAgentErr(t, SetRepoWorkspaceMode(f.ctx, f.repo, "shared"), "invalid")
	require.NoError(t, SetRepoWorkspaceMode(f.ctx, f.repo, agent.WorkspaceWorktree))
	assert.Equal(t, agent.WorkspaceWorktree, f.task(worktree).WorkspaceMode)
	assert.Equal(t, agent.WorkspaceProject, f.task(project).WorkspaceMode, "the setting changed after it was created")

	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, agent.WorkspaceWorktree, lease.WorkspaceMode)
	f.must(worktree, AgentCommand{Op: OpStop})
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, project, lease.Task)
	assert.Equal(t, agent.WorkspaceProject, lease.WorkspaceMode)

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	require.NoError(t, RebuildAgentTasks(f.ctx, f.repo))
	assert.Equal(t, agent.WorkspaceProject, f.task(project).WorkspaceMode, "the journal holds it")
}

// TestProjectFolderOneAtATime dispatches a project-folder build turn only while none of the person's other
// project-folder tasks in the repo holds a build lease, across engines and whatever the setting says now, while
// planning turns, which read the code in copies of their own, and worktree tasks go through.
func TestProjectFolderOneAtATime(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	runner.Capabilities.Engines = append(runner.Capabilities.Engines, agent.EngineInfo{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}})
	runner.Capabilities.MaxParallel = 4
	_, err := db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: 2, RunnerID: runner.ID, Engine: "codex", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
	withCodex := func(title string) int64 {
		return f.must(0, AgentCommand{Op: OpCreate, Title: title, BaseBranch: "master", Engine: "codex", Text: "plan it"}).Index
	}
	require.NoError(t, SetRepoWorkspaceMode(f.ctx, f.repo, agent.WorkspaceProject))
	first, second := toBuild(t, f, f.create()), toBuild(t, f, withCodex("Other"))

	lease, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, first, lease.Task)
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "the other task's build waits for the folder, although its engine is free")
	require.NoError(t, SetRepoWorkspaceMode(f.ctx, f.repo, agent.WorkspaceWorktree))
	_, err = DispatchAgentTurn(f.ctx, runner)
	require.ErrorIs(t, err, ErrNoAgentWork, "the tasks keep their mode when the setting changes")
	require.ErrorIs(t, withProjectFolder(f.ctx, f.repo, f.task(second), 2, func() error {
		t.Fatal("granted while another task's build holds the folder")
		return nil
	}), errNoCapacity, "the check needs no runner lock")

	planning := withCodex("Plan only")
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, planning, lease.Task, "planning doesn't use the folder")
	f.must(planning, AgentCommand{Op: OpStop})

	f.must(first, AgentCommand{Op: OpStop})
	require.NoError(t, withProjectFolder(f.ctx, f.repo, f.task(second), 2, func() error {
		free, release, err := globallock.TryLock(f.ctx, fmt.Sprintf("anorak_agents_project_%d_%d", f.repo.ID, 2))
		require.NoError(t, err)
		if free {
			release()
		}
		assert.False(t, free, "the grant runs under the person and repo lock")
		return nil
	}))
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, second, lease.Task, "the folder is free once the first build's lease ends")
	f.must(second, AgentCommand{Op: OpStop})

	worktree := toBuild(t, f, f.create())
	require.NoError(t, SetRepoWorkspaceMode(f.ctx, f.repo, agent.WorkspaceProject))
	project := toBuild(t, f, withCodex("Project"))
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, worktree, lease.Task)
	lease, err = DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	assert.Equal(t, project, lease.Task, "a worktree task's build doesn't hold the project folder")
}

// TestHostWorkspaceEvidence records that a host may hold a person's workspaces in a repo when it is given work there,
// keeps that record past the repo's deletion, and drops it with the host.
func TestHostWorkspaceEvidence(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	f.create()
	_, err := DispatchAgentTurn(f.ctx, runner)
	require.NoError(t, err)
	evidence, has, err := anorak_model.GetAgentHostWorkspace(f.ctx, runner.ID, f.repo.ID, 2)
	require.NoError(t, err)
	require.True(t, has)
	assert.False(t, evidence.RepoDeleted)
	require.NoError(t, anorak_model.RecordAgentHostWorkspace(f.ctx, runner.ID, f.repo.ID, 2), "recording it again is harmless")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	evidence, has, err = anorak_model.GetAgentHostWorkspace(f.ctx, runner.ID, f.repo.ID, 2)
	require.NoError(t, err)
	require.True(t, has, "it outlives the repo")
	assert.True(t, evidence.RepoDeleted)

	control, err := ClaimTerminalControl(f.ctx, runner.ID)
	require.NoError(t, err)
	control.Release()
	require.NoError(t, anorak_model.DeleteAgentHosts(f.ctx, builder.Eq{"id": runner.ID}))
	_, has, err = anorak_model.GetAgentHostWorkspace(f.ctx, runner.ID, f.repo.ID, 2)
	require.NoError(t, err)
	assert.False(t, has, "it goes with the host")
	_, has, err = anorak_model.GetAgentTerminalControl(f.ctx, runner.ID)
	require.NoError(t, err)
	assert.False(t, has, "and so does its terminal control's record")
}
