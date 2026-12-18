// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package anorak

import (
	"context"
	"sync"
	"testing"
	"time"

	anorak_model "gitea.dev/models/anorak"
	auth_model "gitea.dev/models/auth"
	"gitea.dev/models/db"
	access_model "gitea.dev/models/perm/access"
	repo_model "gitea.dev/models/repo"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/anorak/agent"
	"gitea.dev/modules/globallock"
	"gitea.dev/modules/test"
	"gitea.dev/modules/timeutil"
	"gitea.dev/services/pubsub"
	websocket_service "gitea.dev/services/websocket"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"xorm.io/builder"
)

func runnerCapabilities(engines ...string) agent.Capabilities {
	c := agent.Capabilities{Protocol: agent.ProtocolRange{Min: agent.ProtocolMin, Max: agent.ProtocolMax}, Sandbox: agent.SandboxUnixUser, MaxParallel: 1}
	for _, e := range engines {
		c.Engines = append(c.Engines, agent.EngineInfo{Name: e, Version: "1.0.0", Logins: []agent.Login{agent.LoginSubscription}})
	}
	return c
}

var instanceScope = anorak_model.HostScope{Level: anorak_model.HostLevelInstance}

func TestRegisterRunner(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentRunnerToken)))
	rule, err := agent.CompileRule("internal", `corp-[0-9]{8}`)
	require.NoError(t, err)
	t.Cleanup(test.MockVariableValue(&agentsRedactRules, append(append([]agent.Rule(nil), agent.BuiltinRules...), rule)))

	_, token, err := CreateRunnerRegistrationToken(f.ctx, instanceScope)
	require.NoError(t, err)
	req := agent.RegisterRequest{Token: token, Name: "laptop", Version: "0.1.0", Capabilities: runnerCapabilities("claude"), Users: hostUsers(2)}

	// a refused request leaves the token unspent
	bad := req
	bad.Capabilities.Protocol = agent.ProtocolRange{Min: 1, Max: 1}
	_, err = RegisterRunner(f.ctx, &bad)
	assertAgentErr(t, err, "unsupported_protocol")
	bad = req
	bad.Capabilities.Sandbox = "none"
	_, err = RegisterRunner(f.ctx, &bad)
	assertAgentErr(t, err, "invalid")
	bad = req
	bad.Users = []agent.HostUser{{ID: 2, OSUser: "shared"}, {ID: 4, OSUser: "shared"}}
	_, err = RegisterRunner(f.ctx, &bad)
	assertAgentErr(t, err, "invalid")
	bad = req
	bad.Token = "anorak-reg-0000"
	_, err = RegisterRunner(f.ctx, &bad)
	assertAgentErr(t, err, "invalid_token")

	// racing registrations spend the token once
	var wg sync.WaitGroup
	var mu sync.Mutex
	var registered []*agent.RegisterResponse
	for range 6 {
		wg.Go(func() {
			if resp, err := RegisterRunner(f.ctx, &req); err == nil {
				mu.Lock()
				registered = append(registered, resp)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	require.Len(t, registered, 1)
	resp := registered[0]
	assert.Equal(t, agent.ProtocolMax, resp.Protocol)
	assert.Equal(t, []agent.RedactRule{{Name: "internal", Pattern: `corp-[0-9]{8}`}}, resp.Redact, "only the admin's rules; the runner has the built-in ones")
	_, err = RegisterRunner(f.ctx, &req)
	assertAgentErr(t, err, "invalid_token")
	pending, err := ListRunnerRegistrationTokens(f.ctx, instanceScope)
	require.NoError(t, err)
	assert.Empty(t, pending)

	runner, err := AuthenticateRunner(f.ctx, resp.UUID, resp.Token)
	require.NoError(t, err)
	assert.Equal(t, anorak_model.HostLevelInstance, runner.Level)
	assert.Equal(t, "laptop", runner.Name)
	assert.NotZero(t, runner.UsersUnix, "registration records who it maps")
	for _, creds := range [][2]string{{resp.UUID, "wrong"}, {resp.UUID, ""}, {"", resp.Token}, {newAgentID(), resp.Token}} {
		_, err = AuthenticateRunner(f.ctx, creds[0], creds[1])
		assertAgentErr(t, err, "unauthorized")
	}

	// a heartbeat replaces the capabilities and the people the host maps, and a refused one changes nothing
	caps := runnerCapabilities("claude", "codex")
	cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Version: "0.2.0", Capabilities: &caps, Users: hostUsers(4, 2)})
	require.NoError(t, err)
	assert.Equal(t, resp.ID, cfg.ID)
	mapped := func() []int64 {
		var ids []int64
		require.NoError(t, db.GetEngine(f.ctx).Table(new(anorak_model.AgentHostUser)).Where("host_id = ?", runner.ID).Cols("user_id").OrderBy("user_id").Find(&ids))
		return ids
	}
	assert.Equal(t, []int64{2, 4}, mapped())
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostUser{HostID: runner.ID, UserID: 4, OSUser: "anorak-u4"})
	written := func() agent.Capabilities {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID}).Capabilities
	}
	_, err = db.GetEngine(f.ctx).ID(runner.ID).Cols("capabilities").Update(&anorak_model.AgentRunner{})
	require.NoError(t, err)
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: &caps, Users: hostUsers(4, 2)})
	require.NoError(t, err)
	assert.Empty(t, written().Engines, "the same capabilities aren't written again")
	caps.MaxParallel++
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: &caps, Users: hostUsers(4, 2)})
	require.NoError(t, err)
	assert.Equal(t, caps.MaxParallel, written().MaxParallel)
	caps.Protocol = agent.ProtocolRange{Min: 9, Max: 9}
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Capabilities: &caps, Users: hostUsers(2)})
	assertAgentErr(t, err, "unsupported_protocol")
	for name, users := range map[string][]agent.HostUser{
		"zero id":         {{ID: 0, OSUser: "anorak-u0"}},
		"bad OS user":     {{ID: 2, OSUser: "Not A User"}},
		"person twice":    {{ID: 2, OSUser: "a"}, {ID: 2, OSUser: "b"}},
		"shared OS user":  {{ID: 2, OSUser: "tj"}, {ID: 4, OSUser: "tj"}},
		"too many people": hostUsers(make([]int64, agent.MaxHostUsers+1)...),
	} {
		_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: users})
		assertAgentErr(t, err, "invalid")
		assert.Equal(t, []int64{2, 4}, mapped(), name)
	}
	stored, err := GetScopedAgentRunner(f.ctx, instanceScope, runner.ID)
	require.NoError(t, err)
	assert.Equal(t, "0.2.0", stored.Version)
	assert.True(t, stored.Capabilities.Supports("codex", agent.LoginSubscription))
	_, err = GetScopedAgentRunner(f.ctx, anorak_model.HostScope{Level: anorak_model.HostLevelOrg, OwnerID: 3}, runner.ID)
	assertAgentErr(t, err, "not_found")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{})
	require.NoError(t, err)
	assert.Empty(t, mapped(), "an empty report maps nobody")

	// a report replaces the snapshot while holding the host, so an overlapping report waits instead of merging
	replaced := false
	defer test.MockVariableValue(&beforeHostUsersReplace, func() {
		free, release, err := globallock.TryLock(f.ctx, hostUsersLockKey(runner.ID))
		require.NoError(t, err)
		release()
		assert.False(t, free, "another report could replace it now")
		replaced = true
	})()
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2)})
	require.NoError(t, err)
	assert.True(t, replaced)
}

