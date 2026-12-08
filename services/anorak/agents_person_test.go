// Copyright 2026 GreyWolf Labs. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	"gitea.dev/models/db"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/timeutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

// TestPersonHosts makes people's own hosts as a multi-user server does, and holds a host with a valid token to its owner.
func TestPersonHosts(t *testing.T) {
	f := newAgentsFixture(t)
	ctx := f.ctx
	clean := func() {
		require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance), new(anorak_model.AgentHostUser), new(anorak_model.AgentRunnerToken)))
	}
	clean()
	t.Cleanup(clean)
	person := func(id int64) *user_model.User { return unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: id}) }

	_, _, err := EnsurePersonHost(ctx, 2)
	assertAgentErr(t, err, "not_multi")
	require.NoError(t, anorak_model.SetAgentMode(ctx, anorak_model.AgentModeMulti))
	for _, id := range []int64{3 /* an organization */, 999999} {
		_, _, err = EnsurePersonHost(ctx, id)
		assertAgentErr(t, err, "invalid")
	}
	require.NoError(t, user_model.UpdateUserCols(ctx, &user_model.User{ID: 4, ProhibitLogin: true}, "prohibit_login"))
	_, _, err = EnsurePersonHost(ctx, 4)
	assertAgentErr(t, err, "invalid")
	require.NoError(t, user_model.UpdateUserCols(ctx, &user_model.User{ID: 4, ProhibitLogin: false}, "prohibit_login"))

	host, token, err := EnsurePersonHost(ctx, 2)
	require.NoError(t, err)
	require.NotEmpty(t, token)
	assert.Equal(t, anorak_model.HostLevelPerson, host.Level)
	assert.EqualValues(t, 2, host.OwnerID)
	again, noToken, err := EnsurePersonHost(ctx, 2)
	require.NoError(t, err)
	assert.Equal(t, host.ID, again.ID)
	assert.Empty(t, noToken, "asking again never cuts off a running container")
	authed, err := AuthenticateRunner(ctx, host.UUID, token)
	require.NoError(t, err)
	assert.Equal(t, host.ID, authed.ID)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, _, err := EnsurePersonHost(ctx, 4)
			assert.NoError(t, err)
		})
	}
	wg.Wait()
	n, err := db.GetEngine(ctx).Where(PersonHostScope(4).Cond()).Count(new(anorak_model.AgentRunner))
	require.NoError(t, err)
	assert.EqualValues(t, 1, n, "one host per person")

	_, _, err = CreateRunnerRegistrationToken(ctx, PersonHostScope(2))
	assertAgentErr(t, err, "invalid")
	forged := &anorak_model.AgentRunnerToken{Level: anorak_model.HostLevelPerson, OwnerID: 2, TokenHash: anorak_model.HashRunnerRegistrationToken("anorak-reg-forged"), ExpiresUnix: timeutil.TimeStampNow().Add(600)}
	require.NoError(t, db.Insert(ctx, forged))
	_, err = RegisterRunner(ctx, &agent.RegisterRequest{Token: "anorak-reg-forged", Name: "forged", Version: "0.1.0", Capabilities: runnerCapabilities("claude"), Users: hostUsers(2)})
	assertAgentErr(t, err, "invalid_token")

	// whatever it reports, it maps its owner only, and never an owner it didn't report
	require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2, 4), agent.ReportFormat3))
	var mapped []int64
	require.NoError(t, db.GetEngine(ctx).Table(new(anorak_model.AgentHostUser)).Where("host_id = ?", host.ID).Cols("user_id").Find(&mapped))
	assert.Equal(t, []int64{2}, mapped)
	for id, want := range map[int64]bool{2: true, 4: false} {
		ok, err := MaySignInOnHost(ctx, host, person(id))
		require.NoError(t, err)
		assert.Equal(t, want, ok, "user %d signs in", id)
	}
	require.NoError(t, db.Insert(ctx, &anorak_model.AgentHostUser{HostID: host.ID, UserID: 4, OSUser: "slipped-in"}))
	ok, err := MaySignInOnHost(ctx, host, person(4))
	require.NoError(t, err)
	assert.False(t, ok, "a row that slipped in maps nobody else")
	people, err := AgentHostPeople(ctx, []*anorak_model.AgentRunner{host})
	require.NoError(t, err)
	assert.Equal(t, 1, people[host.ID])
	require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(4), agent.ReportFormat3))
	ok, err = MaySignInOnHost(ctx, host, person(2))
	require.NoError(t, err)
	assert.False(t, ok, "an owner it didn't report")

	// it serves no repo yet, and no repo can pick it
	require.NoError(t, anorak_model.SetAgentHostUsers(ctx, host, hostUsers(2), agent.ReportFormat3))
	repo := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1})
	assertAgentErr(t, SetRepoAgentHost(ctx, repo, host.ID), "invalid")
	usable, err := UsableAgentHosts(ctx, repo)
	require.NoError(t, err)
	assert.False(t, slices.ContainsFunc(usable, func(h *anorak_model.AgentRunner) bool { return h.ID == host.ID }))
	serves, err := hostServes(ctx, host, repo, 2, 2)
	require.NoError(t, err)
	assert.False(t, serves)

	require.ErrorIs(t, anorak_model.SetAgentMode(ctx, anorak_model.AgentModeSingle), anorak_model.ErrPersonHostsLeft)
	_, err = GetRemovableAgentRunner(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelOrg, OwnerID: 3}, host.ID)
	assertAgentErr(t, err, "not_found")
	removable, err := GetRemovableAgentRunner(ctx, anorak_model.HostScope{Level: anorak_model.HostLevelInstance}, host.ID)
	require.NoError(t, err, "site admins remove people's hosts")
	retirement, err := RetireAgentHost(ctx, removable)
	require.NoError(t, err)
	_, _, err = EnsurePersonHost(ctx, 2)
	assertAgentErr(t, err, "retiring")
	orphans, err := OrphanedAgentHosts(ctx)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(orphans, func(h *anorak_model.AgentRunner) bool { return h.ID == host.ID }), "a retiring person's host can be forgotten")
	require.NoError(t, ForgetAgentHost(ctx, host, retirement))
	next, nextToken, err := EnsurePersonHost(ctx, 2)
	require.NoError(t, err)
	assert.NotEqual(t, host.ID, next.ID, "a new host once the last one is gone")
	assert.NotEmpty(t, nextToken)
}

