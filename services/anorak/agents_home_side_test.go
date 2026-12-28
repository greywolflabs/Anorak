// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"testing"
	"time"

	actions_model "gitea.dev/models/actions"
	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHomePaused: Home's reason a queued task can't start is dispatch's own: none while dispatch would place it, and
// the same refusal when it wouldn't.
func TestHomePaused(t *testing.T) {
	f := newAgentsFixture(t)
	index := f.create()
	task, err := GetAgentTask(f.ctx, f.repo, index)
	require.NoError(t, err)
	repos := map[int64]*repo_model.Repository{f.repo.ID: f.repo}
	paused := func() (string, []*HomeAlert) {
		t.Helper()
		reasons, alerts, err := homePaused(f.ctx, f.user, repos)
		require.NoError(t, err)
		return reasons[task.ID].Code, alerts
	}
	reason, alerts := paused()
	assert.Empty(t, reason)
	assert.Empty(t, alerts)

	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 0)) // chose none
	reason, _ = paused()
	assert.Equal(t, PausedNoHost, reason)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	require.NoError(t, anorak_model.SetAgentRepoRunsPersonal(f.ctx, f.repo.ID))
	reason, alerts = paused()
	assert.Equal(t, PausedNoOwnHost, reason, "the driver's own host isn't set up yet")
	require.Len(t, alerts, 1)
	assert.Equal(t, PausedNoOwnHost, alerts[0].Reason)
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 0))
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeSingle))
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("node_run_id").Update(&anorak_model.AgentTask{NodeRunID: 7})
	require.NoError(t, err)
	reason, alerts = paused()
	assert.Empty(t, reason, "a node task is its run's")
	assert.Empty(t, alerts)
	_, err = db.GetEngine(f.ctx).ID(task.ID).Cols("node_run_id").Update(&anorak_model.AgentTask{NodeRunID: 0})
	require.NoError(t, err)
	require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 1))
	runner := fixtureRunner(t, f)
	claude := runner.Capabilities
	runner.Capabilities = agent.Capabilities{MaxParallel: 2, Engines: []agent.EngineInfo{{Name: "codex", Logins: []agent.Login{agent.LoginSubscription}}}}
	_, err = db.GetEngine(f.ctx).ID(1).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	reason, _ = paused()
	assert.Equal(t, PausedHostCantRun, reason)
	_, err = DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.ErrorIs(t, err, ErrNoAgentWork)
	runner.Capabilities = claude
	runner.Capabilities.Engines = slices.Clone(claude.Engines)
	runner.Capabilities.Engines[0].Problem = agent.EngineTooOld
	_, err = db.GetEngine(f.ctx).ID(1).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	reason, _ = paused()
	assert.Equal(t, PausedHostCantRun, reason, "its program is too old")
	runner.Capabilities = claude
	_, err = db.GetEngine(f.ctx).ID(1).Cols("capabilities").Update(runner)
	require.NoError(t, err)

	_, err = db.GetEngine(f.ctx).Where("owner_id = ?", f.user.ID).Cols("status").Update(&anorak_model.AgentConnection{Status: anorak_model.ConnectionDisconnected})
	require.NoError(t, err)
	reason, alerts = paused()
	assert.Equal(t, PausedNotSignedIn, reason)
	require.Len(t, alerts, 1)
	assert.Equal(t, HomeAlert{Host: alerts[0].Host, Engine: "claude", Reason: PausedNotSignedIn, Count: 1}, *alerts[0])
	_, err = DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.ErrorIs(t, err, ErrNoAgentWork, "dispatch leaves it queued too")

	turn, has, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID) // the turn runs as user 4, whom the host doesn't list
	require.NoError(t, err)
	require.True(t, has)
	turn.Identity.CredentialOwnerID = 4
	_, err = db.GetEngine(f.ctx).ID(turn.ID).Cols("identity").Update(turn)
	require.NoError(t, err)
	reason, alerts = paused()
	assert.Equal(t, PausedWaitingSignIn, reason, "someone else's account, shown without its state")
	assert.Empty(t, alerts)
	_, err = DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.ErrorIs(t, err, ErrNoAgentWork)

	connectUser(t, f, 4) // user 4 listed and signed in, but the driver no longer listed: dispatch's scan skips it
	require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, fixtureRunner(t, f), hostUsers(4), agent.ReportFormat2))
	reason, alerts = paused()
	assert.Equal(t, PausedNotMapped, reason)
	require.Len(t, alerts, 1)
	_, err = DispatchAgentTurn(f.ctx, fixtureRunner(t, f))
	require.ErrorIs(t, err, ErrNoAgentWork)

	_, err = db.GetEngine(f.ctx).ID(1).Cols("users_unix").Update(&anorak_model.AgentRunner{UsersUnix: timeutil.TimeStamp(time.Now().Add(-time.Hour).Unix())})
	require.NoError(t, err)
	reason, _ = paused()
	assert.Equal(t, PausedHostOffline, reason, "an offline host comes before a sign-in")
}