func TestRunnerRegistrationTokens(t *testing.T) {
	f := newAgentsFixture(t)
	require.NoError(t, db.TruncateBeans(f.ctx, new(anorak_model.AgentRunnerToken)))
	// racing requests stay within the limit
	var wg sync.WaitGroup
	var mu sync.Mutex
	var issued []*anorak_model.AgentRunnerToken
	for range 2 * maxPendingRunnerTokens {
		wg.Go(func() {
			row, _, err := CreateRunnerRegistrationToken(f.ctx, instanceScope)
			if err != nil {
				assertAgentErr(t, err, "too_many")
				return
			}
			mu.Lock()
			issued = append(issued, row)
			mu.Unlock()
		})
	}
	wg.Wait()
	require.Len(t, issued, maxPendingRunnerTokens)
	first := issued[0]
	org3 := anorak_model.HostScope{Level: anorak_model.HostLevelOrg, OwnerID: 3}
	assertAgentErr(t, RevokeRunnerRegistrationToken(f.ctx, org3, first.ID), "not_found")
	require.NoError(t, RevokeRunnerRegistrationToken(f.ctx, instanceScope, first.ID))

	// each level counts its own tokens, and a level must exist
	_, _, err := CreateRunnerRegistrationToken(f.ctx, org3)
	require.NoError(t, err, "org3's limit is its own")
	_, _, err = CreateRunnerRegistrationToken(f.ctx, anorak_model.HostScope{Level: anorak_model.HostLevelOrg, OwnerID: 2})
	assertAgentErr(t, err, "invalid")
	_, _, err = CreateRunnerRegistrationToken(f.ctx, anorak_model.HostScope{Level: anorak_model.HostLevelPersonal, OwnerID: 2})
	assertAgentErr(t, err, "retired")

	// an expired token registers nothing, and reconciliation removes it
	row, token, err := CreateRunnerRegistrationToken(f.ctx, instanceScope)
	require.NoError(t, err)
	_, err = db.GetEngine(f.ctx).ID(row.ID).Cols("expires_unix").Update(&anorak_model.AgentRunnerToken{ExpiresUnix: timeutil.TimeStamp(time.Now().Add(-time.Second).Unix())})
	require.NoError(t, err)
	_, err = RegisterRunner(f.ctx, &agent.RegisterRequest{Token: token, Name: "x", Capabilities: runnerCapabilities()})
	assertAgentErr(t, err, "invalid_token")
	require.NoError(t, ReconcileAgents(f.ctx))
	has, err := db.Exist[anorak_model.AgentRunnerToken](f.ctx, builder.Eq{"id": row.ID})
	require.NoError(t, err)
	assert.False(t, has)
}