// TestPersonHostGetsNoWork: until repos can run in each person's own container, a person's host takes no task, not even
// its owner's, and never another person's.
func TestPersonHostGetsNoWork(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	index := f.create()
	task := f.task(index)
	require.Equal(t, agent.StatusQueued, task.Status)
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	// work the repo's own host would take: a title job of the task, and an MCP job queued for it
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentTitleJob), new(anorak_model.MCPJob), new(anorak_model.MCPAllowance)))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentTitleJob{OwnerID: f.repo.OwnerID, RepoID: f.repo.ID, TaskID: task.ID, State: anorak_model.TitleJobPending}))
	require.NoError(t, db.Insert(f.ctx, &anorak_model.MCPJob{RunnerID: 1, RepoID: f.repo.ID, ActorID: 2, State: anorak_model.MCPJobQueued, QueuedUntil: time.Now().Add(time.Hour).UnixMilli(), Op: string(agent.MCPOpCall), Program: "{}"}))
	queued := func(host *anorak_model.AgentRunner) int64 {
		work, err := hostWork(f.ctx, host)
		require.NoError(t, err)
		n, err := db.GetEngine(f.ctx).Where(work).And("status = ?", agent.StatusQueued).Count(new(anorak_model.AgentTask))
		require.NoError(t, err)
		return n
	}
	for _, owner := range []int64{2, 4} { // the task's driver, and someone else
		host, _, err := EnsurePersonHost(f.ctx, owner)
		require.NoError(t, err)
		host.Capabilities = runnerCapabilities("claude")
		host.Capabilities.Extensions = []string{agent.ExtensionTaskTitles, agent.ExtensionMCPPrograms}
		_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("capabilities").Update(host)
		require.NoError(t, err)
		require.NoError(t, anorak_model.SetAgentHostUsers(f.ctx, host, hostUsers(2, 4), agent.ReportFormat3))
		require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentConnection{OwnerID: owner, RunnerID: host.ID, Engine: "claude", Login: agent.LoginSubscription, Status: anorak_model.ConnectionConnected}))
		_, err = DispatchAgentTurn(f.ctx, host)
		require.ErrorIs(t, err, ErrNoAgentWork, "person %d's host", owner)
		jobs, err := titleJobsFor(f.ctx, host)
		require.NoError(t, err)
		assert.Empty(t, jobs, "no title job of person %d's host", owner)
		job, err := offerMCPJob(f.ctx, host)
		require.NoError(t, err)
		assert.Nil(t, job, "no MCP job of person %d's host", owner)
		if owner == 2 { // a job addressed to it anyway gets no program env: the start check refuses the host
			require.NoError(t, db.Insert(f.ctx, &anorak_model.MCPAllowance{UserID: 2, RepoID: f.repo.ID, Server: "notes", Digest: "d1", Program: "{}"}))
			failure, err := mcpEditorJobStart(f.ctx, host, &anorak_model.MCPJob{RunnerID: host.ID, RepoID: f.repo.ID, ActorID: 2, CIRepoID: f.repo.ID, Server: "notes", Digest: "d1", Editor: true})
			require.NoError(t, err)
			assert.Contains(t, failure, "no longer runs")
		}

		// even as the default host, forced past the setters, it serves no repo and maps its owner only
		instance, err := anorak_model.GetAgentInstance(f.ctx)
		require.NoError(t, err)
		require.NoError(t, anorak_model.SetAgentDefaultHost(f.ctx, instance.DefaultHostID, host.ID))
		_, err = db.GetEngine(f.ctx).Where("repo_id = ?", f.repo.ID).Delete(new(anorak_model.AgentRepoSetting))
		require.NoError(t, err)
		if owner != 2 {
			require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentHostUser{HostID: host.ID, UserID: 2, OSUser: "slipped-in"}))
			assert.Zero(t, queued(host), "never another person's task")
		}
		_, err = DispatchAgentTurn(f.ctx, host)
		require.ErrorIs(t, err, ErrNoAgentWork, "person %d's host as the default", owner)
		require.NoError(t, anorak_model.SetAgentRepoHost(f.ctx, f.repo.ID, 1))
	}
}