// TestFailingRuns: a workflow fails on Home while its newest failure on the default branch has no later success, one
// repo's runs never counting on another's default branch, and a run index shared by two repos loading each's own.
func TestFailingRuns(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}) // default branch master
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	require.NoError(t, db.TruncateBeans(ctx, new(actions_model.ActionRun)))
	now := timeutil.TimeStampNow()
	run := func(repo *repo_model.Repository, index int64, workflow, ref string, status actions_model.Status) {
		require.NoError(t, db.Insert(ctx, &actions_model.ActionRun{
			RepoID: repo.ID, OwnerID: repo.OwnerID, Index: index, WorkflowID: workflow, Ref: ref, Status: status, Created: now + timeutil.TimeStamp(index),
		}))
	}
	run(repo1, 1, "lint.yml", "refs/heads/master", actions_model.StatusFailure)
	run(repo1, 2, "test.yml", "refs/heads/master", actions_model.StatusFailure)
	run(repo1, 3, "test.yml", "refs/heads/master", actions_model.StatusSuccess)   // test.yml passed since
	run(repo1, 4, "lint.yml", "refs/heads/master", actions_model.StatusCancelled) // a cancelled re-run doesn't clear it
	run(repo1, 5, "build.yml", "refs/heads/feature", actions_model.StatusFailure) // not the default branch
	run(repo2, 1, "deploy.yml", "refs/heads/master", actions_model.StatusFailure) // index 1 in repo2 as well
	repo2.DefaultBranch = "main"                                                  // so repo2's master runs don't count

	runs, err := failingActions(ctx, []*repo_model.Repository{repo1, repo2}, now-1)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "lint", runs[0].Name)
	assert.Equal(t, repo1.Name, runs[0].Repo)
	assert.Equal(t, "master", runs[0].Branch)

	repo2.DefaultBranch = "master"
	runs, err = failingActions(ctx, []*repo_model.Repository{repo1, repo2}, now-1)
	require.NoError(t, err)
	names := map[string]string{}
	for _, r := range runs {
		names[r.Name] = r.Repo
	}
	assert.Equal(t, map[string]string{"lint": repo1.Name, "deploy": repo2.Name}, names, "each repo's own index 1")

	runs, err = failingActions(ctx, []*repo_model.Repository{repo1}, now+10)
	require.NoError(t, err)
	assert.Empty(t, runs, "older than the window")
}

// TestFailingPipelines: a pipeline trigger fails on Home while its newest failure has no later success, debug runs
// standing for nothing, and its name is the trigger's.
func TestFailingPipelines(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.Run)))
	run := func(trigger int64, name string, status anorak_model.RunStatus, debug bool) {
		require.NoError(t, db.Insert(ctx, &anorak_model.Run{
			OwnerID: repo.OwnerID, RepoID: repo.ID, TriggerID: trigger, TriggerName: name, Status: status, Debug: debug, Ref: "refs/heads/master", CommitSHA: "sha", CICommitSHA: "sha",
		}))
	}
	run(1, "lint", anorak_model.RunFailure, false)
	run(1, "lint", anorak_model.RunSuccess, true) // a debug pass doesn't clear the trigger
	run(2, "deploy", anorak_model.RunFailure, false)
	run(2, "deploy", anorak_model.RunSuccess, false)
	run(3, "nightly", anorak_model.RunFailure, true) // nor does a debug failure count

	runs, err := failingPipelines(ctx, []*repo_model.Repository{repo}, 0)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	assert.Equal(t, "lint", runs[0].Name)
}