// TestRetiredPersonalHosts upgrades from personal hosts: their unused tokens go at init, and a personal host that calls
// is told it is retired. Its row stays for attribution.
func TestRetiredPersonalHosts(t *testing.T) {
	f := newAgentsFixture(t)
	token := "anorak-reg-personal"
	require.NoError(t, db.Insert(f.ctx, &anorak_model.AgentRunnerToken{Level: anorak_model.HostLevelPersonal, OwnerID: 2, TokenHash: anorak_model.HashRunnerRegistrationToken(token), ExpiresUnix: timeutil.TimeStamp(time.Now().Add(time.Hour).Unix())}))
	_, err := RegisterRunner(f.ctx, &agent.RegisterRequest{Token: token, Name: "x", Capabilities: runnerCapabilities()})
	assertAgentErr(t, err, "invalid_token")
	require.NoError(t, anorak_model.RetirePersonalAgentHosts(f.ctx))
	has, err := db.Exist[anorak_model.AgentRunnerToken](f.ctx, builder.Eq{"level": anorak_model.HostLevelPersonal})
	require.NoError(t, err)
	assert.False(t, has)

	secret := "personal-host-token"
	host := &anorak_model.AgentRunner{Level: anorak_model.HostLevelPersonal, OwnerID: 2, UUID: newAgentID(), TokenSalt: "salt"}
	host.TokenHash = auth_model.HashToken(secret, host.TokenSalt)
	require.NoError(t, db.Insert(f.ctx, host))
	_, err = AuthenticateRunner(f.ctx, host.UUID, secret)
	assertAgentErr(t, err, "retired")
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: host.ID})
}

