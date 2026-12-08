// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"fmt"
	"slices"
	"testing"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	"gitea.dev/models/organization"
	perm_model "gitea.dev/models/perm"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	system_model "gitea.dev/models/system"
	unit_model "gitea.dev/models/unit"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/optional"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	repo_service "gitea.dev/services/repository"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestCanRunAgents checks the permission matrix: whoever can write to an eligible repo can run its agents, whatever the
// write comes from, and reading the conversations follows Code read.
func TestCanRunAgents(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	defer test.MockVariableValue(&anorak_model.AgentsINI, optional.Some(true))()
	defer test.MockVariableValue(&anorak_model.AgentsBlocked)()
	ctx := t.Context()

	// org3/repo3 is private. user2 is an owner of org3, and user4 is in team 2, which has write on the whole repo.
	const repoID, teamID = 3, 2
	require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repoID, Type: unit_model.TypeAgents}))
	setTeamUnit := func(tp unit_model.Type, mode perm_model.AccessMode) {
		_, err := db.GetEngine(ctx).Where("team_id = ? AND type = ?", teamID, tp).Delete(&organization.TeamUnit{})
		require.NoError(t, err)
		require.NoError(t, db.Insert(ctx, &organization.TeamUnit{OrgID: 3, TeamID: teamID, Type: tp, AccessMode: mode}))
	}
	check := func(repoID, userID int64, change func(*repo_model.Repository)) (canRun, canRead bool) {
		repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: repoID})
		if change != nil {
			change(repo)
		}
		var user *user_model.User
		if userID != 0 {
			user = unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: userID})
		}
		perm, err := access_model.GetDoerRepoPermission(ctx, repo, user)
		require.NoError(t, err)
		canRun, err = CanRunAgents(ctx, user, perm, repo)
		require.NoError(t, err)
		return canRun, CanReadAgents(ctx, perm)
	}

	run, read := check(repoID, 4, nil)
	assert.True(t, run, "a team's whole-repo write, with no Agents grant of its own")
	assert.True(t, read)

	// A team with per-unit access, as the UI makes them.
	_, err := db.GetEngine(ctx).ID(teamID).Cols("authorize").Update(&organization.Team{AccessMode: perm_model.AccessModeNone})
	require.NoError(t, err)
	setTeamUnit(unit_model.TypeCode, perm_model.AccessModeWrite)
	run, _ = check(repoID, 4, nil)
	assert.True(t, run, "Code write")
	setTeamUnit(unit_model.TypeCode, perm_model.AccessModeRead)
	setTeamUnit(unit_model.TypeAgents, perm_model.AccessModeWrite)
	run, read = check(repoID, 4, nil)
	assert.False(t, run, "no write to the code, no agent")
	assert.True(t, read)

	run, _ = check(repoID, 2, nil)
	assert.True(t, run, "an org owner")
	for _, col := range []string{"prohibit_login", "is_active"} {
		disabled := &user_model.User{ProhibitLogin: col == "prohibit_login", IsActive: col != "is_active"}
		_, err = db.GetEngine(ctx).ID(2).Cols(col).Update(disabled)
		require.NoError(t, err)
		run, _ = check(repoID, 2, nil)
		assert.False(t, run, "an account that can't sign in: %s", col)
		_, err = db.GetEngine(ctx).ID(2).Cols("prohibit_login", "is_active").Update(&user_model.User{IsActive: true})
		require.NoError(t, err)
	}
	run, _ = check(repoID, 2, func(r *repo_model.Repository) { r.IsArchived = true })
	assert.False(t, run, "archived repos take no new work")
	run, _ = check(repoID, 2, func(r *repo_model.Repository) { r.IsMirror = true })
	assert.False(t, run, "mirrors take no work")
	run, read = check(repoID, 0, nil)
	assert.False(t, run, "anonymous")
	assert.False(t, read, "repo3 is private")
	_, read = check(1, 0, nil)
	assert.True(t, read, "anonymous visitors read the conversations of a public repo")

	_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", repoID, unit_model.TypeAgents).Delete(&repo_model.RepoUnit{})
	require.NoError(t, err)
	run, read = check(repoID, 2, nil)
	assert.False(t, run, "the repo has Agents turned off")
	assert.True(t, read, "reading the conversations does not need the unit")

	require.NoError(t, db.Insert(ctx, &repo_model.RepoUnit{RepoID: repoID, Type: unit_model.TypeAgents}))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 0, 2, anorak_model.AgentPolicyOwner))
	run, _ = check(repoID, 2, nil)
	assert.True(t, run, "the owner, with the owner policy")
	setTeamUnit(unit_model.TypeCode, perm_model.AccessModeWrite)
	run, _ = check(repoID, 4, nil)
	assert.False(t, run, "a writer who isn't the owner")
	require.NoError(t, anorak_model.SetAgentInstance(ctx, 2, 2, anorak_model.AgentPolicyWriters))
	run, _ = check(repoID, 4, nil)
	assert.True(t, run, "the writers policy lets the writer in again")
	require.Error(t, anorak_model.SetAgentInstance(ctx, 2, 0, anorak_model.AgentPolicyOwner), "the owner policy needs an owner")
	require.ErrorIs(t, anorak_model.SetAgentInstance(ctx, 0, 4, anorak_model.AgentPolicyOwner), anorak_model.ErrAgentInstanceChanged,
		"a save that read no owner, after another saved one, changes nothing")
	require.ErrorIs(t, anorak_model.SetAgentInstance(ctx, 4, 4, anorak_model.AgentPolicyOwner), anorak_model.ErrAgentInstanceChanged)
	require.NoError(t, db.TruncateBeans(ctx, new(anorak_model.AgentInstance)))
	require.ErrorIs(t, anorak_model.SetAgentInstance(ctx, 2, 4, anorak_model.AgentPolicyOwner), anorak_model.ErrAgentInstanceChanged,
		"a save that read an owner finds none")

	anorak_model.AgentsINI = optional.None[bool]()
	run, read = check(repoID, 2, nil)
	assert.False(t, run, "off until the switch is saved on")
	assert.False(t, read)
	require.NoError(t, anorak_model.SetAgentsEnabled(ctx, true))
	run, read = check(repoID, 2, nil)
	assert.True(t, run, "the saved switch, at once")
	assert.True(t, read)
	anorak_model.AgentsBlocked = "git too old"
	run, read = check(repoID, 2, nil)
	assert.False(t, run, "a server that can't run agents keeps them off")
	assert.False(t, read)
	anorak_model.AgentsBlocked = ""
	anorak_model.AgentsINI = optional.Some(false)
	run, read = check(repoID, 2, nil)
	assert.False(t, run)
	assert.False(t, read, "app.ini decides over the saved switch")
	require.NoError(t, anorak_model.SetAgentsEnabled(ctx, false))
	instance, err := anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.False(t, instance.Enabled)

	// the admin page saves the policy and the switch as one step, only while the owner it read is still saved
	require.ErrorIs(t, anorak_model.SetAgentSettings(ctx, 4, anorak_model.AgentPolicyOwner, optional.Some(true)), anorak_model.ErrAgentInstanceChanged)
	instance, err = anorak_model.GetAgentInstance(ctx)
	require.NoError(t, err)
	assert.Equal(t, &anorak_model.AgentInstance{Policy: anorak_model.AgentPolicyWriters}, &anorak_model.AgentInstance{Policy: instance.Policy, Enabled: instance.Enabled})
	require.NoError(t, anorak_model.SetAgentSettings(ctx, 0, anorak_model.AgentPolicyWriters, optional.Some(true)))

	anorak_model.AgentsINI = optional.None[bool]()
	assert.True(t, anorak_model.AgentsOn(ctx))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	on, err := anorak_model.AgentsOnErr(cancelled)
	require.Error(t, err)
	assert.False(t, on, "off when the switch can't be read")
	assert.False(t, anorak_model.AgentsOn(cancelled))
}