// TestHomeFocusBeforeCaps: with a focus, Overview's pull requests and failing runs are read for it before their caps,
// so busier repos never crowd a focused one out, and a focus's failing runs are kept apart from the whole list's
//.
func TestHomeFocusBeforeCaps(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	defer test.MockVariableValue(&homePullsRead, 1)()
	defer test.MockVariableValue(&homeFailing, 1)()
	defer test.MockVariableValue(&setting.Actions.Enabled, true)()
	doer := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo1 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	repo2 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 2})
	repo2.DefaultBranch = "master"
	now := timeutil.TimeStampNow()
	for _, task := range []*anorak_model.AgentTask{
		{RepoID: 1, Index: 9, Title: "Focused pull", PRIndex: 3, Branch: "branch2", StatusSince: now - 60},
		{RepoID: 2, Index: 9, Title: "Busier pull", PRIndex: 1, Branch: "other", StatusSince: now},
	} {
		task.OwnerID, task.DriverID, task.Status, task.Phase, task.WorkspaceMode = 2, 2, agent.StatusIdle, agent.PhaseBuild, agent.WorkspaceWorktree
		require.NoError(t, db.Insert(ctx, task))
	}
	repos := map[int64]*repo_model.Repository{1: repo1, 2: repo2}
	pulls, err := homePulls(ctx, doer, repos, map[int64]bool{1: true, 2: true})
	require.NoError(t, err)
	assert.Empty(t, pulls, "the newer task elsewhere fills the one read")
	pulls, err = homePulls(ctx, doer, repos, map[int64]bool{1: true})
	require.NoError(t, err)
	require.Len(t, pulls, 1, "read for the focus")
	assert.Equal(t, "Focused pull", pulls[0].Task.Title)

	require.NoError(t, db.TruncateBeans(ctx, new(actions_model.ActionRun)))
	for _, r := range []*repo_model.Repository{repo1, repo2} {
		require.NoError(t, db.Insert(ctx, &actions_model.ActionRun{RepoID: r.ID, OwnerID: r.OwnerID, Index: 1, WorkflowID: "lint.yml", Ref: "refs/heads/master", Status: actions_model.StatusFailure}))
		_, err := db.GetEngine(ctx).Table("action_run").Where("repo_id = ?", r.ID).Update(map[string]any{"created": now - timeutil.TimeStamp(3-r.ID)}) // repo2's the newer
		require.NoError(t, err)
	}
	home := func(r *repo_model.Repository) *HomeRepo { return &HomeRepo{Repo: r, ReadsActions: true} }
	all := homeFailingRuns(ctx, doer, []*HomeRepo{home(repo1), home(repo2)})
	require.Len(t, all, 1)
	assert.Equal(t, repo2.Name, all[0].Repo, "the newer failure")
	focused := homeFailingRuns(ctx, doer, []*HomeRepo{home(repo1)})
	require.Len(t, focused, 1, "not the whole list's kept answer")
	assert.Equal(t, repo1.Name, focused[0].Repo)
}

// TestPublishTaskHost: a Before each push task's Work turn waits for a host that offers answer_push.
func TestPublishTaskHost(t *testing.T) {
	f := newAgentsFixture(t)
	task, err := GetAgentTask(f.ctx, f.repo, f.create())
	require.NoError(t, err)
	turn, has, err := anorak_model.GetAgentTurn(f.ctx, task.TurnID)
	require.NoError(t, err)
	require.True(t, has)
	turn.Mode = agent.PhaseBuild
	runner := fixtureRunner(t, f)
	_, reason, err := placement(f.ctx, runner, f.repo, task, turn)
	require.NoError(t, err)
	assert.Empty(t, reason)
	task.PublishAttempt = "k1"
	_, reason, err = placement(f.ctx, runner, f.repo, task, turn)
	require.NoError(t, err)
	assert.Equal(t, PausedHostCantRun, reason, "an older host")
	runner.Capabilities.Extensions = append(runner.Capabilities.Extensions, agent.ExtensionPublishAnswer)
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(runner)
	require.NoError(t, err)
	_, reason, err = placement(f.ctx, runner, f.repo, task, turn)
	require.NoError(t, err)
	assert.Empty(t, reason)
}