// TestPersonHostRetireWaitsForEnsure: removing a person's host waits for the lock making one takes, so a request for
// their host never answers one that is retiring meanwhile.
func TestPersonHostRetireWaitsForEnsure(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
	host, _, err := EnsurePersonHost(f.ctx, 2)
	require.NoError(t, err)
	release, err := globallock.Lock(f.ctx, anorak_model.HostScopeLockKey(PersonHostScope(2)))
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := RetireAgentHost(f.ctx, host)
		done <- err
	}()
	select {
	case err := <-done:
		release()
		require.FailNow(t, "retired without the person's lock", "%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID}).Active())
	release()
	require.NoError(t, <-done)
	_, _, err = EnsurePersonHost(f.ctx, 2)
	assertAgentErr(t, err, "retiring")
}

// TestPersonHostVersusSingleMode: switching back to single-user and making a person's host at once never leaves a
// single-user instance with a person's host.
func TestPersonHostVersusSingleMode(t *testing.T) {
	f := newAgentsFixture(t)
	t.Cleanup(func() { require.NoError(t, db.TruncateBeans(context.Background(), new(anorak_model.AgentInstance))) })
	for range 5 {
		require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentRunner)))
		require.NoError(t, anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeMulti))
		var wg sync.WaitGroup
		wg.Go(func() { _ = anorak_model.SetAgentMode(f.ctx, anorak_model.AgentModeSingle) })
		wg.Go(func() { _, _, _ = EnsurePersonHost(f.ctx, 2) })
		wg.Wait()
		instance, err := anorak_model.GetAgentInstance(f.ctx)
		require.NoError(t, err)
		hosts, err := db.GetEngine(f.ctx).Where(builder.Eq{"level": anorak_model.HostLevelPerson}).Count(new(anorak_model.AgentRunner))
		require.NoError(t, err)
		assert.False(t, !instance.Multi() && hosts > 0, "single-user with a person's host")
	}
}