// TestAgentHostLevels assigns hosts to a repo: only one of the instance, the repo's organization or the repo itself.
// A host the repo can no longer use stops counting as its host, so its leases are fenced.
func TestAgentHostLevels(t *testing.T) {
	f := newAgentsFixture(t)
	repo3 := unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 3}) // org3's
	host := func(level anorak_model.HostLevel, ownerID, repoID int64) *anorak_model.AgentRunner {
		h := &anorak_model.AgentRunner{Level: level, OwnerID: ownerID, RepoID: repoID, UUID: newAgentID(), TokenHash: newAgentID()}
		require.NoError(t, db.Insert(f.ctx, h))
		return h
	}
	instance, org3, org7, own, other, personal := host(anorak_model.HostLevelInstance, 0, 0), host(anorak_model.HostLevelOrg, 3, 0), host(anorak_model.HostLevelOrg, 7, 0),
		host(anorak_model.HostLevelRepo, 0, 3), host(anorak_model.HostLevelRepo, 0, 1), host(anorak_model.HostLevelPersonal, 2, 0)
	for _, h := range []*anorak_model.AgentRunner{instance, org3, own} {
		require.NoError(t, SetRepoAgentHost(f.ctx, repo3, h.ID))
		got, err := RepoAgentHost(f.ctx, repo3)
		require.NoError(t, err)
		assert.Equal(t, h.ID, got.ID)
	}
	for _, h := range []*anorak_model.AgentRunner{org7, other, personal} {
		assertAgentErr(t, SetRepoAgentHost(f.ctx, repo3, h.ID), "invalid")
	}
	assertAgentErr(t, SetRepoAgentHost(f.ctx, repo3, 999999), "invalid")
	usable, err := UsableAgentHosts(f.ctx, repo3)
	require.NoError(t, err)
	var ids []int64
	for _, h := range usable {
		ids = append(ids, h.ID)
	}
	assert.Contains(t, ids, instance.ID)
	assert.Subset(t, ids, []int64{instance.ID, org3.ID, own.ID})
	assert.NotContains(t, ids, org7.ID)
	assert.NotContains(t, ids, other.ID)
	assert.NotContains(t, ids, personal.ID)

	// org3's host stops counting once the repo belongs to someone else
	require.NoError(t, SetRepoAgentHost(f.ctx, repo3, org3.ID))
	moved := *repo3
	moved.OwnerID = 7
	got, err := RepoAgentHost(f.ctx, &moved)
	require.NoError(t, err)
	assert.Nil(t, got)
	require.NoError(t, SetRepoAgentHost(f.ctx, repo3, 0))
	got, err = RepoAgentHost(f.ctx, repo3)
	require.NoError(t, err)
	assert.Nil(t, got)

	// deleting the repo retires its own hosts, which finish what they hold, and deletes its registration tokens
	repoLevel := anorak_model.HostScope{Level: anorak_model.HostLevelRepo, RepoID: repo3.ID}
	token, _, err := CreateRunnerRegistrationToken(f.ctx, repoLevel)
	require.NoError(t, err)
	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, repo3.ID))
	retiring := unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: own.ID})
	assert.Equal(t, anorak_model.HostRetiring, retiring.State)
	unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentHostRetirement{HostID: own.ID, RetirementID: retiring.RetirementID})
	unittest.AssertNotExistsBean(t, &anorak_model.AgentRunnerToken{ID: token.ID})
	assert.True(t, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: instance.ID}).Active())
}

// TestUnregisteredRunnerLease grants a lease that unregistering missed, as when its attempt.started was projected
// after the runner was removed: the lease can't be used, and reconciliation ends it.
func TestUnregisteredRunnerLease(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	index := f.create()
	attempt, gen, _, err := GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	require.NoError(t, err)
	_, err = db.DeleteByID[anorak_model.AgentRunner](f.ctx, runner.ID)
	require.NoError(t, err)

	_, err = RenewLease(f.ctx, f.repo, index, runner.ID, attempt, gen)
	assertAgentErr(t, err, "fenced")
	task := f.task(index)
	_, err = IngestRunnerBatch(f.ctx, f.repo, index, runner.ID, attempt, gen, []RunnerEvent{runnerEvent(agent.KindMessageAgent, task.TurnID, agent.MessageAgent{Text: "hi"})})
	assertAgentErr(t, err, "fenced")
	require.NoError(t, ReconcileAgents(f.ctx))
	assert.Equal(t, agent.StatusQueued, f.task(index).Status, "lease.lost queues a new attempt")
	_, _, _, err = GrantLease(f.ctx, f.repo, index, runner.ID, 1)
	assertAgentErr(t, err, "fenced")
}