func TestInitAgents(t *testing.T) {
	defer test.MockVariableValue(&unit_model.DefaultRepoUnits, slices.Clone(unit_model.DefaultRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultForkRepoUnits, slices.Clone(unit_model.DefaultForkRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultTemplateRepoUnits, slices.Clone(unit_model.DefaultTemplateRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultMirrorRepoUnits, append(slices.Clone(unit_model.DefaultMirrorRepoUnits), unit_model.TypeAgents))()
	defer test.MockVariableValue(&anorak_model.AgentsINI)()
	defer test.MockVariableValue(&anorak_model.AgentsBlocked)()

	t.Run("not in app.ini", func(t *testing.T) {
		defer test.MockVariableValue(&setting.CfgProvider, mustConfig(t, ""))()
		require.NoError(t, initAgents())
		assert.False(t, anorak_model.AgentsINI.Has(), "the saved switch decides")
		assert.False(t, unit_model.TypeAgents.UnitGlobalDisabled(), "so turning agents on needs no restart")
		for _, units := range [][]unit_model.Type{unit_model.DefaultRepoUnits, unit_model.DefaultForkRepoUnits, unit_model.DefaultTemplateRepoUnits} {
			assert.Contains(t, units, unit_model.TypeAgents, "every new repo gets it by default, forks and templates too")
		}
		assert.NotContains(t, unit_model.DefaultMirrorRepoUnits, unit_model.TypeAgents, "mirrors never do, even when an admin lists it")
	})

	t.Run("in app.ini", func(t *testing.T) {
		for _, on := range []bool{true, false} {
			defer test.MockVariableValue(&setting.CfgProvider, mustConfig(t, fmt.Sprintf("[anorak.agents]\nENABLED = %t", on)))()
			require.NoError(t, initAgents())
			assert.Equal(t, optional.Some(on), anorak_model.AgentsINI, "either way it decides")
		}
	})

	t.Run("admin's own defaults", func(t *testing.T) {
		defer test.MockVariableValue(&unit_model.DefaultRepoUnits, []unit_model.Type{unit_model.TypeCode})()
		defer test.MockVariableValue(&setting.Repository.DefaultRepoUnits, []string{"repo.code"})()
		require.NoError(t, initAgents())
		assert.Equal(t, []unit_model.Type{unit_model.TypeCode}, unit_model.DefaultRepoUnits)
	})

	t.Run("an admin's list naming no unit counts as none", func(t *testing.T) {
		defer test.MockVariableValue(&unit_model.DefaultRepoUnits, []unit_model.Type{unit_model.TypeCode})()
		defer test.MockVariableValue(&setting.Repository.DefaultRepoUnits, []string{""})()
		require.NoError(t, initAgents())
		assert.Equal(t, []unit_model.Type{unit_model.TypeCode, unit_model.TypeAgents}, unit_model.DefaultRepoUnits, "as Gitea keeps its built-in list")
	})
}

func mustConfig(t *testing.T, ini string) setting.ConfigProvider {
	cfg, err := setting.NewConfigProviderFromData(ini)
	require.NoError(t, err)
	return cfg
}

func TestNewReposGetAgents(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	defer test.MockVariableValue(&anorak_model.AgentsINI)()
	defer test.MockVariableValue(&anorak_model.AgentsBlocked)()
	defer test.MockVariableValue(&unit_model.DefaultRepoUnits, slices.Clone(unit_model.DefaultRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultForkRepoUnits, slices.Clone(unit_model.DefaultForkRepoUnits))()
	defer test.MockVariableValue(&unit_model.DefaultTemplateRepoUnits, slices.Clone(unit_model.DefaultTemplateRepoUnits))()
	defer test.MockVariableValue(&setting.CfgProvider, mustConfig(t, ""))()
	require.NoError(t, initAgents())

	user2 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	repo, err := repo_service.CreateRepositoryDirectly(ctx, user2, user2, repo_service.CreateRepoOptions{Name: "agents-default"}, true)
	require.NoError(t, err)
	unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: repo.ID, Type: unit_model.TypeAgents})

	user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
	fork, err := repo_service.ForkRepository(ctx, user4, user4, repo_service.ForkRepoOptions{BaseRepo: unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), Name: "fork-agents"})
	require.NoError(t, err)
	unittest.AssertExistsAndLoadBean(t, &repo_model.RepoUnit{RepoID: fork.ID, Type: unit_model.TypeAgents})
	assert.False(t, anorak_model.AgentsOn(ctx), "made while agents are off, both")
}

func TestAgentsUnitOnEveryRepo(t *testing.T) {
	require.NoError(t, unittest.PrepareTestDatabase())
	ctx := t.Context()
	require.NoError(t, db.TruncateBeans(ctx, new(system_model.AppState)))
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(system_model.AppState))) })
	_, err := db.GetEngine(ctx).Where("type = ?", unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	mirror := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{}, builder.Eq{"is_mirror": true})

	require.NoError(t, addAgentsUnitToEveryRepo(ctx))
	repos, err := db.GetEngine(ctx).Count(new(repo_model.Repository))
	require.NoError(t, err)
	units, err := db.GetEngine(ctx).Where("type = ?", unit_model.TypeAgents).Count(new(repo_model.RepoUnit))
	require.NoError(t, err)
	mirrors, err := db.GetEngine(ctx).Where(builder.Eq{"is_mirror": true}).Count(new(repo_model.Repository))
	require.NoError(t, err)
	assert.Equal(t, repos-mirrors, units, "every repo but mirrors")
	unittest.AssertNotExistsBean(t, &repo_model.RepoUnit{RepoID: mirror.ID, Type: unit_model.TypeAgents})

	// a repo admin turns it off afterwards, and it stays off
	_, err = db.GetEngine(ctx).Where("repo_id = ? AND type = ?", 1, unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	require.NoError(t, addAgentsUnitToEveryRepo(ctx))
	unittest.AssertNotExistsBean(t, &repo_model.RepoUnit{RepoID: 1, Type: unit_model.TypeAgents})

	// while an admin disables the unit site-wide it waits, and then it runs, a few repos per insert
	require.NoError(t, db.TruncateBeans(ctx, new(system_model.AppState)))
	_, err = db.GetEngine(ctx).Where("type = ?", unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
	require.NoError(t, err)
	disabled := unit_model.DisabledRepoUnitsGet()
	unit_model.DisabledRepoUnitsSet(append(slices.Clone(disabled), unit_model.TypeAgents))
	require.NoError(t, addAgentsUnitToEveryRepo(ctx))
	unit_model.DisabledRepoUnitsSet(disabled)
	none, err := db.GetEngine(ctx).Where("type = ?", unit_model.TypeAgents).Count(new(repo_model.RepoUnit))
	require.NoError(t, err)
	assert.Zero(t, none)
	defer test.MockVariableValue(&agentsUnitBatch, func() int { return 7 })()
	require.NoError(t, addAgentsUnitToEveryRepo(ctx))
	units, err = db.GetEngine(ctx).Where("type = ?", unit_model.TypeAgents).Count(new(repo_model.RepoUnit))
	require.NoError(t, err)
	assert.Equal(t, repos-mirrors, units)
}

// TestCatchUpSweep looks at the repos with tasks on every pass, and at the others a few at a time, in turn.
func TestCatchUpSweep(t *testing.T) {
	f := newAgentsFixture(t)
	for _, id := range []int64{2, 3, 4} {
		require.NoError(t, db.Insert(f.ctx, &repo_model.RepoUnit{RepoID: id, Type: unit_model.TypeAgents}))
	}
	t.Cleanup(func() {
		_, err := db.GetEngine(context.Background()).Where("type = ? AND repo_id IN (2, 3, 4)", unit_model.TypeAgents).Delete(new(repo_model.RepoUnit))
		require.NoError(t, err)
	})
	defer test.MockVariableValue(&catchUpSweepSize, 2)()
	for _, after := range []int64{2, 4, 0} {
		require.NoError(t, catchUpChangedTasks(f.ctx))
		assert.Equal(t, after, catchUpSweepAfter.Load(), "two at a time, then round again")
	}
}