// TestDeletedDriver stops a deleted driver's running task, whether the deletion fenced it or reconciliation finds
// the driver gone, and leaves a task alone that has changed drivers since.
func TestDeletedDriver(t *testing.T) {
	for _, fenced := range []bool{true, false} {
		f := newAgentsFixture(t)
		index := f.create()
		attempt, gen := f.lease(index)
		require.NoError(t, db.WithTx(f.ctx, func(ctx context.Context) error {
			if fenced {
				if err := anorak_model.FenceAgentUser(ctx, 2); err != nil {
					return err
				}
			}
			_, err := db.DeleteByID[user_model.User](ctx, 2)
			return err
		}))
		if fenced {
			_, err := RenewLease(f.ctx, f.repo, index, 1, attempt, gen)
			assertAgentErr(t, err, "fenced")
		}
		require.NoError(t, ReconcileAgents(f.ctx))
		task := f.task(index)
		assert.Equal(t, agent.StatusStopped, task.Status, "fenced: %v", fenced)
		assert.Empty(t, task.PendingStop)
		lease, _, err := anorak_model.GetAgentLease(f.ctx, task.ID)
		require.NoError(t, err)
		assert.Equal(t, anorak_model.LeaseEnded, lease.State)
	}

	t.Run("TakenOver", func(t *testing.T) {
		// user 4 drives a task and is deleted; before reconciliation checks the driver, user 2 stops the task, takes it
		// over and resumes it
		f := newAgentsFixture(t)
		user4 := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 4})
		connectUser(t, f, 4)
		require.NoError(t, db.Insert(f.ctx, &repo_model.Collaboration{RepoID: 1, UserID: 4, Mode: 2}))
		require.NoError(t, access_model.RecalculateUserAccess(f.ctx, f.repo, 4))
		perm4, err := access_model.GetDoerRepoPermission(f.ctx, f.repo, user4)
		require.NoError(t, err)
		created, err := RunAgentCommand(f.ctx, user4, perm4, f.repo, 0, AgentCommand{Op: OpCreate, IdempotencyKey: newAgentID(), Title: "x", BaseBranch: "master", Engine: "claude", Text: "plan it"})
		require.NoError(t, err)
		index := created.Index
		_, err = db.DeleteByID[user_model.User](f.ctx, 4)
		require.NoError(t, err)
		t.Cleanup(test.MockVariableValue(&beforeDriverCheck, func() {
			f.must(index, AgentCommand{Op: OpStop})
			f.must(index, AgentCommand{Op: OpTakeover, DriverID: 4})
			f.must(index, AgentCommand{Op: OpResume, AfterSeq: f.task(index).HeadSeq})
		}))
		require.NoError(t, ReconcileAgents(f.ctx))
		task := f.task(index)
		assert.Equal(t, agent.StatusQueued, task.Status, "the new driver's turn is not stopped")
		assert.Equal(t, int64(2), task.DriverID)
	})

	t.Run("StaleMark", func(t *testing.T) {
		// a deletion marked the task, which has a driver who exists by the time reconciliation writes the stop
		f := newAgentsFixture(t)
		index := f.create()
		task := f.task(index)
		task.PendingStop = "driver_deleted"
		require.NoError(t, anorak_model.UpdateAgentTaskCols(f.ctx, task, "pending_stop"))
		require.NoError(t, ReconcileAgents(f.ctx))
		task = f.task(index)
		assert.Equal(t, agent.StatusQueued, task.Status)
		assert.Empty(t, task.PendingStop)
	})
}

// TestWorkspaceRemovals answers which of a host's workspaces to remove, only where the server's evidence backs it: a
// finished task's folders while the repo still uses the host and the person is still mapped to the same OS user, and
// every folder of a deleted repo. Everything else stays.
func TestWorkspaceRemovals(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	done, open := f.create(), f.create()
	_, err := DispatchAgentTurn(f.ctx, runner) // the evidence that this host may hold user 2's workspaces in repo 1
	require.NoError(t, err)
	osUser := hostUsers(2)[0].OSUser
	ws := func(kind agent.WorkspaceKind, task int64) agent.WorkspaceReport {
		return agent.WorkspaceReport{Person: 2, OSUser: osUser, OSUID: 1002, Repo: 1, Kind: kind, Task: task, Gen: 1}
	}
	elsewhere := agent.WorkspaceReport{Person: 2, OSUser: osUser, OSUID: 1002, Repo: 6, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}
	reports := []agent.WorkspaceReport{ws(agent.WorkspaceBuild, done), ws(agent.WorkspacePlan, done), ws(agent.WorkspaceBuild, open), ws(agent.WorkspaceBuild, 999), ws(agent.WorkspaceProjectFolder, 0), elsewhere}
	beat := func(users []agent.HostUser, rs ...agent.WorkspaceReport) []agent.WorkspaceRemoval {
		cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: users, Workspaces: rs})
		require.NoError(t, err)
		return cfg.Remove
	}
	removal := func(reason agent.RemovalReason, rs ...agent.WorkspaceReport) (out []agent.WorkspaceRemoval) {
		for _, r := range rs {
			out = append(out, agent.WorkspaceRemoval{WorkspaceReport: r, Reason: reason})
		}
		return out
	}

	assert.Equal(t, removal(agent.RemovalTaskDone, ws(agent.WorkspaceBuild, 999)), beat(hostUsers(2), reports...),
		"a gone task's; not an open task's, a project folder, or one in a repo without evidence")
	f.must(done, AgentCommand{Op: OpClose})
	assert.Equal(t, removal(agent.RemovalTaskDone, ws(agent.WorkspaceBuild, 999)), beat(hostUsers(2), reports...),
		"a task completed a moment ago keeps its folders, so a reopen continues in them")
	defer test.MockVariableValue(&completedWorkspaceGrace, 0)()
	assert.Equal(t, removal(agent.RemovalTaskDone, ws(agent.WorkspaceBuild, done), ws(agent.WorkspacePlan, done), ws(agent.WorkspaceBuild, 999)), beat(hostUsers(2), reports...))

	remapped := ws(agent.WorkspaceBuild, done)
	remapped.OSUser = "anorak-old"
	assert.Empty(t, beat(hostUsers(2), remapped), "another OS user made it")
	current := removal(agent.RemovalTaskDone, ws(agent.WorkspaceBuild, done))
	assert.Equal(t, current, beat(hostUsers(2), remapped, ws(agent.WorkspaceBuild, done)), "each OS user answered for itself")
	assert.Equal(t, current, beat(hostUsers(2), ws(agent.WorkspaceBuild, done), remapped))
	assert.Empty(t, beat(hostUsers(4), ws(agent.WorkspaceBuild, done)), "the host doesn't map the person anymore")
	require.NoError(t, SetRepoAgentHost(f.ctx, f.repo, 0))
	assert.Empty(t, beat(hostUsers(2), ws(agent.WorkspaceBuild, done)), "the repo moved off the host")

	require.NoError(t, anorak_model.DeleteAgentRowsByRepo(f.ctx, f.repo.ID))
	assert.Equal(t, removal(agent.RemovalRepoDeleted, reports[:5]...), beat(hostUsers(2), reports...), "everything of a deleted repo")
	inventory := []agent.InventoryEntry{
		{WorkspaceReport: ws(agent.WorkspaceBuild, done), State: "ready"},
		{WorkspaceReport: ws(agent.WorkspaceMirror, 0), State: "ready"},
		{WorkspaceReport: ws(agent.WorkspaceBuild, open), Quarantine: "1-build-2-1", Blocker: &agent.Blocker{Code: agent.BlockerQuarantined}},
	}
	cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: hostUsers(2), Inventory: inventory})
	require.NoError(t, err)
	assert.Equal(t, removal(agent.RemovalRepoDeleted, ws(agent.WorkspaceBuild, done)), cfg.Remove,
		"format 3's workspaces as format 2's; nothing yet for a mirror or a quarantined folder")

	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2), Blocked: 2})
	require.NoError(t, err)
	assert.Equal(t, 2, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID}).BlockedWorkspaces, "the host's admin sees what is left for them")
	stored := func() *anorak_model.AgentRunner {
		return unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID})
	}
	assert.Nil(t, stored().Blockers, "a host that never listed them")
	blockers := &agent.BlockerReport{Entries: []agent.InventoryEntry{inventory[2]}, Total: 3}
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: hostUsers(2), Blocked: 3, Blockers: blockers})
	require.NoError(t, err)
	assert.Equal(t, blockers, stored().Blockers)
	assert.NotZero(t, stored().BlockersUnix)
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: hostUsers(2), Blocked: 3})
	require.NoError(t, err)
	assert.Equal(t, blockers, stored().Blockers, "absent says nothing, as from a host that couldn't read its inventory")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: hostUsers(2), Blockers: &agent.BlockerReport{Entries: []agent.InventoryEntry{inventory[0]}, Total: 1}})
	require.NoError(t, err, "a list the server doesn't keep never fails the heartbeat")
	assert.Equal(t, blockers, stored().Blockers)
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: hostUsers(2), Blockers: &agent.BlockerReport{Entries: []agent.InventoryEntry{}}})
	require.NoError(t, err)
	assert.Equal(t, &agent.BlockerReport{Entries: []agent.InventoryEntry{}}, stored().Blockers, "an empty list clears them")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Blocked: -1})
	assertAgentErr(t, err, "invalid")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Workspaces: make([]agent.WorkspaceReport, 257)})
	assertAgentErr(t, err, "invalid")
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Workspaces: []agent.WorkspaceReport{{Person: 2, OSUser: osUser, Repo: 1, Kind: agent.WorkspaceProjectFolder, Task: 3, Gen: 1}}})
	assertAgentErr(t, err, "invalid")
}

// TestHeartbeatConnections keeps the sign-ins a host reports as the connections dispatch runs turns on, for the people
// it maps and the engines and logins it runs: a sign-out marks the connection disconnected and keeps its login, and a
// report for anyone or anything else changes nothing. A person's pages hear of a change, and of nothing else.
func TestHeartbeatConnections(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	broker := pubsub.NewMemoryBroker()
	defer test.MockVariableValue[pubsub.Broker](&pubsub.DefaultBroker, broker)()
	told := map[int64]<-chan []byte{}
	for _, id := range []int64{2, 4} {
		ch, cancel := broker.Subscribe(pubsub.UserTopic(id))
		defer cancel()
		told[id] = ch
	}
	events := func(userID int64) (n int) {
		for {
			select {
			case msg := <-told[userID]:
				assert.JSONEq(t, `{"eventType":"agent-connections"}`, string(websocket_service.EventForSession(msg, "")), "the page asks for the state; the event carries none")
				n++
			default:
				return n
			}
		}
	}
	conn := func(owner int64, engine string) *anorak_model.AgentConnection {
		c, has, err := db.Get[anorak_model.AgentConnection](f.ctx, builder.Eq{"owner_id": owner, "runner_id": runner.ID, "engine": engine})
		require.NoError(t, err)
		if !has {
			return nil
		}
		return c
	}
	beat := func(reports ...agent.ConnectionReport) error {
		_, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2, 4), Connections: reports})
		return err
	}
	require.NoError(t, beat(
		agent.ConnectionReport{Person: 2, Engine: "claude"},
		agent.ConnectionReport{Person: 4, Engine: "claude", Connected: true, Login: agent.LoginSubscription, Account: "max"},
	))
	assert.Equal(t, anorak_model.ConnectionDisconnected, conn(2, "claude").Status)
	assert.Equal(t, agent.LoginSubscription, conn(2, "claude").Login, "a sign-out keeps the login it had")
	got := conn(4, "claude")
	assert.Equal(t, anorak_model.ConnectionConnected, got.Status)
	assert.Equal(t, agent.LoginSubscription, got.Login)
	assert.Equal(t, "max", got.Account)
	assert.NotZero(t, got.CheckedUnix)
	logins, err := eligibleLogins(f.ctx, unittest.AssertExistsAndLoadBean(t, &repo_model.Repository{ID: 1}), 4, "claude")
	require.NoError(t, err)
	assert.Equal(t, []agent.Login{agent.LoginSubscription}, logins, "placement finds it")
	assert.Equal(t, 1, events(2))
	assert.Equal(t, 1, events(4))
	require.NoError(t, beat(
		agent.ConnectionReport{Person: 2, Engine: "claude"},
		agent.ConnectionReport{Person: 4, Engine: "claude", Connected: true, Login: agent.LoginSubscription, Account: "max"},
	))
	assert.Zero(t, events(2)+events(4), "only a newer check")
	cfg, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2, 4), Connections: []agent.ConnectionReport{
		{Person: 4, Engine: "claude", Result: agent.CheckFailed, Note: "the server is busy"},
	}})
	require.NoError(t, err)
	assert.True(t, cfg.ConnectionNotes)
	got = conn(4, "claude")
	assert.Equal(t, anorak_model.ConnectionConnected, got.Status, "a failed check keeps the sign-in")
	assert.Equal(t, agent.LoginSubscription, got.Login)
	assert.True(t, got.CheckFailed)
	assert.Equal(t, "the server is busy", got.Note)
	assert.Equal(t, 1, events(4), "the page shows it")

	require.NoError(t, beat(
		agent.ConnectionReport{Person: 5, Engine: "claude", Connected: true, Login: agent.LoginSubscription},
		agent.ConnectionReport{Person: 2, Engine: "codex", Connected: true, Login: agent.LoginSubscription},
		agent.ConnectionReport{Person: 2, Engine: "claude", Connected: true, Login: agent.LoginAPIKey},
	))
	assert.Nil(t, conn(5, "claude"), "a person the host doesn't map")
	assert.Nil(t, conn(2, "codex"), "an engine the host doesn't run")
	assert.Equal(t, anorak_model.ConnectionDisconnected, conn(2, "claude").Status, "a login the host doesn't run")
	assert.Zero(t, events(2))

	assertAgentErr(t, beat(agent.ConnectionReport{Person: 2, Engine: "claude", Connected: true}), "invalid")
	assertAgentErr(t, beat(agent.ConnectionReport{Person: 2, Engine: "claude", Account: "someone@example.com"}), "invalid")
}

// TestHeartbeatReportFormats reads each heartbeat by its own format: format 3's users come with their UIDs and the
// snapshot says which format it came in, so a format-2 one names no UIDs, and a host that couldn't read its config
// leaves the people it mapped as they were, no fresher.
func TestHeartbeatReportFormats(t *testing.T) {
	f := newAgentsFixture(t)
	runner := fixtureRunner(t, f)
	snapshot := func() (map[int64]int, *anorak_model.AgentRunner) {
		var rows []*anorak_model.AgentHostUser
		require.NoError(t, db.GetEngine(f.ctx).Where("host_id = ?", runner.ID).Find(&rows))
		uids := map[int64]int{}
		for _, r := range rows {
			uids[r.UserID] = r.OSUID
		}
		return uids, unittest.AssertExistsAndLoadBean(t, &anorak_model.AgentRunner{ID: runner.ID})
	}
	users := []agent.HostUser{{ID: 2, OSUser: "anorak-u2", UID: 1002}, {ID: 4, OSUser: "anorak-u4", UID: -1}}
	_, err := RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, Users: users})
	require.NoError(t, err)
	uids, host := snapshot()
	assert.Equal(t, map[int64]int{2: 1002, 4: -1}, uids)
	assert.Equal(t, agent.ReportFormat3, host.UsersFormat)

	host.UsersUnix = 1
	_, err = db.GetEngine(f.ctx).ID(host.ID).Cols("users_unix").NoAutoTime().Update(host)
	require.NoError(t, err)
	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{ReportFormat: agent.ReportFormat3, UsersUnknown: true})
	require.NoError(t, err)
	uids, host = snapshot()
	assert.Equal(t, map[int64]int{2: 1002, 4: -1}, uids, "unknown users leave the last report")
	assert.EqualValues(t, 1, host.UsersUnix, "no fresher")

	_, err = RunnerHeartbeat(f.ctx, runner, &agent.HeartbeatRequest{Users: hostUsers(2)})
	require.NoError(t, err)
	uids, host = snapshot()
	assert.Equal(t, map[int64]int{2: anorak_model.OSUIDUnknown}, uids, "format 2 names no UIDs")
	assert.Equal(t, agent.ReportFormat2, host.UsersFormat)

	for name, req := range map[string]agent.HeartbeatRequest{
		"UIDs in format 2":       {Users: users},
		"inventory in format 2":  {Inventory: []agent.InventoryEntry{{WorkspaceReport: agent.WorkspaceReport{Person: 2, OSUser: "anorak-u2", Repo: 1, Kind: agent.WorkspaceMirror, Gen: 1}, State: "ready"}}},
		"workspaces in format 3": {ReportFormat: agent.ReportFormat3, Workspaces: []agent.WorkspaceReport{{Person: 2, OSUser: "anorak-u2", Repo: 1, Kind: agent.WorkspaceBuild, Task: 1, Gen: 1}}},
		"an unknown format":      {ReportFormat: 4},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := RunnerHeartbeat(f.ctx, runner, &req)
			assertAgentErr(t, err, "invalid")
		})
	}
}
